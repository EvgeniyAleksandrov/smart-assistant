package meetings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/localaudio"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

type reconciliationTestStore struct {
	uploadTestStore
	referencedPaths    []string
	completedUploadIDs []int64
}

func (s *reconciliationTestStore) ReferencedPaths(context.Context) ([]string, error) {
	return s.referencedPaths, nil
}

func (s *reconciliationTestStore) CompletedUploadIDs(context.Context) ([]int64, error) {
	return s.completedUploadIDs, nil
}

type reconciliationTestStorage struct {
	ports.AudioStorage
	done chan struct{}
	once sync.Once
}

func (s *reconciliationTestStorage) Reconcile(context.Context, []string, []int64, time.Time) error {
	s.once.Do(func() { close(s.done) })
	return nil
}

func TestRunCleanupReconcilesImmediately(t *testing.T) {
	storage, _ := newReconciliationStorage(t)
	wrapped := &reconciliationTestStorage{AudioStorage: storage, done: make(chan struct{})}
	service := NewUploadService(&reconciliationTestStore{}, wrapped, 1024, 4, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		service.RunCleanup(ctx, time.Hour)
	}()
	select {
	case <-wrapped.done:
	case <-time.After(2 * time.Second):
		t.Fatal("initial reconciliation did not run")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup did not stop")
	}
}

func TestReconcileStorageRemovesOriginalWithoutAsset(t *testing.T) {
	storage, root := newReconciliationStorage(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	orphan := writeReconciliationFile(t, root, "meetings/21/original-orphan.audio", now.Add(-25*time.Hour))
	service := NewUploadService(&reconciliationTestStore{}, storage, 1024, 4, time.Hour, WithUploadClock(func() time.Time { return now }))
	if err := service.ReconcileStorage(context.Background()); err != nil {
		t.Fatalf("ReconcileStorage() error = %v", err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphaned original remains: %v", err)
	}
}

func TestReconcileStorageRemovesPartsAfterAssetCommit(t *testing.T) {
	storage, root := newReconciliationStorage(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	original := writeReconciliationFile(t, root, "meetings/21/original-confirmed.audio", now)
	part := writeReconciliationFile(t, root, "uploads/7/parts/1-confirmed.part", now)
	store := &reconciliationTestStore{referencedPaths: []string{original}, completedUploadIDs: []int64{7}}
	service := NewUploadService(store, storage, 1024, 4, time.Hour, WithUploadClock(func() time.Time { return now }))
	if err := service.ReconcileStorage(context.Background()); err != nil {
		t.Fatalf("ReconcileStorage() error = %v", err)
	}
	if _, err := os.Stat(original); err != nil {
		t.Errorf("confirmed original was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(part)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("parts remain after asset commit: %v", err)
	}
}

func newReconciliationStorage(t *testing.T) (*localaudio.Storage, string) {
	t.Helper()
	root := t.TempDir()
	storage, err := localaudio.NewStorage(root)
	if err != nil {
		t.Fatalf("NewStorage() error = %v", err)
	}
	t.Cleanup(func() {
		if err := storage.Close(); err != nil {
			t.Errorf("close storage: %v", err)
		}
	})
	return storage, root
}

func writeReconciliationFile(t *testing.T, root, relative string, modified time.Time) string {
	t.Helper()
	absolute := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(absolute), 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(absolute, []byte(relative), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.Chtimes(absolute, modified, modified); err != nil {
		t.Fatalf("Chtimes() error = %v", err)
	}
	return absolute
}
