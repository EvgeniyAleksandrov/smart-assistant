package processing

import (
	"context"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

func withPipelineFields(ctx context.Context, job domain.ProcessingJob) context.Context {
	return logging.WithFields(ctx,
		zap.String("component", "pipeline"),
		zap.Int64("job_id", job.ID),
		zap.Int64("meeting_id", job.MeetingID),
	)
}

func logPipelineStoreError(ctx context.Context, job domain.ProcessingJob, operation string, started time.Time) {
	logging.FromContext(ctx).Error("pipeline storage failed",
		zap.String("operation", operation),
		zap.String("stage", string(job.Stage)),
		zap.Int("attempt", job.Attempt),
		zap.String("reason_code", "storage_failed"),
		zap.Duration("duration", time.Since(started)),
	)
}

func logPipelineGateError(ctx context.Context, provider, operation string) {
	logging.FromContext(ctx).Error("provider gate update failed",
		zap.String("provider", provider),
		zap.String("operation", operation),
		zap.String("reason_code", "gate_update_failed"),
	)
}

func logPipelineResult(ctx context.Context, job domain.ProcessingJob, provider string, started time.Time, result JobResult) {
	fields := []zap.Field{
		zap.String("stage", string(job.Stage)),
		zap.String("next_stage", string(result.Stage)),
		zap.String("status", string(result.Status)),
		zap.Int("attempt", job.Attempt),
		zap.Duration("duration", time.Since(started)),
	}
	if provider != "" {
		fields = append(fields, zap.String("provider", provider))
	}
	if result.ReasonCode != nil {
		fields = append(fields, zap.String("reason_code", *result.ReasonCode))
	}
	if result.Reason != nil {
		fields = append(fields, zap.String("reason", *result.Reason))
	}
	if result.NextAttemptAt != nil {
		fields = append(fields, zap.Time("next_attempt_at", *result.NextAttemptAt))
	}
	logger := logging.FromContext(ctx).With(fields...)
	message := "processing stage completed"
	if provider != "" {
		message = "provider call completed"
	}
	switch result.Status {
	case domain.JobWaiting:
		message = "processing job waiting"
		if provider != "" {
			message = "provider call waiting"
		}
		logger.Warn(message)
	case domain.JobFailed:
		message = "processing job failed"
		if provider != "" {
			message = "provider call failed"
		}
		logger.Error(message)
	default:
		logger.Info(message)
	}
}
