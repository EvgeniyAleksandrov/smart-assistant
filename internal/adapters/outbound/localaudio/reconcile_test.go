package localaudio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReconcilePreservesReferencedFreshAndUnknownFiles(t *testing.T) {
	storage := newTestStorage(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	old := now.Add(-25 * time.Hour)
	fresh := now.Add(-time.Hour)

	oldPart := writeReconcileFile(t, storage, "uploads/7/parts/1-old.part", old)
	referencedPart := writeReconcileFile(t, storage, "uploads/7/parts/2-referenced.part", old)
	freshPart := writeReconcileFile(t, storage, "uploads/7/parts/3-fresh.part", fresh)
	temporaryPart := writeReconcileFile(t, storage, "uploads/7/parts/.part-old.tmp", old)
	unknownPart := writeReconcileFile(t, storage, "uploads/7/parts/notes.txt", old)
	completedPart := writeReconcileFile(t, storage, "uploads/8/parts/1-completed.part", fresh)

	oldOriginal := writeReconcileFile(t, storage, "meetings/21/original-old.audio", old)
	referencedOriginal := writeReconcileFile(t, storage, "meetings/21/original-referenced.audio", old)
	freshOriginal := writeReconcileFile(t, storage, "meetings/21/original-fresh.audio", fresh)
	temporaryOriginal := writeReconcileFile(t, storage, "meetings/21/.assembly-old.tmp", old)
	canonicalOriginal := writeReconcileFile(t, storage, "meetings/21/original.audio", old)
	normalized := writeReconcileFile(t, storage, "meetings/21/normalized.wav", old)

	cutoff := now.Add(-24 * time.Hour)
	if err := storage.Reconcile(context.Background(), []string{referencedPart, referencedOriginal}, []int64{8}, cutoff); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	assertReconcileFile(t, oldPart, false)
	assertReconcileFile(t, temporaryPart, false)
	assertReconcileFile(t, oldOriginal, false)
	assertReconcileFile(t, temporaryOriginal, false)
	assertReconcileFile(t, completedPart, false)
	assertReconcileFile(t, referencedPart, true)
	assertReconcileFile(t, freshPart, true)
	assertReconcileFile(t, unknownPart, true)
	assertReconcileFile(t, referencedOriginal, true)
	assertReconcileFile(t, freshOriginal, true)
	assertReconcileFile(t, canonicalOriginal, true)
	assertReconcileFile(t, normalized, true)
}

func TestReconcileRequiresCutoff(t *testing.T) {
	storage := newTestStorage(t)
	path := writeReconcileFile(t, storage, "uploads/7/parts/1-old.part", time.Now().Add(-25*time.Hour))
	if err := storage.Reconcile(context.Background(), nil, nil, time.Time{}); err == nil {
		t.Fatal("Reconcile() accepted zero cutoff")
	}
	assertReconcileFile(t, path, true)
}

func writeReconcileFile(t *testing.T, storage *Storage, relative string, modified time.Time) string {
	t.Helper()
	absolute := filepath.Join(storage.rootPath, relative)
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

func assertReconcileFile(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Stat(path)
	if want && err != nil {
		t.Errorf("file %s was removed: %v", path, err)
	}
	if !want && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file %s remains: %v", path, err)
	}
}
