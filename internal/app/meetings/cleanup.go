package meetings

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

const storageOrphanAge = 24 * time.Hour

type reconciliationStore interface {
	ReferencedPaths(context.Context) ([]string, error)
	CompletedUploadIDs(context.Context) ([]int64, error)
}

type storageReconciler interface {
	Reconcile(context.Context, []string, []int64, time.Time) error
}

type UploadOption func(*UploadService)

func WithUploadClock(now func() time.Time) UploadOption {
	return func(service *UploadService) {
		service.now = now
	}
}

func (s *UploadService) CleanupExpiredUploads(ctx context.Context) error {
	sessions, err := s.store.ExpireUploads(ctx, s.now())
	if err != nil {
		return fmt.Errorf("expire uploads: %w", err)
	}
	var cleanupErrors []error
	for _, session := range sessions {
		if err := s.storage.DeleteUpload(ctx, session.ID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("delete upload %d: %w", session.ID, err))
		}
	}
	return errors.Join(cleanupErrors...)
}

func (s *UploadService) ReconcileStorage(ctx context.Context) error {
	store, ok := s.store.(reconciliationStore)
	if !ok {
		return fmt.Errorf("upload store does not support reconciliation")
	}
	storage, ok := s.storage.(storageReconciler)
	if !ok {
		return fmt.Errorf("audio storage does not support reconciliation")
	}
	referencedPaths, err := store.ReferencedPaths(ctx)
	if err != nil {
		return fmt.Errorf("list referenced paths: %w", err)
	}
	completedUploadIDs, err := store.CompletedUploadIDs(ctx)
	if err != nil {
		return fmt.Errorf("list completed uploads: %w", err)
	}
	if err := storage.Reconcile(ctx, referencedPaths, completedUploadIDs, s.now().Add(-storageOrphanAge)); err != nil {
		return fmt.Errorf("reconcile audio storage: %w", err)
	}
	return nil
}

func (s *UploadService) RunCleanup(ctx context.Context, interval time.Duration) {
	logging.FromContext(ctx).Info("upload cleanup started", zap.String("component", "cleanup"))
	defer logging.FromContext(ctx).Info("upload cleanup stopped", zap.String("component", "cleanup"))
	if ctx.Err() != nil {
		return
	}
	s.runCleanup(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runCleanup(ctx)
		}
	}
}

func (s *UploadService) runCleanup(ctx context.Context) {
	logging.FromContext(ctx).Debug("upload cleanup tick", zap.String("component", "cleanup"))
	if err := s.CleanupExpiredUploads(ctx); err != nil && ctx.Err() == nil {
		logging.FromContext(ctx).Error("upload cleanup failed",
			zap.String("component", "cleanup"),
			zap.String("reason_code", "cleanup_failed"),
		)
	}
	if err := s.ReconcileStorage(ctx); err != nil && ctx.Err() == nil {
		logging.FromContext(ctx).Error("audio storage reconciliation failed",
			zap.String("component", "cleanup"),
			zap.String("reason_code", "storage_reconciliation_failed"),
		)
	}
}
