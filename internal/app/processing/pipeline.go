package processing

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type PipelineStore interface {
	PipelineState(context.Context, int64) (domain.PipelineState, error)
	SaveNormalized(context.Context, domain.ProcessingJob, ports.AudioArtifact, ports.MediaInfo) error
	SaveTranscription(context.Context, domain.ProcessingJob, domain.Transcription) error
	SaveSummary(context.Context, domain.ProcessingJob, domain.Summary) error
}

type AssemblyProcessor interface {
	ProcessAssembly(context.Context, domain.ProcessingJob, domain.CompletionResult) error
	DeleteNormalized(context.Context, domain.PipelineState) error
}

type RetryCalculator interface {
	Delay(int, time.Duration) time.Duration
}

type Pipeline struct {
	store           PipelineStore
	assembly        AssemblyProcessor
	media           ports.MediaProcessor
	speech          ports.SpeechClient
	llm             ports.LLMClient
	retryDelay      time.Duration
	retryCalculator RetryCalculator
	externalTimeout time.Duration
	saveTimeout     time.Duration
	now             func() time.Time
	gate            *ProviderGate
	speechProvider  string
	llmProvider     string
	summarizer      JobSummarizer
	splitter        TranscriptionSplitter
}

type JobSummarizer interface {
	Summarize(context.Context, domain.ProcessingJob, string) (domain.Summary, error)
}

type PipelineOption func(*Pipeline)

func WithProviderGate(gate *ProviderGate) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.gate = gate
	}
}

func WithProviderNames(speech, llm string) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.speechProvider = speech
		pipeline.llmProvider = llm
	}
}

func WithJobSummarizer(summarizer JobSummarizer) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.summarizer = summarizer
	}
}

func WithTranscriptionSplitter(splitter TranscriptionSplitter) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.splitter = splitter
	}
}

func WithRetryCalculator(calculator RetryCalculator) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.retryCalculator = calculator
	}
}

func WithExternalTimeout(timeout time.Duration) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.externalTimeout = timeout
	}
}

func WithSaveTimeout(timeout time.Duration) PipelineOption {
	return func(pipeline *Pipeline) {
		pipeline.saveTimeout = timeout
	}
}

func NewPipeline(store PipelineStore, assembly AssemblyProcessor, media ports.MediaProcessor, speech ports.SpeechClient, llm ports.LLMClient, retryDelay time.Duration, options ...PipelineOption) *Pipeline {
	pipeline := &Pipeline{store: store, assembly: assembly, media: media, speech: speech, llm: llm, retryDelay: retryDelay, now: time.Now, speechProvider: "speech", llmProvider: "llm"}
	for _, option := range options {
		option(pipeline)
	}
	return pipeline
}

func (p *Pipeline) Process(ctx context.Context, job domain.ProcessingJob) (result JobResult) {
	started := time.Now()
	provider := ""
	logResult := true
	ctx = withPipelineFields(ctx, job)
	defer func() {
		if logResult {
			logPipelineResult(ctx, job, provider, started, result)
		}
	}()
	logStoreError := func(operation string) {
		logResult = false
		logPipelineStoreError(ctx, job, operation, started)
	}
	state, err := p.store.PipelineState(ctx, job.ID)
	if err != nil {
		logStoreError("load_state")
		return storeErrorResult(job, err)
	}
	switch job.Stage {
	case domain.StageAssembling:
		if state.OriginalPath == "" {
			if err := p.assembly.ProcessAssembly(ctx, job, state.Completion); err != nil {
				return p.errorResult(ctx, job, err, StageAssembly)
			}
			return JobResult{Status: domain.JobQueued, Stage: domain.StageNormalizing, TransitionSaved: true}
		}
		return JobResult{Status: domain.JobQueued, Stage: domain.StageNormalizing}
	case domain.StageNormalizing:
		if state.NormalizedPath == "" {
			outputPath := filepath.Join(filepath.Dir(state.OriginalPath), "normalized.wav")
			artifact, info, err := p.normalize(ctx, state.OriginalPath, outputPath)
			if err != nil {
				return p.errorResult(ctx, job, err, StageNormalization)
			}
			if err := p.store.SaveNormalized(ctx, job, artifact, info); err != nil {
				logStoreError("save_normalized")
				return storeErrorResult(job, err)
			}
		}
		return JobResult{Status: domain.JobQueued, Stage: domain.StageTranscribing}
	case domain.StageTranscribing:
		if state.Transcription == nil && p.splitter != nil {
			provider = p.speechProvider
			return p.transcribeParts(ctx, job, state, logStoreError)
		}
		if state.Transcription == nil {
			provider = p.speechProvider
			release, waitResult, blocked := p.beforeProvider(ctx, p.speechProvider, job, StageSpeech)
			if blocked {
				return waitResult
			}
			result, err := func() (ports.TextResult, error) {
				defer release()
				callCtx, cancel := optionalTimeout(ctx, p.externalTimeout)
				defer cancel()
				return p.speech.Transcribe(callCtx, state.NormalizedPath)
			}()
			if err != nil {
				return p.providerError(ctx, p.speechProvider, job, err, StageSpeech)
			}
			p.clearProvider(ctx, p.speechProvider)
			transcription := domain.Transcription{
				MeetingID: state.Completion.Meeting.ID,
				Text:      result.Text,
				Language:  result.Language,
				Provider:  result.Provider,
				Model:     result.Model,
				CreatedAt: p.now(),
			}
			if err := p.saveTranscription(ctx, job, transcription); err != nil {
				logStoreError("save_transcription")
				return storeErrorResult(job, err)
			}
		}
		if p.splitter != nil {
			if result, stop := p.removeTranscriptionParts(ctx, job, logStoreError); stop {
				return result
			}
		}
		return JobResult{Status: domain.JobQueued, Stage: domain.StageSummarizing}
	case domain.StageSummarizing:
		if state.Summary == nil {
			if state.Transcription == nil {
				return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed, ReasonCode: reasonPointer("transcription_missing"), Reason: reasonPointer("transcription is missing")}
			}
			provider = p.llmProvider
			var err error
			summary := domain.Summary{MeetingID: state.Completion.Meeting.ID, CreatedAt: p.now()}
			if p.summarizer != nil {
				summary, err = p.summarizer.Summarize(ctx, job, state.Transcription.Text)
			} else {
				release, waitResult, blocked := p.beforeProvider(ctx, p.llmProvider, job, StageSummarization)
				if blocked {
					return waitResult
				}
				result, callErr := func() (ports.TextResult, error) {
					defer release()
					callCtx, cancel := optionalTimeout(ctx, p.externalTimeout)
					defer cancel()
					return p.llm.Summarize(callCtx, state.Transcription.Text)
				}()
				err = callErr
				summary.Text = result.Text
				summary.Provider = result.Provider
				summary.Model = result.Model
			}
			if err != nil {
				return p.providerError(ctx, p.llmProvider, job, err, StageSummarization)
			}
			p.clearProvider(ctx, p.llmProvider)
			summary.MeetingID = state.Completion.Meeting.ID
			if summary.CreatedAt.IsZero() {
				summary.CreatedAt = p.now()
			}
			if err := p.saveSummary(ctx, job, summary); err != nil {
				logStoreError("save_summary")
				return storeErrorResult(job, err)
			}
		}
		if err := p.assembly.DeleteNormalized(ctx, state); err != nil {
			logStoreError("delete_normalized")
			return JobResult{Status: domain.JobQueued, Stage: domain.StageSummarizing}
		}
		return JobResult{Status: domain.JobCompleted, Stage: domain.StageCompleted}
	default:
		return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed, ReasonCode: reasonPointer("invalid_stage"), Reason: reasonPointer("processing stage is invalid")}
	}
}

func (p *Pipeline) normalize(ctx context.Context, inputPath, outputPath string) (ports.AudioArtifact, ports.MediaInfo, error) {
	info, err := p.media.Normalize(ctx, inputPath, outputPath)
	if err != nil {
		return ports.AudioArtifact{}, ports.MediaInfo{}, err
	}
	return ports.AudioArtifact{Path: outputPath}, info, nil
}

func (p *Pipeline) saveTranscription(ctx context.Context, job domain.ProcessingJob, transcription domain.Transcription) error {
	saveCtx, cancel := optionalTimeout(context.WithoutCancel(ctx), p.saveTimeout)
	defer cancel()
	return p.store.SaveTranscription(saveCtx, job, transcription)
}

func (p *Pipeline) saveSummary(ctx context.Context, job domain.ProcessingJob, summary domain.Summary) error {
	saveCtx, cancel := optionalTimeout(context.WithoutCancel(ctx), p.saveTimeout)
	defer cancel()
	return p.store.SaveSummary(saveCtx, job, summary)
}

func (p *Pipeline) beforeProvider(ctx context.Context, provider string, job domain.ProcessingJob, stage ErrorStage) (func(), JobResult, bool) {
	if p.gate == nil {
		return func() {}, JobResult{}, false
	}
	release, err := p.gate.Acquire(ctx, provider)
	if err != nil {
		return nil, p.errorResult(ctx, job, err, stage), true
	}
	return release, JobResult{}, false
}

func (p *Pipeline) providerError(ctx context.Context, provider string, job domain.ProcessingJob, err error, stage ErrorStage) JobResult {
	policy := ClassifyError(err, stage)
	if p.gate != nil && policy.Action == ActionWaitProvider && ctx.Err() == nil {
		result := p.waitingResult(job, policy, stage)
		if result.Status == domain.JobWaiting && result.NextAttemptAt != nil {
			if err := p.gate.Block(ctx, provider, *result.NextAttemptAt, *result.ReasonCode); err != nil {
				logPipelineGateError(ctx, provider, "block")
			}
		}
		return result
	}
	return p.errorResult(ctx, job, err, stage)
}

func (p *Pipeline) clearProvider(ctx context.Context, provider string) {
	if p.gate != nil {
		if err := p.gate.Clear(ctx, provider); err != nil {
			logPipelineGateError(ctx, provider, "clear")
		}
	}
}

func storeErrorResult(job domain.ProcessingJob, err error) JobResult {
	return JobResult{Status: domain.JobQueued, Stage: job.Stage, ClaimLost: errors.Is(err, domain.ErrJobUnavailable)}
}

func (p *Pipeline) errorResult(ctx context.Context, job domain.ProcessingJob, err error, stage ErrorStage) JobResult {
	if errors.Is(err, domain.ErrJobUnavailable) {
		return storeErrorResult(job, err)
	}
	if ctx.Err() != nil {
		return storeErrorResult(job, err)
	}
	policy := ClassifyError(err, stage)
	switch policy.Action {
	case ActionQueue:
		return JobResult{Status: domain.JobQueued, Stage: job.Stage, ReasonCode: &policy.ReasonCode}
	case ActionRetry, ActionWaitProvider:
		return p.waitingResult(job, policy, stage)
	default:
		return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed, ReasonCode: &policy.ReasonCode, Reason: &policy.Reason}
	}
}

func (p *Pipeline) waitingResult(job domain.ProcessingJob, policy ErrorPolicy, stage ErrorStage) JobResult {
	policy, transientFailures, providerWaitFailures := ApplyRetryBudget(policy, stage, job.TransientFailures, job.ProviderWaitFailures)
	if policy.Action == ActionFail {
		return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed, ReasonCode: &policy.ReasonCode, Reason: &policy.Reason}
	}
	failures := transientFailures
	if policy.Action == ActionWaitProvider {
		failures = providerWaitFailures
	}
	delay := p.retryDelay
	if p.retryCalculator != nil {
		delay = p.retryCalculator.Delay(failures, policy.RetryAfter)
	}
	if delay < policy.RetryAfter {
		delay = policy.RetryAfter
	}
	nextAttempt := p.now().Add(delay)
	return JobResult{Status: domain.JobWaiting, Stage: job.Stage, NextAttemptAt: &nextAttempt, ReasonCode: &policy.ReasonCode}
}

func optionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func reasonPointer(reason string) *string {
	return &reason
}
