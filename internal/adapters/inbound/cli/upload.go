package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/uploadstate"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/spf13/cobra"
)

type UploadClient interface {
	CreateUpload(context.Context, string, meetings.CreateUploadRequest) (domain.UploadSession, error)
	GetUploadState(context.Context, string, int64) (meetings.UploadState, error)
	PutPart(context.Context, string, int64, int, []byte, io.Reader) (domain.UploadPart, error)
	CompleteUpload(context.Context, string, int64, string) (domain.CompletionResult, error)
}

type UploadStateStore interface {
	Load() (uploadstate.State, error)
	Save(uploadstate.State) error
	Delete() error
}

func AddUploadCommands(root *cobra.Command, client UploadClient, credentials CredentialStore, states UploadStateStore) {
	root.AddCommand(&cobra.Command{
		Use:   "load <path>",
		Short: "Create an upload and send a local audio file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := createLocalUpload(cmd, client, credentials, states, args[0]); err != nil {
				return err
			}
			return resumeLocalUpload(cmd, client, credentials, states)
		},
	})
	uploadCommand := &cobra.Command{Use: "upload", Short: "Manage local uploads"}
	uploadCommand.AddCommand(&cobra.Command{
		Use:   "resume",
		Short: "Resume the latest local upload",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return resumeLocalUpload(cmd, client, credentials, states)
		},
	})
	root.AddCommand(uploadCommand)
}

func createLocalUpload(cmd *cobra.Command, client UploadClient, credentials CredentialStore, states UploadStateStore, path string) error {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(absolutePath)
	if err != nil {
		return fmt.Errorf("stat input file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return fmt.Errorf("input must be a non-empty regular file")
	}
	checksum, err := fileChecksum(absolutePath)
	if err != nil {
		return err
	}
	key, err := idempotencyKey()
	if err != nil {
		return err
	}
	storedCredentials, err := credentials.Load()
	if err != nil {
		return err
	}
	session, err := client.CreateUpload(cmd.Context(), storedCredentials.Token, meetings.CreateUploadRequest{
		IdempotencyKey: key,
		FileName:       filepath.Base(absolutePath),
		FileSize:       info.Size(),
		ChecksumSHA256: checksum,
	})
	if err != nil {
		return err
	}
	return states.Save(uploadstate.State{
		UploadID:       session.ID,
		FilePath:       absolutePath,
		FileSize:       info.Size(),
		ChecksumSHA256: hex.EncodeToString(checksum),
		IdempotencyKey: key,
	})
}

func resumeLocalUpload(cmd *cobra.Command, client UploadClient, credentials CredentialStore, states UploadStateStore) error {
	state, err := states.Load()
	if err != nil {
		return err
	}
	checksum, err := fileChecksum(state.FilePath)
	if err != nil {
		return err
	}
	if hex.EncodeToString(checksum) != state.ChecksumSHA256 {
		return fmt.Errorf("local file changed since upload creation")
	}
	storedCredentials, err := credentials.Load()
	if err != nil {
		return err
	}
	serverState, err := client.GetUploadState(cmd.Context(), storedCredentials.Token, state.UploadID)
	if err != nil {
		return err
	}
	if serverState.Session.FileSize != state.FileSize || hex.EncodeToString(serverState.Session.ChecksumSHA256) != state.ChecksumSHA256 {
		return fmt.Errorf("server upload metadata does not match local state")
	}
	confirmed := make(map[int]struct{}, len(serverState.ConfirmedParts))
	for _, partNumber := range serverState.ConfirmedParts {
		confirmed[partNumber] = struct{}{}
	}
	file, err := os.Open(state.FilePath)
	if err != nil {
		return fmt.Errorf("open input file: %w", err)
	}
	defer file.Close()
	for partNumber := 1; partNumber <= serverState.Session.PartCount; partNumber++ {
		if _, ok := confirmed[partNumber]; ok {
			continue
		}
		offset := int64(partNumber-1) * serverState.Session.PartSize
		partSize := min(serverState.Session.PartSize, state.FileSize-offset)
		partChecksum, err := sectionChecksum(file, offset, partSize)
		if err != nil {
			return err
		}
		if _, err := client.PutPart(
			cmd.Context(),
			storedCredentials.Token,
			state.UploadID,
			partNumber,
			partChecksum,
			io.NewSectionReader(file, offset, partSize),
		); err != nil {
			return fmt.Errorf("upload part %d: %w", partNumber, err)
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Uploaded part %d/%d\n", partNumber, serverState.Session.PartCount); err != nil {
			return err
		}
	}
	result, err := client.CompleteUpload(cmd.Context(), storedCredentials.Token, state.UploadID, state.IdempotencyKey)
	if err != nil {
		return fmt.Errorf("complete upload: %w", err)
	}
	if err := states.Delete(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created meeting %d (job %d)\n", result.Meeting.ID, result.Job.ID)
	return err
}

func fileChecksum(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open input file: %w", err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return nil, fmt.Errorf("checksum input file: %w", err)
	}
	return hash.Sum(nil), nil
}

func sectionChecksum(file *os.File, offset, size int64) ([]byte, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(file, offset, size)); err != nil {
		return nil, fmt.Errorf("checksum file part: %w", err)
	}
	return hash.Sum(nil), nil
}

func idempotencyKey() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate idempotency key: %w", err)
	}
	return hex.EncodeToString(value), nil
}
