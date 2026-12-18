package meetings

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestProcessAssemblyReturnsErrorsWithoutRecordingResult(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "checksum", err: domain.ErrChecksumMismatch},
		{name: "missing source", err: domain.ErrSourceMissing},
		{name: "filesystem", err: errors.New("disk permission denied")},
		{name: "cancellation", err: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &assemblyStore{}
			storage := &assemblyStorage{err: tt.err}
			service := NewUploadService(store, storage, 1024, 128, time.Minute)
			err := service.ProcessAssembly(context.Background(), assemblyCompletion().Job, assemblyCompletion())
			if !errors.Is(err, tt.err) {
				t.Fatalf("ProcessAssembly() error = %v, want %v", err, tt.err)
			}
			if store.recordCalls != 0 || storage.deleteCalls != 0 {
				t.Errorf("failed assembly recorded side effects: record=%d delete=%d", store.recordCalls, storage.deleteCalls)
			}
		})
	}
}

func TestProcessAssemblyRejectsIncompleteParts(t *testing.T) {
	store := &assemblyStore{}
	storage := &assemblyStorage{}
	service := NewUploadService(store, storage, 1024, 128, time.Minute)
	result := assemblyCompletion()
	result.Upload.PartCount = 2
	if err := service.ProcessAssembly(context.Background(), result.Job, result); !errors.Is(err, domain.ErrUploadIncomplete) {
		t.Fatalf("ProcessAssembly() error = %v, want ErrUploadIncomplete", err)
	}
	if storage.assembleCalls != 0 || store.recordCalls != 0 || storage.deleteCalls != 0 {
		t.Errorf("incomplete assembly side effects: assemble=%d record=%d delete=%d", storage.assembleCalls, store.recordCalls, storage.deleteCalls)
	}
}

func TestProcessAssemblyRecordsSuccessfulResult(t *testing.T) {
	store := &assemblyStore{}
	storage := &assemblyStorage{artifact: ports.AudioArtifact{Path: "/audio/original.wav", Size: 12}}
	service := NewUploadService(store, storage, 1024, 128, time.Minute)
	if err := service.ProcessAssembly(context.Background(), assemblyCompletion().Job, assemblyCompletion()); err != nil {
		t.Fatalf("ProcessAssembly() error = %v", err)
	}
	if store.recordCalls != 1 || storage.deleteCalls != 1 {
		t.Errorf("successful assembly side effects: record=%d delete=%d", store.recordCalls, storage.deleteCalls)
	}
	if len(storage.paths) != 1 || storage.paths[0] != "/audio/part" {
		t.Errorf("assembly paths = %v, want confirmed path", storage.paths)
	}
}

func TestProcessAssemblyDeletesCandidateAfterRejectedRecord(t *testing.T) {
	for _, recordErr := range []error{domain.ErrJobUnavailable, domain.ErrUploadConflict} {
		t.Run(recordErr.Error(), func(t *testing.T) {
			store := &assemblyStore{recordErr: recordErr}
			storage := &assemblyStorage{artifact: ports.AudioArtifact{Path: "/audio/candidate.audio", Size: 12}}
			service := NewUploadService(store, storage, 1024, 128, time.Minute)
			err := service.ProcessAssembly(context.Background(), assemblyCompletion().Job, assemblyCompletion())
			if !errors.Is(err, recordErr) {
				t.Fatalf("ProcessAssembly() error = %v, want %v", err, recordErr)
			}
			if len(storage.deletedPaths) != 1 || storage.deletedPaths[0] != "/audio/candidate.audio" {
				t.Errorf("deleted candidates = %v, want only current candidate", storage.deletedPaths)
			}
			if storage.deleteCalls != 0 {
				t.Errorf("source parts deleted after rejected record: %d", storage.deleteCalls)
			}
		})
	}
}

func TestProcessAssemblyDeletesDuplicateCandidate(t *testing.T) {
	store := &assemblyStore{confirmed: ports.AudioArtifact{Path: "/audio/confirmed.audio", Size: 12}}
	storage := &assemblyStorage{artifact: ports.AudioArtifact{Path: "/audio/candidate.audio", Size: 12}}
	service := NewUploadService(store, storage, 1024, 128, time.Minute)
	if err := service.ProcessAssembly(context.Background(), assemblyCompletion().Job, assemblyCompletion()); err != nil {
		t.Fatalf("ProcessAssembly() error = %v", err)
	}
	if len(storage.deletedPaths) != 1 || storage.deletedPaths[0] != "/audio/candidate.audio" {
		t.Errorf("deleted candidates = %v, want only duplicate candidate", storage.deletedPaths)
	}
	if storage.deleteCalls != 1 {
		t.Errorf("source cleanup calls = %d, want 1 after confirmed duplicate", storage.deleteCalls)
	}
}

func TestProcessAssemblyIgnoresPostCommitCleanupError(t *testing.T) {
	store := &assemblyStore{}
	storage := &assemblyStorage{
		artifact:       ports.AudioArtifact{Path: "/audio/confirmed.audio", Size: 12},
		deletePartsErr: errors.New("cleanup unavailable"),
	}
	service := NewUploadService(store, storage, 1024, 128, time.Minute)
	if err := service.ProcessAssembly(context.Background(), assemblyCompletion().Job, assemblyCompletion()); err != nil {
		t.Fatalf("ProcessAssembly() returned post-commit cleanup error: %v", err)
	}
	if store.recordCalls != 1 || storage.deleteCalls != 1 {
		t.Errorf("assembly calls: record=%d cleanup=%d, want one of each", store.recordCalls, storage.deleteCalls)
	}
}

func TestProcessAssemblyPreservesCandidateAfterUnknownStoreOutcome(t *testing.T) {
	store := &assemblyStore{recordErr: errors.New("connection lost")}
	storage := &assemblyStorage{artifact: ports.AudioArtifact{Path: "/audio/candidate.audio", Size: 12}}
	service := NewUploadService(store, storage, 1024, 128, time.Minute)
	if err := service.ProcessAssembly(context.Background(), assemblyCompletion().Job, assemblyCompletion()); err == nil {
		t.Fatal("ProcessAssembly() error = nil")
	}
	if len(storage.deletedPaths) != 0 || storage.deleteCalls != 0 {
		t.Errorf("files deleted with unknown transaction outcome: candidates=%v parts=%d", storage.deletedPaths, storage.deleteCalls)
	}
}

func assemblyCompletion() domain.CompletionResult {
	return domain.CompletionResult{
		Upload:  domain.UploadSession{ID: 7, PartCount: 1, FileSize: 12, ChecksumSHA256: make([]byte, 32)},
		Meeting: domain.Meeting{ID: 11},
		Job:     domain.ProcessingJob{ID: 13},
	}
}

type assemblyStorage struct {
	artifact       ports.AudioArtifact
	err            error
	paths          []string
	deletedPaths   []string
	deletePartsErr error
	assembleCalls  int
	deleteCalls    int
}

func (s *assemblyStorage) WritePart(context.Context, int64, int, io.Reader, int64) (ports.AudioArtifact, error) {
	return ports.AudioArtifact{}, nil
}

func (s *assemblyStorage) DeletePart(_ context.Context, path string) error {
	s.deletedPaths = append(s.deletedPaths, path)
	return nil
}

func (s *assemblyStorage) Assemble(_ context.Context, _, _ int64, paths []string, _ int64, _ []byte) (ports.AudioArtifact, error) {
	s.assembleCalls++
	s.paths = append([]string(nil), paths...)
	return s.artifact, s.err
}

func (s *assemblyStorage) DeleteParts(context.Context, int64) error {
	s.deleteCalls++
	return s.deletePartsErr
}

func (s *assemblyStorage) DeleteUpload(context.Context, int64) error {
	return nil
}

func (s *assemblyStorage) DeleteNormalized(context.Context, int64) error {
	return nil
}

type assemblyStore struct {
	completion  domain.CompletionResult
	confirmed   ports.AudioArtifact
	inserted    bool
	recordErr   error
	recordCalls int
}

func (s *assemblyStore) CreateUpload(_ context.Context, session domain.UploadSession) (domain.UploadSession, error) {
	session.ID = 7
	return session, nil
}

func (s *assemblyStore) UploadByID(context.Context, int64, int64) (domain.UploadSession, error) {
	return domain.UploadSession{}, nil
}

func (s *assemblyStore) PartByNumber(context.Context, int64, int64, int) (domain.UploadPart, error) {
	return domain.UploadPart{}, nil
}

func (s *assemblyStore) SavePart(_ context.Context, _ int64, part domain.UploadPart) (domain.UploadPart, bool, error) {
	return part, true, nil
}

func (s *assemblyStore) ListParts(context.Context, int64, int64) ([]domain.UploadPart, error) {
	return []domain.UploadPart{{UploadID: 7, PartNumber: 1, Path: "/audio/part"}}, nil
}

func (s *assemblyStore) CompleteUpload(context.Context, int64, int64, string, time.Time) (domain.CompletionResult, error) {
	return s.completion, nil
}

func (s *assemblyStore) RecordAssembly(_ context.Context, _ domain.ProcessingJob, _ domain.CompletionResult, artifact ports.AudioArtifact) (ports.AudioArtifact, bool, error) {
	s.recordCalls++
	if s.recordErr != nil {
		return ports.AudioArtifact{}, false, s.recordErr
	}
	if s.confirmed.Path == "" {
		return artifact, true, nil
	}
	return s.confirmed, s.inserted, nil
}

func (s *assemblyStore) ExpireUploads(context.Context, time.Time) ([]domain.UploadSession, error) {
	return nil, nil
}
