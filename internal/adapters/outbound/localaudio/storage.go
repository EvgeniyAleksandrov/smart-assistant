package localaudio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type Storage struct {
	root string
}

func NewStorage(root string) (*Storage, error) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve audio storage root: %w", err)
	}
	if err := os.MkdirAll(absoluteRoot, 0o750); err != nil {
		return nil, fmt.Errorf("create audio storage root: %w", err)
	}
	return &Storage{root: absoluteRoot}, nil
}

func (s *Storage) WritePart(ctx context.Context, uploadID int64, partNumber int, source io.Reader, expectedBytes int64) (ports.AudioArtifact, error) {
	if uploadID <= 0 || partNumber <= 0 || expectedBytes < 0 {
		return ports.AudioArtifact{}, fmt.Errorf("invalid part identity or size limit")
	}
	directory, err := s.safePath("uploads", strconv.FormatInt(uploadID, 10), "parts")
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create part directory: %w", err)
	}
	file, err := os.CreateTemp(directory, strconv.Itoa(partNumber)+"-*.part")
	if err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create temporary part: %w", err)
	}
	temporaryPath := file.Name()
	committed := false
	defer func() {
		file.Close()
		if !committed {
			os.Remove(temporaryPath)
		}
	}()

	hash := sha256.New()
	reader := &contextReader{ctx: ctx, reader: io.LimitReader(source, expectedBytes+1)}
	written, copyErr := io.CopyBuffer(io.MultiWriter(file, hash), reader, make([]byte, 128*1024))
	if copyErr != nil {
		return ports.AudioArtifact{}, fmt.Errorf("write part: %w", copyErr)
	}
	if written > expectedBytes {
		return ports.AudioArtifact{}, ports.ErrFileTooLarge
	}
	if written < expectedBytes {
		return ports.AudioArtifact{}, ports.ErrUnexpectedFileSize
	}
	if err := file.Sync(); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("sync part: %w", err)
	}
	if err := file.Close(); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("close part: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ports.AudioArtifact{}, err
	}
	committed = true
	return ports.AudioArtifact{Path: temporaryPath, Size: written, SHA256: hash.Sum(nil)}, nil
}

func (s *Storage) Assemble(ctx context.Context, uploadID, meetingID int64, partPaths []string, expectedSize int64, expectedSHA256 []byte) (ports.AudioArtifact, error) {
	if uploadID <= 0 || meetingID <= 0 || len(partPaths) == 0 || expectedSize <= 0 || len(expectedSHA256) != sha256.Size {
		return ports.AudioArtifact{}, fmt.Errorf("invalid assembly parameters")
	}
	path, err := s.safePath("meetings", strconv.FormatInt(meetingID, 10), "original.audio")
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create meeting directory: %w", err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".assembly-*")
	if err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create temporary assembly: %w", err)
	}
	temporaryPath := file.Name()
	committed := false
	defer func() {
		file.Close()
		if !committed {
			os.Remove(temporaryPath)
		}
	}()
	hash := sha256.New()
	var written int64
	buffer := make([]byte, 128*1024)
	for i, path := range partPaths {
		partNumber := i + 1
		partPath, err := s.safeArtifactPath(path)
		if err != nil {
			return ports.AudioArtifact{}, err
		}
		part, err := os.Open(partPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return ports.AudioArtifact{}, fmt.Errorf("%w: part %d", domain.ErrSourceMissing, partNumber)
			}
			return ports.AudioArtifact{}, fmt.Errorf("open upload part: %w", err)
		}
		n, copyErr := io.CopyBuffer(io.MultiWriter(file, hash), &contextReader{ctx: ctx, reader: part}, buffer)
		closeErr := part.Close()
		written += n
		if copyErr != nil {
			return ports.AudioArtifact{}, fmt.Errorf("assemble part %d: %w", partNumber, copyErr)
		}
		if closeErr != nil {
			return ports.AudioArtifact{}, fmt.Errorf("close upload part: %w", closeErr)
		}
	}
	if written != expectedSize || !bytes.Equal(hash.Sum(nil), expectedSHA256) {
		return ports.AudioArtifact{}, domain.ErrChecksumMismatch
	}
	if err := file.Sync(); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("sync assembly: %w", err)
	}
	if err := file.Close(); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("close assembly: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("commit assembly: %w", err)
	}
	committed = true
	return ports.AudioArtifact{Path: path, Size: written, SHA256: hash.Sum(nil)}, nil
}

func (s *Storage) DeletePart(ctx context.Context, path string) error {
	path, err := s.safeArtifactPath(path)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete upload part: %w", err)
	}
	return nil
}

func (s *Storage) DeleteParts(ctx context.Context, uploadID int64) error {
	return s.deleteUploadPath(ctx, uploadID, "parts")
}

func (s *Storage) DeleteUpload(ctx context.Context, uploadID int64) error {
	return s.deleteUploadPath(ctx, uploadID)
}

func (s *Storage) deleteUploadPath(ctx context.Context, uploadID int64, elements ...string) error {
	if uploadID <= 0 {
		return fmt.Errorf("invalid upload ID")
	}
	parts := append([]string{"uploads", strconv.FormatInt(uploadID, 10)}, elements...)
	path, err := s.safePath(parts...)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("delete upload files: %w", err)
	}
	return nil
}

func (s *Storage) DeleteNormalized(ctx context.Context, meetingID int64) error {
	if meetingID <= 0 {
		return fmt.Errorf("invalid meeting ID")
	}
	path, err := s.safePath("meetings", strconv.FormatInt(meetingID, 10), "normalized.wav")
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete normalized WAV: %w", err)
	}
	return nil
}

func (s *Storage) safeArtifactPath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("invalid audio artifact path")
	}
	relative, err := filepath.Rel(s.root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", fmt.Errorf("path escapes audio storage root")
	}
	return path, nil
}

func (s *Storage) safePath(elements ...string) (string, error) {
	for _, element := range elements {
		if element == "" || element == "." || element == ".." || filepath.IsAbs(element) || strings.ContainsAny(element, `/\`) {
			return "", fmt.Errorf("invalid audio storage path element")
		}
	}
	parts := append([]string{s.root}, elements...)
	path := filepath.Join(parts...)
	relative, err := filepath.Rel(s.root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", fmt.Errorf("path escapes audio storage root")
	}
	return path, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.reader.Read(buffer)
	}
}

var _ ports.AudioStorage = (*Storage)(nil)
