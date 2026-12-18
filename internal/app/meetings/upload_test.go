package meetings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestPutPartChecksumMismatchDeletesOnlyCandidate(t *testing.T) {
	store := &uploadTestStore{session: uploadTestSession(), alwaysMiss: true}
	storage := &uploadTestStorage{root: t.TempDir()}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	service := NewUploadService(store, storage, 1024, 4, time.Hour, WithUploadClock(func() time.Time { return now }))
	content := []byte("data")
	checksum := sha256.Sum256(content)
	confirmed, err := service.PutPart(context.Background(), 1, 7, 1, checksum[:], bytes.NewReader(content))
	if err != nil {
		t.Fatalf("PutPart() error = %v", err)
	}
	wrongChecksum := bytes.Repeat([]byte{1}, sha256.Size)
	if _, err := service.PutPart(context.Background(), 1, 7, 1, wrongChecksum, bytes.NewReader(content)); err != domain.ErrChecksumMismatch {
		t.Fatalf("PutPart() error = %v, want ErrChecksumMismatch", err)
	}
	stored, err := os.ReadFile(confirmed.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("confirmed content = %q, want %q", stored, content)
	}
	entries, err := os.ReadDir(storage.root)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("storage contains %d files, want only confirmed artifact", len(entries))
	}
}

func TestPutPartConcurrentDuplicateReturnsConfirmedPart(t *testing.T) {
	store := &uploadTestStore{session: uploadTestSession(), lookupDone: make(chan struct{})}
	storage := &uploadTestStorage{root: t.TempDir()}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	service := NewUploadService(store, storage, 1024, 4, time.Hour, WithUploadClock(func() time.Time { return now }))
	content := []byte("data")
	checksum := sha256.Sum256(content)
	type result struct {
		part domain.UploadPart
		err  error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			part, err := service.PutPart(context.Background(), 1, 7, 1, checksum[:], bytes.NewReader(content))
			results <- result{part: part, err: err}
		}()
	}
	var confirmed domain.UploadPart
	for i := 0; i < 2; i++ {
		result := <-results
		if result.err != nil {
			t.Fatalf("PutPart() error = %v", result.err)
		}
		if confirmed.Path == "" {
			confirmed = result.part
		} else if result.part.Path != confirmed.Path {
			t.Errorf("duplicate path = %q, want confirmed path %q", result.part.Path, confirmed.Path)
		}
	}
	stored, err := os.ReadFile(confirmed.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("confirmed content = %q, want %q", stored, content)
	}
	entries, err := os.ReadDir(storage.root)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("storage contains %d files, want only confirmed artifact", len(entries))
	}
}

func TestPutPartConcurrentConflictPreservesConfirmedPart(t *testing.T) {
	store := &uploadTestStore{session: uploadTestSession(), lookupDone: make(chan struct{})}
	storage := &uploadTestStorage{root: t.TempDir()}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	service := NewUploadService(store, storage, 1024, 4, time.Hour, WithUploadClock(func() time.Time { return now }))
	type result struct {
		part domain.UploadPart
		err  error
	}
	results := make(chan result, 2)
	for _, content := range [][]byte{[]byte("data"), []byte("word")} {
		content := content
		go func() {
			checksum := sha256.Sum256(content)
			part, err := service.PutPart(context.Background(), 1, 7, 1, checksum[:], bytes.NewReader(content))
			results <- result{part: part, err: err}
		}()
	}
	var confirmed domain.UploadPart
	conflicts := 0
	for i := 0; i < 2; i++ {
		outcome := <-results
		if outcome.err == nil {
			confirmed = outcome.part
			continue
		}
		if !errors.Is(outcome.err, domain.ErrUploadConflict) {
			t.Fatalf("PutPart() error = %v, want ErrUploadConflict", outcome.err)
		}
		conflicts++
	}
	if conflicts != 1 || confirmed.Path == "" {
		t.Fatalf("outcomes: conflicts=%d confirmed=%+v, want one of each", conflicts, confirmed)
	}
	store.mu.Lock()
	wantChecksum := append([]byte(nil), store.part.ChecksumSHA256...)
	wantPath := store.part.Path
	store.mu.Unlock()
	if confirmed.Path != wantPath {
		t.Errorf("confirmed path = %q, want stored path %q", confirmed.Path, wantPath)
	}
	stored, err := os.ReadFile(confirmed.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	checksum := sha256.Sum256(stored)
	if !bytes.Equal(checksum[:], wantChecksum) {
		t.Errorf("confirmed checksum = %x, want %x", checksum, wantChecksum)
	}
	assertUploadTestSingleArtifact(t, storage.root)
}

func TestPutPartConcurrentChecksumMismatchPreservesConfirmedPart(t *testing.T) {
	store := &uploadTestStore{session: uploadTestSession(), lookupDone: make(chan struct{})}
	storage := &uploadTestStorage{root: t.TempDir()}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	service := NewUploadService(store, storage, 1024, 4, time.Hour, WithUploadClock(func() time.Time { return now }))
	content := []byte("data")
	checksum := sha256.Sum256(content)
	wrongChecksum := bytes.Repeat([]byte{1}, sha256.Size)
	type result struct {
		part domain.UploadPart
		err  error
	}
	results := make(chan result, 2)
	for _, candidateChecksum := range [][]byte{checksum[:], wrongChecksum} {
		candidateChecksum := candidateChecksum
		go func() {
			part, err := service.PutPart(context.Background(), 1, 7, 1, candidateChecksum, bytes.NewReader(content))
			results <- result{part: part, err: err}
		}()
	}
	var confirmed domain.UploadPart
	mismatches := 0
	for i := 0; i < 2; i++ {
		outcome := <-results
		if outcome.err == nil {
			confirmed = outcome.part
			continue
		}
		if !errors.Is(outcome.err, domain.ErrChecksumMismatch) {
			t.Fatalf("PutPart() error = %v, want ErrChecksumMismatch", outcome.err)
		}
		mismatches++
	}
	if mismatches != 1 || confirmed.Path == "" {
		t.Fatalf("outcomes: mismatches=%d confirmed=%+v, want one of each", mismatches, confirmed)
	}
	stored, err := os.ReadFile(confirmed.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("confirmed content = %q, want %q", stored, content)
	}
	assertUploadTestSingleArtifact(t, storage.root)
}

func assertUploadTestSingleArtifact(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("storage contains %d files, want only confirmed artifact", len(entries))
	}
}

func uploadTestSession() domain.UploadSession {
	return domain.UploadSession{
		ID:        7,
		OwnerID:   1,
		FileSize:  4,
		PartSize:  4,
		PartCount: 1,
		Status:    domain.UploadOpen,
		ExpiresAt: time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC),
	}
}

type uploadTestStore struct {
	session     domain.UploadSession
	alwaysMiss  bool
	lookupDone  chan struct{}
	lookupMu    sync.Mutex
	lookupCalls int
	mu          sync.Mutex
	part        domain.UploadPart
	hasPart     bool
}

func (s *uploadTestStore) CreateUpload(_ context.Context, session domain.UploadSession) (domain.UploadSession, error) {
	return session, nil
}

func (s *uploadTestStore) UploadByID(context.Context, int64, int64) (domain.UploadSession, error) {
	return s.session, nil
}

func (s *uploadTestStore) PartByNumber(context.Context, int64, int64, int) (domain.UploadPart, error) {
	s.mu.Lock()
	part, found := s.part, s.hasPart
	s.mu.Unlock()
	if found && !s.alwaysMiss {
		return part, nil
	}
	if s.lookupDone != nil {
		s.lookupMu.Lock()
		s.lookupCalls++
		if s.lookupCalls == 2 {
			close(s.lookupDone)
		}
		s.lookupMu.Unlock()
		<-s.lookupDone
	}
	return domain.UploadPart{}, domain.ErrUploadNotFound
}

func (s *uploadTestStore) SavePart(_ context.Context, _ int64, part domain.UploadPart) (domain.UploadPart, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPart {
		s.part, s.hasPart = part, true
		return part, true, nil
	}
	if !bytes.Equal(s.part.ChecksumSHA256, part.ChecksumSHA256) {
		return domain.UploadPart{}, false, domain.ErrUploadConflict
	}
	return s.part, false, nil
}

func (s *uploadTestStore) ListParts(context.Context, int64, int64) ([]domain.UploadPart, error) {
	return nil, nil
}

func (s *uploadTestStore) CompleteUpload(context.Context, int64, int64, string, time.Time) (domain.CompletionResult, error) {
	return domain.CompletionResult{}, nil
}

func (s *uploadTestStore) RecordAssembly(_ context.Context, _ domain.ProcessingJob, _ domain.CompletionResult, artifact ports.AudioArtifact) (ports.AudioArtifact, bool, error) {
	return artifact, true, nil
}

func (s *uploadTestStore) ExpireUploads(context.Context, time.Time) ([]domain.UploadSession, error) {
	return nil, nil
}

type uploadTestStorage struct {
	root string
}

func (s *uploadTestStorage) WritePart(_ context.Context, _ int64, _ int, source io.Reader, expectedSize int64) (ports.AudioArtifact, error) {
	file, err := os.CreateTemp(s.root, "part-*")
	if err != nil {
		return ports.AudioArtifact{}, err
	}
	path := file.Name()
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(source, expectedSize+1))
	if err != nil {
		file.Close()
		os.Remove(path)
		return ports.AudioArtifact{}, err
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return ports.AudioArtifact{}, err
	}
	return ports.AudioArtifact{Path: path, Size: written, SHA256: hash.Sum(nil)}, nil
}

func (s *uploadTestStorage) DeletePart(_ context.Context, path string) error {
	return os.Remove(path)
}

func (s *uploadTestStorage) Assemble(context.Context, int64, int64, []string, int64, []byte) (ports.AudioArtifact, error) {
	return ports.AudioArtifact{}, nil
}

func (s *uploadTestStorage) DeleteParts(context.Context, int64) error {
	return nil
}

func (s *uploadTestStorage) DeleteUpload(context.Context, int64) error {
	return nil
}

func (s *uploadTestStorage) DeleteNormalized(context.Context, int64) error {
	return nil
}
