package meetings

import (
	"context"
	"fmt"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

func (s *UploadService) CompleteUpload(ctx context.Context, ownerID, uploadID int64, completionKey string) (domain.CompletionResult, error) {
	completionKey = strings.TrimSpace(completionKey)
	if completionKey == "" || len(completionKey) > 128 {
		return domain.CompletionResult{}, fmt.Errorf("%w: invalid completion key", domain.ErrInvalidUpload)
	}
	result, err := s.store.CompleteUpload(ctx, ownerID, uploadID, completionKey, s.now())
	if err != nil {
		logMeetingStoreError(ctx, "complete_upload")
		return domain.CompletionResult{}, fmt.Errorf("complete upload: %w", err)
	}
	select {
	case s.assemblyQueue <- result:
	default:
	}
	logging.FromContext(ctx).Info("upload completed",
		zap.String("component", "upload"),
		zap.Int64("owner_id", ownerID),
		zap.Int64("upload_id", uploadID),
		zap.Int64("meeting_id", result.Meeting.ID),
		zap.Int64("job_id", result.Job.ID),
		zap.String("status", string(result.Job.Status)),
	)
	return result, nil
}

func (s *UploadService) RunAssemblies(ctx context.Context) {
	logging.FromContext(ctx).Info("assembly worker started", zap.String("component", "upload"))
	defer logging.FromContext(ctx).Info("assembly worker stopped", zap.String("component", "upload"))
	for {
		select {
		case <-ctx.Done():
			return
		case result := <-s.assemblyQueue:
			if err := s.ProcessAssembly(ctx, result); err != nil && ctx.Err() == nil {
				logging.FromContext(ctx).Error("assembly attempt failed",
					zap.String("component", "upload"),
					zap.Int64("upload_id", result.Upload.ID),
					zap.Int64("meeting_id", result.Meeting.ID),
					zap.Int64("job_id", result.Job.ID),
					zap.String("reason_code", "assembly_failed"),
				)
			}
		}
	}
}

func (s *UploadService) ProcessAssembly(ctx context.Context, result domain.CompletionResult) error {
	artifact, err := s.storage.Assemble(
		ctx,
		result.Upload.ID,
		result.Meeting.ID,
		result.Upload.PartCount,
		result.Upload.FileSize,
		result.Upload.ChecksumSHA256,
	)
	if err != nil {
		return err
	}
	if err := s.store.RecordAssembly(ctx, result, artifact); err != nil {
		logMeetingStoreError(ctx, "record_assembly")
		return fmt.Errorf("record assembly: %w", err)
	}
	if err := s.storage.DeleteParts(ctx, result.Upload.ID); err != nil {
		return fmt.Errorf("delete assembled parts: %w", err)
	}
	logging.FromContext(ctx).Debug("upload parts deleted",
		zap.String("component", "upload"),
		zap.Int64("upload_id", result.Upload.ID),
	)
	logging.FromContext(ctx).Info("meeting file assembled",
		zap.String("component", "upload"),
		zap.Int64("upload_id", result.Upload.ID),
		zap.Int64("meeting_id", result.Meeting.ID),
		zap.Int64("job_id", result.Job.ID),
		zap.Int64("file_size", artifact.Size),
	)
	return nil
}
