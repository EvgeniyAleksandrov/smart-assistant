package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/credentialfile"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/uploadstate"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestUploadResumeSendsOnlyUnconfirmedParts(t *testing.T) {
	content := []byte("abcdefghijklmnop")
	path := filepath.Join(t.TempDir(), "meeting.wav")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	wholeChecksum := sha256.Sum256(content)
	client := &fakeUploadClient{
		session: domain.UploadSession{
			ID:             11,
			FileName:       "meeting.wav",
			FileSize:       int64(len(content)),
			PartSize:       4,
			PartCount:      4,
			ChecksumSHA256: wholeChecksum[:],
			Status:         domain.UploadOpen,
		},
		confirmed: make(map[int]bool),
		failPart:  3,
	}
	credentials := credentialfile.NewStore(filepath.Join(t.TempDir(), "credentials.json"))
	if err := credentials.Save(credentialfile.Credentials{Token: "session-token", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	statePath := filepath.Join(t.TempDir(), "upload.json")
	states := uploadstate.NewStore(statePath)
	root := NewRootCommand(&fakeAuthClient{}, credentials, fakePasswordReader{})
	AddUploadCommands(root, client, credentials, states)
	root.SetArgs([]string{"load", path})
	root.SetOut(io.Discard)
	if err := root.Execute(); err == nil {
		t.Fatal("load succeeded despite interrupted part 3")
	}
	if len(client.putCalls) != 3 {
		t.Fatalf("first upload calls = %v, want [1 2 3]", client.putCalls)
	}
	firstCallCount := len(client.putCalls)
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("upload state mode = %o, want 600", info.Mode().Perm())
	}

	resume := NewRootCommand(&fakeAuthClient{}, credentials, fakePasswordReader{})
	AddUploadCommands(resume, client, credentials, states)
	resume.SetArgs([]string{"upload", "resume"})
	resume.SetOut(io.Discard)
	if err := resume.Execute(); err != nil {
		t.Fatalf("resume Execute() error = %v", err)
	}
	resumedCalls := client.putCalls[firstCallCount:]
	if len(resumedCalls) != 2 || resumedCalls[0] != 3 || resumedCalls[1] != 4 {
		t.Errorf("resume calls = %v, want [3 4]", resumedCalls)
	}
	for partNumber := 1; partNumber <= 4; partNumber++ {
		if !client.confirmed[partNumber] {
			t.Errorf("part %d is not confirmed", partNumber)
		}
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("upload state remains after completion: %v", err)
	}
}

type fakeUploadClient struct {
	session   domain.UploadSession
	confirmed map[int]bool
	putCalls  []int
	failPart  int
	failed    bool
}

func (c *fakeUploadClient) CreateUpload(_ context.Context, _ string, request meetings.CreateUploadRequest) (domain.UploadSession, error) {
	session := c.session
	session.FileSize = request.FileSize
	session.ChecksumSHA256 = bytes.Clone(request.ChecksumSHA256)
	c.session = session
	return session, nil
}

func (c *fakeUploadClient) GetUploadState(context.Context, string, int64) (meetings.UploadState, error) {
	confirmed := make([]int, 0, len(c.confirmed))
	for partNumber := range c.confirmed {
		confirmed = append(confirmed, partNumber)
	}
	sort.Ints(confirmed)
	return meetings.UploadState{Session: c.session, ConfirmedParts: confirmed}, nil
}

func (c *fakeUploadClient) PutPart(_ context.Context, _ string, _ int64, partNumber int, checksum []byte, body io.Reader) (domain.UploadPart, error) {
	c.putCalls = append(c.putCalls, partNumber)
	if c.failPart == partNumber && !c.failed {
		c.failed = true
		return domain.UploadPart{}, errors.New("connection interrupted")
	}
	content, err := io.ReadAll(body)
	if err != nil {
		return domain.UploadPart{}, err
	}
	actualChecksum := sha256.Sum256(content)
	if !bytes.Equal(actualChecksum[:], checksum) {
		return domain.UploadPart{}, errors.New("checksum mismatch")
	}
	c.confirmed[partNumber] = true
	return domain.UploadPart{UploadID: c.session.ID, PartNumber: partNumber, Size: int64(len(content)), ChecksumSHA256: checksum}, nil
}

func (c *fakeUploadClient) CompleteUpload(context.Context, string, int64, string) (domain.CompletionResult, error) {
	return domain.CompletionResult{Meeting: domain.Meeting{ID: 21}, Job: domain.ProcessingJob{ID: 31}}, nil
}
