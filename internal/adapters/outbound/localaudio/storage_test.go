package localaudio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestWritePart(t *testing.T) {
	storage := newTestStorage(t)
	content := []byte("audio-part")
	artifact, err := storage.WritePart(context.Background(), 7, 3, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("WritePart() error = %v", err)
	}
	if artifact.Size != int64(len(content)) {
		t.Errorf("size = %d, want %d", artifact.Size, len(content))
	}
	hash := sha256.Sum256(content)
	if !bytes.Equal(artifact.SHA256, hash[:]) {
		t.Errorf("checksum = %x, want %x", artifact.SHA256, hash)
	}
	stored, err := os.ReadFile(artifact.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("stored content = %q, want %q", stored, content)
	}
}

func TestWritePartRejectsPathTraversal(t *testing.T) {
	storage := newTestStorage(t)
	if _, err := storage.safePath("uploads", "../outside", "part"); err == nil {
		t.Fatal("safePath() accepted path traversal")
	}
	if _, err := storage.WritePart(context.Background(), -1, 1, strings.NewReader("data"), 4); err == nil {
		t.Fatal("WritePart() accepted invalid server ID")
	}
}

func TestWritePartKeepsArtifactsIndependent(t *testing.T) {
	storage := newTestStorage(t)
	var artifacts []ports.AudioArtifact
	for _, content := range []string{"first", "other"} {
		artifact, err := storage.WritePart(context.Background(), 7, 3, strings.NewReader(content), 5)
		if err != nil {
			t.Fatalf("WritePart(%q) error = %v", content, err)
		}
		artifacts = append(artifacts, artifact)
	}
	if artifacts[0].Path == artifacts[1].Path {
		t.Fatal("WritePart() reused an artifact path")
	}
	for i, want := range []string{"first", "other"} {
		content, err := os.ReadFile(artifacts[i].Path)
		if err != nil {
			t.Fatalf("ReadFile() error = %v", err)
		}
		if string(content) != want {
			t.Errorf("stored content = %q, want %q", content, want)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(artifacts[0].Path))
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 2 {
		t.Errorf("part directory contains %d files, want 2", len(entries))
	}
}

func TestWritePartCleansPartialFiles(t *testing.T) {
	tests := []struct {
		name   string
		limit  int64
		reader func(context.CancelFunc) io.Reader
		cancel bool
		want   error
	}{
		{
			name:  "size limit",
			limit: 4,
			reader: func(context.CancelFunc) io.Reader {
				return strings.NewReader("too much data")
			},
			want: ports.ErrFileTooLarge,
		},
		{
			name:  "cancellation",
			limit: 20,
			reader: func(cancel context.CancelFunc) io.Reader {
				return &cancelingReader{cancel: cancel}
			},
			cancel: true,
			want:   context.Canceled,
		},
		{
			name:  "source error",
			limit: 20,
			reader: func(context.CancelFunc) io.Reader {
				return io.MultiReader(strings.NewReader("partial"), errorReader{})
			},
			want: errSource,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := newTestStorage(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := storage.WritePart(ctx, 7, 3, tt.reader(cancel), tt.limit)
			if !errors.Is(err, tt.want) {
				t.Fatalf("WritePart() error = %v, want %v", err, tt.want)
			}
			directory := filepath.Join(storage.root, "uploads", "7", "parts")
			entries, readErr := os.ReadDir(directory)
			if readErr != nil {
				t.Fatalf("ReadDir() error = %v", readErr)
			}
			if len(entries) != 0 {
				t.Errorf("partial files remain: %v", entries)
			}
		})
	}
}

func newTestStorage(t *testing.T) *Storage {
	t.Helper()
	storage, err := NewStorage(t.TempDir())
	if err != nil {
		t.Fatalf("NewStorage() error = %v", err)
	}
	return storage
}

type cancelingReader struct {
	cancel context.CancelFunc
	read   bool
}

func (r *cancelingReader) Read(buffer []byte) (int, error) {
	if r.read {
		return 0, io.EOF
	}
	r.read = true
	copy(buffer, "partial")
	r.cancel()
	return len("partial"), nil
}

var errSource = errors.New("source failed")

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) {
	return 0, errSource
}

func TestAssembleUsesConfirmedArtifactPaths(t *testing.T) {
	storage := newTestStorage(t)
	first, err := storage.WritePart(context.Background(), 7, 1, strings.NewReader("ab"), 2)
	if err != nil {
		t.Fatalf("WritePart() error = %v", err)
	}
	if _, err := storage.WritePart(context.Background(), 7, 1, strings.NewReader("XX"), 2); err != nil {
		t.Fatalf("WritePart() unconfirmed error = %v", err)
	}
	second, err := storage.WritePart(context.Background(), 7, 2, strings.NewReader("cd"), 2)
	if err != nil {
		t.Fatalf("WritePart() error = %v", err)
	}
	checksum := sha256.Sum256([]byte("abcd"))
	artifact, err := storage.Assemble(context.Background(), 7, 21, []string{first.Path, second.Path}, 4, checksum[:])
	if err != nil {
		t.Fatalf("Assemble() error = %v", err)
	}
	content, err := os.ReadFile(artifact.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(content) != "abcd" {
		t.Errorf("assembled content = %q, want abcd", content)
	}
}

func TestAssembleReportsMissingArtifact(t *testing.T) {
	storage := newTestStorage(t)
	path := filepath.Join(storage.root, "uploads", "7", "parts", "missing.part")
	_, err := storage.Assemble(context.Background(), 7, 21, []string{path}, 4, make([]byte, sha256.Size))
	if !errors.Is(err, domain.ErrSourceMissing) {
		t.Fatalf("Assemble() error = %v, want ErrSourceMissing", err)
	}
}

func TestAssembleRejectsFullChecksumMismatch(t *testing.T) {
	storage := newTestStorage(t)
	var paths []string
	for partNumber, content := range []string{"ab", "cd"} {
		artifact, err := storage.WritePart(context.Background(), 7, partNumber+1, strings.NewReader(content), 2)
		if err != nil {
			t.Fatalf("WritePart() error = %v", err)
		}
		paths = append(paths, artifact.Path)
	}
	wrongChecksum := bytes.Repeat([]byte{1}, sha256.Size)
	_, err := storage.Assemble(context.Background(), 7, 21, paths, 4, wrongChecksum)
	if !errors.Is(err, domain.ErrChecksumMismatch) {
		t.Fatalf("Assemble() error = %v, want ErrChecksumMismatch", err)
	}
	path := filepath.Join(storage.root, "meetings", "21", "original.audio")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assembled file exists after checksum mismatch: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("temporary assembly files remain: %v", entries)
	}
}

func TestDeleteNormalizedPreservesOriginal(t *testing.T) {
	storage := newTestStorage(t)
	directory := filepath.Join(storage.root, "meetings", "21")
	if err := os.MkdirAll(directory, 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	original := filepath.Join(directory, "original.audio")
	normalized := filepath.Join(directory, "normalized.wav")
	for _, path := range []string{original, normalized} {
		if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
	}
	if err := storage.DeleteNormalized(context.Background(), 21); err != nil {
		t.Fatalf("DeleteNormalized() error = %v", err)
	}
	if _, err := os.Stat(normalized); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("normalized WAV still exists: %v", err)
	}
	if content, err := os.ReadFile(original); err != nil || string(content) != "audio" {
		t.Errorf("original file changed: content=%q err=%v", content, err)
	}
}
