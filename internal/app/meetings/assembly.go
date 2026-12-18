package meetings

import (
	"context"
	"errors"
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

func (s *UploadService) ProcessAssembly(ctx context.Context, job domain.ProcessingJob, result domain.CompletionResult) error {
	parts, err := s.store.ListParts(ctx, result.Upload.OwnerID, result.Upload.ID)
	if err != nil {
		logMeetingStoreError(ctx, "list_upload_parts")
		return fmt.Errorf("list upload parts: %w", err)
	}
	if len(parts) != result.Upload.PartCount {
		return fmt.Errorf("%w: got %d of %d parts", domain.ErrUploadIncomplete, len(parts), result.Upload.PartCount)
	}
	paths := make([]string, len(parts))
	for i, part := range parts {
		if part.UploadID != result.Upload.ID || part.PartNumber != i+1 {
			return fmt.Errorf("%w: expected part %d", domain.ErrUploadIncomplete, i+1)
		}
		paths[i] = part.Path
	}
	artifact, err := s.storage.Assemble(
		ctx,
		result.Upload.ID,
		result.Meeting.ID,
		paths,
		result.Upload.FileSize,
		result.Upload.ChecksumSHA256,
	)
	if err != nil {
		return err
	}
	confirmed, inserted, err := s.store.RecordAssembly(ctx, job, result, artifact)
	if err != nil {
		if errors.Is(err, domain.ErrJobUnavailable) || errors.Is(err, domain.ErrUploadConflict) {
			_ = s.storage.DeletePart(ctx, artifact.Path)
		}
		logMeetingStoreError(ctx, "record_assembly")
		return fmt.Errorf("record assembly: %w", err)
	}
	if !inserted && confirmed.Path != artifact.Path {
		_ = s.storage.DeletePart(ctx, artifact.Path)
	}
	artifact = confirmed
	if err := s.storage.DeleteParts(ctx, result.Upload.ID); err != nil {
		logging.FromContext(ctx).Warn("upload parts cleanup failed",
			zap.String("component", "upload"),
			zap.Int64("upload_id", result.Upload.ID),
			zap.String("reason_code", "upload_cleanup_failed"),
		)
	} else {
		logging.FromContext(ctx).Debug("upload parts deleted",
			zap.String("component", "upload"),
			zap.Int64("upload_id", result.Upload.ID),
		)
	}
	logging.FromContext(ctx).Info("meeting file assembled",
		zap.String("component", "upload"),
		zap.Int64("upload_id", result.Upload.ID),
		zap.Int64("meeting_id", result.Meeting.ID),
		zap.Int64("job_id", result.Job.ID),
		zap.Int64("file_size", artifact.Size),
	)
	return nil
}
