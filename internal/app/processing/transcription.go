package processing

import (
	"context"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type TranscriptionSplitter interface {
	SplitTranscription(context.Context, int64, string) ([]domain.TranscriptionPart, error)
	DeleteTranscriptionParts(context.Context, []domain.TranscriptionPart) error
}

type TranscriptionPartStore interface {
	TranscriptionParts(context.Context, int64) ([]domain.TranscriptionPart, error)
	RegisterTranscriptionParts(context.Context, domain.ProcessingJob, []domain.TranscriptionPart) error
	SaveTranscriptionPart(context.Context, domain.ProcessingJob, domain.TranscriptionPart) error
	CompleteTranscription(context.Context, domain.ProcessingJob) error
}

func (p *Pipeline) transcribeParts(ctx context.Context, job domain.ProcessingJob, state domain.PipelineState, logStoreError func(string)) JobResult {
	store, ok := p.store.(TranscriptionPartStore)
	if !ok {
		logStoreError("transcription_store_invalid")
		return storeErrorResult(job, nil)
	}
	parts, err := store.TranscriptionParts(ctx, job.ID)
	if err != nil {
		logStoreError("load_transcription_parts")
		return storeErrorResult(job, err)
	}
	if len(parts) == 0 {
		parts, err = p.splitter.SplitTranscription(ctx, job.ID, state.NormalizedPath)
		if err != nil {
			return p.errorResult(ctx, job, err, StageSpeech)
		}
		if err := store.RegisterTranscriptionParts(ctx, job, parts); err != nil {
			logStoreError("register_transcription_parts")
			return storeErrorResult(job, err)
		}
	}
	for _, part := range parts {
		if part.Text != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return storeErrorResult(job, err)
		}
		release, waitResult, blocked := p.beforeProvider(ctx, p.speechProvider, job, StageSpeech)
		if blocked {
			return waitResult
		}
		result, err := func() (ports.TextResult, error) {
			defer release()
			callCtx, cancel := optionalTimeout(ctx, p.externalTimeout)
			defer cancel()
			return p.speech.Transcribe(callCtx, part.Path)
		}()
		if err != nil {
			return p.providerError(ctx, p.speechProvider, job, err, StageSpeech)
		}
		p.clearProvider(ctx, p.speechProvider)
		part.Text = &result.Text
		part.Language = result.Language
		part.Provider = result.Provider
		part.Model = result.Model
		if err := p.saveTranscriptionPart(ctx, job, store, part); err != nil {
			logStoreError("save_transcription_part")
			return storeErrorResult(job, err)
		}
		if err := ctx.Err(); err != nil {
			return storeErrorResult(job, err)
		}
	}
	saveCtx, cancel := optionalTimeout(context.WithoutCancel(ctx), p.saveTimeout)
	err = store.CompleteTranscription(saveCtx, job)
	cancel()
	if err != nil {
		logStoreError("complete_transcription")
		return storeErrorResult(job, err)
	}
	if result, stop := p.removeTranscriptionParts(ctx, job, logStoreError); stop {
		return result
	}
	return JobResult{Status: domain.JobQueued, Stage: domain.StageSummarizing}
}

func (p *Pipeline) saveTranscriptionPart(ctx context.Context, job domain.ProcessingJob, store TranscriptionPartStore, part domain.TranscriptionPart) error {
	saveCtx, cancel := optionalTimeout(context.WithoutCancel(ctx), p.saveTimeout)
	defer cancel()
	return store.SaveTranscriptionPart(saveCtx, job, part)
}

func (p *Pipeline) removeTranscriptionParts(ctx context.Context, job domain.ProcessingJob, logStoreError func(string)) (JobResult, bool) {
	store, ok := p.store.(TranscriptionPartStore)
	if !ok {
		logStoreError("transcription_store_invalid")
		return storeErrorResult(job, nil), true
	}
	parts, err := store.TranscriptionParts(ctx, job.ID)
	if err != nil {
		logStoreError("load_transcription_parts")
		return storeErrorResult(job, err), true
	}
	cleanupCtx, cancel := optionalTimeout(context.WithoutCancel(ctx), p.saveTimeout)
	defer cancel()
	if err := p.splitter.DeleteTranscriptionParts(cleanupCtx, parts); err != nil {
		logStoreError("delete_transcription_parts")
		return storeErrorResult(job, err), true
	}
	return JobResult{}, false
}
