package localaudio

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (s *Storage) Reconcile(ctx context.Context, referencedPaths []string, completedUploadIDs []int64, olderThan time.Time) error {
	if olderThan.IsZero() {
		return fmt.Errorf("reconciliation cutoff is required")
	}
	referenced := make(map[string]struct{}, len(referencedPaths))
	for _, path := range referencedPaths {
		relative, err := s.safeArtifactPath(path)
		if err != nil {
			continue
		}
		referenced[filepath.Clean(relative)] = struct{}{}
	}
	var cleanupErrors []error
	for _, uploadID := range completedUploadIDs {
		if err := s.DeleteParts(ctx, uploadID); err != nil {
			cleanupErrors = append(cleanupErrors, err)
		}
	}
	for _, cleanup := range []struct {
		parent    string
		child     string
		candidate func(string) bool
	}{
		{parent: "uploads", child: "parts", candidate: isPartCandidate},
		{parent: "meetings", child: ".", candidate: isOriginalCandidate},
	} {
		if err := s.cleanupCandidates(ctx, cleanup.parent, cleanup.child, referenced, olderThan, cleanup.candidate); err != nil {
			cleanupErrors = append(cleanupErrors, err)
		}
	}
	return errors.Join(cleanupErrors...)
}

func (s *Storage) cleanupCandidates(ctx context.Context, parent, child string, referenced map[string]struct{}, olderThan time.Time, candidate func(string) bool) error {
	directories, err := fs.ReadDir(s.root.FS(), parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read reconciliation directory %s: %w", parent, err)
	}
	var cleanupErrors []error
	for _, directory := range directories {
		if !directory.IsDir() || !positiveDecimal(directory.Name()) {
			continue
		}
		directoryPath := filepath.Join(parent, directory.Name(), child)
		entries, err := fs.ReadDir(s.root.FS(), directoryPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("read candidate directory %s: %w", directoryPath, err))
			continue
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(cleanupErrors, err)...)
			}
			if entry.IsDir() || !candidate(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("inspect candidate %s: %w", entry.Name(), err))
				continue
			}
			if !info.ModTime().Before(olderThan) {
				continue
			}
			path := filepath.Join(directoryPath, entry.Name())
			if _, ok := referenced[path]; ok {
				continue
			}
			if err := s.root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("remove orphaned candidate %s: %w", path, err))
			}
		}
	}
	return errors.Join(cleanupErrors...)
}

func positiveDecimal(value string) bool {
	number, err := strconv.ParseInt(value, 10, 64)
	return err == nil && number > 0
}

func isPartCandidate(name string) bool {
	if strings.HasPrefix(name, ".part-") && strings.HasSuffix(name, ".tmp") {
		return true
	}
	if !strings.HasSuffix(name, ".part") {
		return false
	}
	number, _, found := strings.Cut(strings.TrimSuffix(name, ".part"), "-")
	return found && positiveDecimal(number)
}

func isOriginalCandidate(name string) bool {
	if strings.HasPrefix(name, ".assembly-") {
		return true
	}
	return strings.HasPrefix(name, "original-") && strings.HasSuffix(name, ".audio")
}
