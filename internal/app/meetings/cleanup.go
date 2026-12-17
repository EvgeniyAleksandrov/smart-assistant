package meetings

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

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

func (s *UploadService) RunCleanup(ctx context.Context, interval time.Duration) {
	logging.FromContext(ctx).Info("upload cleanup started", zap.String("component", "cleanup"))
	defer logging.FromContext(ctx).Info("upload cleanup stopped", zap.String("component", "cleanup"))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			logging.FromContext(ctx).Debug("upload cleanup tick", zap.String("component", "cleanup"))
			if err := s.CleanupExpiredUploads(ctx); err != nil && ctx.Err() == nil {
				logging.FromContext(ctx).Error("upload cleanup failed",
					zap.String("component", "cleanup"),
					zap.String("reason_code", "cleanup_failed"),
				)
			}
		}
	}
}
