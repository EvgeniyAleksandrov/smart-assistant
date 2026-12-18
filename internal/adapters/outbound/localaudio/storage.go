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
	"github.com/google/uuid"
)

type Storage struct {
	root     *os.Root
	rootPath string
}

func NewStorage(root string) (*Storage, error) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve audio storage root: %w", err)
	}
	if err := os.MkdirAll(absoluteRoot, 0o750); err != nil {
		return nil, fmt.Errorf("create audio storage root: %w", err)
	}
	openedRoot, err := os.OpenRoot(absoluteRoot)
	if err != nil {
		return nil, fmt.Errorf("open audio storage root: %w", err)
	}
	return &Storage{root: openedRoot, rootPath: absoluteRoot}, nil
}

func (s *Storage) Close() error {
	return s.root.Close()
}

func (s *Storage) WritePart(ctx context.Context, uploadID int64, partNumber int, source io.Reader, expectedBytes int64) (ports.AudioArtifact, error) {
	if uploadID <= 0 || partNumber <= 0 || expectedBytes < 0 {
		return ports.AudioArtifact{}, fmt.Errorf("invalid part identity or size limit")
	}
	directory, err := s.safePath("uploads", strconv.FormatInt(uploadID, 10), "parts")
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	if err := s.mkdirAll(directory); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create part directory: %w", err)
	}
	file, temporaryPath, err := s.createUniqueFile(directory, ".part-", ".tmp")
	if err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create temporary part: %w", err)
	}
	finalPath := filepath.Join(directory, strconv.Itoa(partNumber)+"-"+uuid.NewString()+".part")
	committed := false
	defer func() {
		file.Close()
		if !committed {
			s.root.Remove(temporaryPath)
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
	if err := ctx.Err(); err != nil {
		return ports.AudioArtifact{}, err
	}
	if err := s.publishFile(file, temporaryPath, finalPath); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("publish part: %w", err)
	}
	artifactPath, err := s.absolutePath(finalPath)
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	committed = true
	return ports.AudioArtifact{Path: artifactPath, Size: written, SHA256: hash.Sum(nil)}, nil
}

func (s *Storage) Assemble(ctx context.Context, uploadID, meetingID int64, partPaths []string, expectedSize int64, expectedSHA256 []byte) (ports.AudioArtifact, error) {
	if uploadID <= 0 || meetingID <= 0 || len(partPaths) == 0 || expectedSize <= 0 || len(expectedSHA256) != sha256.Size {
		return ports.AudioArtifact{}, fmt.Errorf("invalid assembly parameters")
	}
	path, err := s.safePath("meetings", strconv.FormatInt(meetingID, 10), "original-"+uuid.NewString()+".audio")
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	if err := s.mkdirAll(filepath.Dir(path)); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create meeting directory: %w", err)
	}
	file, temporaryPath, err := s.createUniqueFile(filepath.Dir(path), ".assembly-", ".tmp")
	if err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("create temporary assembly: %w", err)
	}
	committed := false
	defer func() {
		file.Close()
		if !committed {
			s.root.Remove(temporaryPath)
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
		part, err := s.root.Open(partPath)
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
	if err := s.publishFile(file, temporaryPath, path); err != nil {
		return ports.AudioArtifact{}, fmt.Errorf("publish assembly: %w", err)
	}
	artifactPath, err := s.absolutePath(path)
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	committed = true
	return ports.AudioArtifact{Path: artifactPath, Size: written, SHA256: hash.Sum(nil)}, nil
}

func (s *Storage) DeletePart(ctx context.Context, path string) error {
	path, err := s.safeArtifactPath(path)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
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
	if err := s.root.RemoveAll(path); err != nil {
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
	if err := s.root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete normalized WAV: %w", err)
	}
	return nil
}

func (s *Storage) createUniqueFile(directory, prefix, suffix string) (*os.File, string, error) {
	for {
		path := filepath.Join(directory, prefix+uuid.NewString()+suffix)
		file, err := s.root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return file, path, nil
	}
}

func (s *Storage) mkdirAll(path string) error {
	if path == "." {
		return nil
	}
	var missing []string
	for current := path; current != "."; current = filepath.Dir(current) {
		if _, err := s.root.Stat(current); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
	}
	if err := s.root.MkdirAll(path, 0o750); err != nil {
		return err
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := s.syncDirectory(filepath.Dir(missing[i])); err != nil {
			return err
		}
	}
	return nil
}

func (s *Storage) syncDirectory(path string) error {
	directory, err := s.root.Open(path)
	if err != nil {
		return err
	}
	if err := directory.Sync(); err != nil {
		directory.Close()
		return err
	}
	return directory.Close()
}

func (s *Storage) publishFile(file *os.File, temporaryPath, finalPath string) error {
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close file: %w", err)
	}
	if err := s.root.Rename(temporaryPath, finalPath); err != nil {
		return fmt.Errorf("rename file: %w", err)
	}
	if err := s.syncDirectory(filepath.Dir(finalPath)); err != nil {
		_ = s.root.Remove(finalPath)
		return fmt.Errorf("sync directory: %w", err)
	}
	return nil
}

func (s *Storage) safeArtifactPath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("invalid audio artifact path")
	}
	relative, err := filepath.Rel(s.rootPath, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", fmt.Errorf("path escapes audio storage root")
	}
	return relative, nil
}

func (s *Storage) safePath(elements ...string) (string, error) {
	for _, element := range elements {
		if element == "" || element == "." || element == ".." || filepath.IsAbs(element) || strings.ContainsAny(element, `/\`) {
			return "", fmt.Errorf("invalid audio storage path element")
		}
	}
	return filepath.Join(elements...), nil
}

func (s *Storage) absolutePath(relative string) (string, error) {
	if relative == "" || filepath.IsAbs(relative) {
		return "", fmt.Errorf("invalid relative audio storage path")
	}
	path := filepath.Join(s.rootPath, relative)
	rel, err := filepath.Rel(s.rootPath, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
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
