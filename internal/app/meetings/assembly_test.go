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

func assemblyCompletion() domain.CompletionResult {
	return domain.CompletionResult{
		Upload:  domain.UploadSession{ID: 7, PartCount: 1, FileSize: 12, ChecksumSHA256: make([]byte, 32)},
		Meeting: domain.Meeting{ID: 11},
		Job:     domain.ProcessingJob{ID: 13},
	}
}

type assemblyStorage struct {
	artifact      ports.AudioArtifact
	err           error
	paths         []string
	assembleCalls int
	deleteCalls   int
}

func (s *assemblyStorage) WritePart(context.Context, int64, int, io.Reader, int64) (ports.AudioArtifact, error) {
	return ports.AudioArtifact{}, nil
}

func (s *assemblyStorage) DeletePart(context.Context, string) error {
	return nil
}

func (s *assemblyStorage) Assemble(_ context.Context, _, _ int64, paths []string, _ int64, _ []byte) (ports.AudioArtifact, error) {
	s.assembleCalls++
	s.paths = append([]string(nil), paths...)
	return s.artifact, s.err
}

func (s *assemblyStorage) DeleteParts(context.Context, int64) error {
	s.deleteCalls++
	return nil
}

func (s *assemblyStorage) DeleteUpload(context.Context, int64) error {
	return nil
}

func (s *assemblyStorage) DeleteNormalized(context.Context, int64) error {
	return nil
}

type assemblyStore struct {
	completion  domain.CompletionResult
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

func (s *assemblyStore) RecordAssembly(context.Context, domain.ProcessingJob, domain.CompletionResult, ports.AudioArtifact) error {
	s.recordCalls++
	return nil
}

func (s *assemblyStore) ExpireUploads(context.Context, time.Time) ([]domain.UploadSession, error) {
	return nil, nil
}
