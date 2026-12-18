package processing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestPipelineStagesAndResults(t *testing.T) {
	originalClaimID := "original-claim"
	reloadedClaimID := "reloaded-claim"
	store := &fakePipelineStore{state: domain.PipelineState{Completion: domain.CompletionResult{
		Meeting: domain.Meeting{ID: 7},
		Upload:  domain.UploadSession{ID: 11, FileSize: 4, PartCount: 1, ChecksumSHA256: make([]byte, 32)},
		Job:     domain.ProcessingJob{ID: 31, ClaimID: &reloadedClaimID},
	}}}
	assembly := &fakeAssembly{store: store}
	speech := speechmock.New(speechmock.Scenario{Result: ports.TextResult{Text: "full transcript", Language: "ru"}})
	llm := llmmock.New(llmmock.Scenario{Result: ports.TextResult{Text: "short summary"}})
	pipeline := NewPipeline(store, assembly, fakeMedia{}, speech, llm, time.Second)
	job := domain.ProcessingJob{ID: 31, Stage: domain.StageAssembling, ClaimID: &originalClaimID}
	for index := range 4 {
		result := pipeline.Process(context.Background(), job)
		if result.TransitionSaved != (index == 0) {
			t.Errorf("stage %d TransitionSaved = %v", index, result.TransitionSaved)
		}
		job.Stage = result.Stage
	}
	if job.Stage != domain.StageCompleted {
		t.Errorf("final stage = %s, want completed", job.Stage)
	}
	if store.state.Transcription == nil || store.state.Transcription.Text != "full transcript" {
		t.Errorf("transcription = %+v", store.state.Transcription)
	}
	if store.state.Summary == nil || store.state.Summary.Text != "short summary" {
		t.Errorf("summary = %+v", store.state.Summary)
	}
	if assembly.calls != 1 || speech.Calls() != 1 || llm.Calls() != 1 {
		t.Errorf("calls: assembly=%d speech=%d llm=%d", assembly.calls, speech.Calls(), llm.Calls())
	}
	if assembly.deletedNormalized != 1 {
		t.Errorf("normalized WAV deletions = %d, want 1", assembly.deletedNormalized)
	}
	assertClaimIDs(t, store.savedClaims, originalClaimID)
	if assembly.claimed.ClaimID == nil || *assembly.claimed.ClaimID != originalClaimID {
		t.Errorf("assembly claim = %+v, want %q", assembly.claimed, originalClaimID)
	}
}

func assertClaimIDs(t *testing.T, jobs []domain.ProcessingJob, want string) {
	t.Helper()
	if len(jobs) == 0 {
		t.Fatal("no claimed jobs were saved")
	}
	for _, job := range jobs {
		if job.ClaimID == nil || *job.ClaimID != want {
			t.Errorf("saved claim ID = %v, want %q", job.ClaimID, want)
		}
	}
}

func TestPipelineProviderErrorPolicies(t *testing.T) {
	tests := []struct {
		name       string
		kind       ports.ProviderErrorKind
		retryAfter time.Duration
		wantStatus domain.JobStatus
	}{
		{name: "permanent", kind: ports.ProviderPermanent, wantStatus: domain.JobFailed},
		{name: "transient", kind: ports.ProviderTransient, wantStatus: domain.JobWaiting},
		{name: "rate limit", kind: ports.ProviderRateLimited, retryAfter: time.Minute, wantStatus: domain.JobWaiting},
		{name: "misconfigured", kind: ports.ProviderMisconfigured, wantStatus: domain.JobFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
			speech := speechmock.New(speechmock.Scenario{Err: &ports.ProviderError{Kind: tt.kind, RetryAfter: tt.retryAfter}})
			pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Second)
			result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
			if result.Status != tt.wantStatus {
				t.Errorf("status = %s, want %s", result.Status, tt.wantStatus)
			}
			if tt.retryAfter > 0 {
				if result.NextAttemptAt == nil || time.Until(*result.NextAttemptAt) < 59*time.Second {
					t.Errorf("Retry-After was not honored: %v", result.NextAttemptAt)
				}
			}
		})
	}
}

func TestPipelineAssemblyErrorsUseCommonPolicy(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		status     domain.JobStatus
		reasonCode string
		reason     string
	}{
		{name: "checksum", err: domain.ErrChecksumMismatch, status: domain.JobFailed, reasonCode: "checksum_mismatch", reason: "uploaded file checksum does not match"},
		{name: "missing source", err: domain.ErrSourceMissing, status: domain.JobFailed, reasonCode: "source_missing", reason: "source file is missing"},
		{name: "filesystem", err: errors.New("private filesystem details"), status: domain.JobFailed, reasonCode: "processing_failed", reason: "file assembly failed"},
		{name: "cancellation", err: context.Canceled, status: domain.JobQueued, reasonCode: "canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakePipelineStore{}
			assembly := &fakeAssembly{err: tt.err}
			pipeline := NewPipeline(store, assembly, nil, nil, nil, time.Second)
			result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageAssembling})
			if result.Status != tt.status || result.ReasonCode == nil || *result.ReasonCode != tt.reasonCode {
				t.Errorf("assembly result = %+v, want status=%s reason_code=%s", result, tt.status, tt.reasonCode)
			}
			if tt.reason == "" && result.Reason != nil {
				t.Errorf("non-terminal reason = %q, want empty", *result.Reason)
			}
			if tt.reason != "" && (result.Reason == nil || *result.Reason != tt.reason) {
				t.Errorf("terminal reason = %v, want %q", result.Reason, tt.reason)
			}
		})
	}
}

func TestPipelineClaimLostDoesNotFailJob(t *testing.T) {
	t.Run("load state", func(t *testing.T) {
		pipeline := NewPipeline(&fakePipelineStore{err: domain.ErrJobUnavailable}, &fakeAssembly{}, nil, nil, nil, time.Second)
		result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
		if result.Status != domain.JobQueued || !result.ClaimLost || result.ReasonCode != nil {
			t.Errorf("claim loss result = %+v, want queued with ClaimLost", result)
		}
	})
	t.Run("assembly", func(t *testing.T) {
		pipeline := NewPipeline(&fakePipelineStore{}, &fakeAssembly{err: domain.ErrJobUnavailable}, nil, nil, nil, time.Second)
		result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageAssembling})
		if result.Status != domain.JobQueued || !result.ClaimLost || result.ReasonCode != nil {
			t.Errorf("claim loss result = %+v, want queued with ClaimLost", result)
		}
	})
}

func TestPipelineRetryBackoffUsesTransientFailures(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name       string
		failures   int
		random     float64
		retryAfter time.Duration
		wantDelay  time.Duration
	}{
		{name: "initial", random: 0.5, wantDelay: 75 * time.Millisecond},
		{name: "exponential", failures: 1, random: 0.5, wantDelay: 150 * time.Millisecond},
		{name: "maximum", failures: 3, random: 0.5, wantDelay: 400 * time.Millisecond},
		{name: "lower jitter", random: 0, wantDelay: 50 * time.Millisecond},
		{name: "upper jitter", random: 1, wantDelay: 100 * time.Millisecond},
		{name: "retry after floor", random: 0.5, retryAfter: time.Second, wantDelay: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			retryer, err := NewRetryer(100*time.Millisecond, 400*time.Millisecond, 0, WithRetryRandom(func() float64 { return tt.random }))
			if err != nil {
				t.Fatalf("NewRetryer() error = %v", err)
			}
			store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
			speech := speechmock.New(speechmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient, RetryAfter: tt.retryAfter}})
			pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Hour, WithRetryCalculator(retryer))
			pipeline.now = func() time.Time { return now }
			job := domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing, TransientFailures: tt.failures}
			result := pipeline.Process(context.Background(), job)
			if result.NextAttemptAt == nil || result.NextAttemptAt.Sub(now) != tt.wantDelay {
				t.Errorf("retry delay = %v, want %s", result.NextAttemptAt, tt.wantDelay)
			}
		})
	}
}

func TestPipelineExternalAttemptTimeouts(t *testing.T) {
	t.Run("speech", func(t *testing.T) {
		store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
		speech := speechmock.New(speechmock.Scenario{Delay: time.Second})
		llm := llmmock.New()
		pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llm, time.Second, WithExternalTimeout(5*time.Millisecond))
		result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
		if result.Status != domain.JobWaiting || result.ReasonCode == nil || *result.ReasonCode != "provider_timeout" {
			t.Errorf("timeout result = %+v, want waiting/provider_timeout", result)
		}
		if speech.Calls() != 1 || llm.Calls() != 0 {
			t.Errorf("external calls after Speech timeout: speech=%d llm=%d", speech.Calls(), llm.Calls())
		}
	})

	t.Run("single LLM summary", func(t *testing.T) {
		store := &fakePipelineStore{state: domain.PipelineState{Transcription: &domain.Transcription{Text: "transcript"}}}
		llm := llmmock.New(llmmock.Scenario{Delay: time.Second})
		pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speechmock.New(), llm, time.Second, WithExternalTimeout(5*time.Millisecond))
		result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageSummarizing})
		if result.Status != domain.JobWaiting || result.ReasonCode == nil || *result.ReasonCode != "provider_timeout" {
			t.Errorf("timeout result = %+v, want waiting/provider_timeout", result)
		}
		if llm.Calls() != 1 {
			t.Errorf("LLM calls = %d, want 1", llm.Calls())
		}
	})
}

func TestPipelineParentCancellationQueuesJob(t *testing.T) {
	store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
	speech := speechmock.New(speechmock.Scenario{Delay: time.Second})
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Second, WithExternalTimeout(time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(5*time.Millisecond, cancel)
	defer timer.Stop()
	result := pipeline.Process(ctx, domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if result.Status != domain.JobQueued || result.Stage != domain.StageTranscribing {
		t.Errorf("shutdown result = %+v, want queued/transcribing", result)
	}
	if speech.Calls() != 1 || store.state.Transcription != nil {
		t.Errorf("shutdown calls = %d, transcription = %+v", speech.Calls(), store.state.Transcription)
	}
}

func TestPipelineResumeSkipsCompletedStages(t *testing.T) {
	transcription := &domain.Transcription{Text: "already transcribed"}
	store := &fakePipelineStore{state: domain.PipelineState{
		NormalizedPath: "/audio/normalized.wav",
		Transcription:  transcription,
	}}
	speech := speechmock.New()
	llm := llmmock.New()
	assembly := &fakeAssembly{}
	pipeline := NewPipeline(store, assembly, fakeMedia{}, speech, llm, time.Second)
	result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if result.Stage != domain.StageSummarizing || speech.Calls() != 0 {
		t.Errorf("resume result = %+v, speech calls = %d", result, speech.Calls())
	}
	if assembly.deletedNormalized != 0 {
		t.Error("normalized WAV deleted before completed")
	}
	store.state.Summary = &domain.Summary{Text: "already summarized"}
	result = pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageSummarizing})
	if result.Status != domain.JobCompleted || llm.Calls() != 0 {
		t.Errorf("resume result = %+v, LLM calls = %d", result, llm.Calls())
	}
	if assembly.deletedNormalized != 1 {
		t.Errorf("normalized WAV deletions = %d, want 1", assembly.deletedNormalized)
	}
}

func TestSpeechMockDelayCanBeCanceled(t *testing.T) {
	speech := speechmock.New(speechmock.Scenario{Delay: time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if _, err := speech.Transcribe(ctx, "audio.wav"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Transcribe() error = %v, want DeadlineExceeded", err)
	}
}

func TestPipelineTimeoutOptions(t *testing.T) {
	store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
	pipeline := NewPipeline(
		store,
		&fakeAssembly{},
		fakeMedia{},
		speechmock.New(),
		llmmock.New(),
		time.Second,
		WithExternalTimeout(25*time.Millisecond),
		WithSaveTimeout(50*time.Millisecond),
	)
	if pipeline.externalTimeout != 25*time.Millisecond || pipeline.saveTimeout != 50*time.Millisecond {
		t.Fatalf("timeout options were not applied: external=%s save=%s", pipeline.externalTimeout, pipeline.saveTimeout)
	}
	started := time.Now()
	result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if result.Stage != domain.StageSummarizing {
		t.Fatalf("stage = %s, want summarizing", result.Stage)
	}
	if !store.saveHasDeadline || store.saveDeadline.Sub(started) >= time.Second {
		t.Errorf("configured save deadline was not applied: has=%v deadline=%v", store.saveHasDeadline, store.saveDeadline)
	}

	defaultStore := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
	defaultPipeline := NewPipeline(defaultStore, &fakeAssembly{}, fakeMedia{}, speechmock.New(), llmmock.New(), time.Second)
	defaultPipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if defaultStore.saveHasDeadline {
		t.Error("pipeline applied a hidden fixed save timeout")
	}
}

type fakePipelineStore struct {
	state              domain.PipelineState
	err                error
	savedClaims        []domain.ProcessingJob
	savedWithoutCancel bool
	saveHasDeadline    bool
	saveDeadline       time.Time
}

func (s *fakePipelineStore) PipelineState(context.Context, int64) (domain.PipelineState, error) {
	return s.state, s.err
}

func (s *fakePipelineStore) SaveNormalized(_ context.Context, job domain.ProcessingJob, artifact ports.AudioArtifact, _ ports.MediaInfo) error {
	s.savedClaims = append(s.savedClaims, job)
	s.state.NormalizedPath = artifact.Path
	return nil
}

func (s *fakePipelineStore) SaveTranscription(ctx context.Context, job domain.ProcessingJob, transcription domain.Transcription) error {
	s.savedClaims = append(s.savedClaims, job)
	s.savedWithoutCancel = ctx.Err() == nil
	s.saveDeadline, s.saveHasDeadline = ctx.Deadline()
	s.state.Transcription = &transcription
	return nil
}

func (s *fakePipelineStore) SaveSummary(ctx context.Context, job domain.ProcessingJob, summary domain.Summary) error {
	s.savedClaims = append(s.savedClaims, job)
	s.savedWithoutCancel = ctx.Err() == nil
	s.saveDeadline, s.saveHasDeadline = ctx.Deadline()
	s.state.Summary = &summary
	return nil
}

type fakeAssembly struct {
	store             *fakePipelineStore
	err               error
	claimed           domain.ProcessingJob
	calls             int
	deletedNormalized int
}

func (a *fakeAssembly) ProcessAssembly(_ context.Context, job domain.ProcessingJob, _ domain.CompletionResult) error {
	a.claimed = job
	a.calls++
	if a.err != nil {
		return a.err
	}
	if a.store != nil {
		a.store.state.OriginalPath = "/audio/original.wav"
	}
	return nil
}

func (a *fakeAssembly) DeleteNormalized(_ context.Context, state domain.PipelineState) error {
	a.deletedNormalized++
	if a.store != nil {
		a.store.state.NormalizedPath = ""
	}
	return nil
}

type fakeMedia struct{}

func (fakeMedia) Probe(context.Context, string) (ports.MediaInfo, error) {
	return ports.MediaInfo{}, nil
}

func (fakeMedia) Normalize(_ context.Context, _ string, output string) (ports.MediaInfo, error) {
	return ports.MediaInfo{Codec: "pcm_s16le", SampleRate: 16000, Channels: 1}, nil
}

func TestPipelineSavesResultReceivedAtCancellationBoundary(t *testing.T) {
	store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
	llm := llmmock.New()
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, nil, llm, time.Second, WithSaveTimeout(50*time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	speech := &cancelingSpeech{cancel: cancel, result: ports.TextResult{Text: "boundary result", Language: "ru"}}
	pipeline.speech = speech

	result := pipeline.Process(ctx, domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if store.state.Transcription == nil || store.state.Transcription.Text != "boundary result" {
		t.Fatalf("boundary transcription was not saved: %+v", store.state.Transcription)
	}
	if !store.savedWithoutCancel {
		t.Error("save inherited canceled context")
	}
	if !store.saveHasDeadline {
		t.Error("save did not use SAVE_TIMEOUT")
	}
	if result.Stage != domain.StageSummarizing {
		t.Errorf("next stage = %s, want summarizing", result.Stage)
	}
	if speech.calls != 1 || llm.Calls() != 0 {
		t.Errorf("external calls after boundary: speech=%d llm=%d", speech.calls, llm.Calls())
	}
}

type cancelingSpeech struct {
	cancel context.CancelFunc
	result ports.TextResult
	calls  int
}

func (s *cancelingSpeech) Transcribe(context.Context, string) (ports.TextResult, error) {
	s.calls++
	s.cancel()
	return s.result, nil
}

func TestPipelineSavesSummaryAtCancellationBoundary(t *testing.T) {
	store := &fakePipelineStore{state: domain.PipelineState{Transcription: &domain.Transcription{Text: "transcript"}}}
	ctx, cancel := context.WithCancel(context.Background())
	llm := &cancelingLLM{cancel: cancel, result: ports.TextResult{Text: "boundary summary"}}
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speechmock.New(), llm, time.Second, WithSaveTimeout(50*time.Millisecond))

	result := pipeline.Process(ctx, domain.ProcessingJob{ID: 31, Stage: domain.StageSummarizing})
	if store.state.Summary == nil || store.state.Summary.Text != "boundary summary" {
		t.Fatalf("boundary summary was not saved: %+v", store.state.Summary)
	}
	if !store.savedWithoutCancel || !store.saveHasDeadline {
		t.Errorf("summary save context: without cancel=%v has deadline=%v", store.savedWithoutCancel, store.saveHasDeadline)
	}
	if result.Status != domain.JobCompleted || llm.calls != 1 {
		t.Errorf("boundary summary result = %+v, LLM calls = %d", result, llm.calls)
	}
}

type cancelingLLM struct {
	cancel context.CancelFunc
	result ports.TextResult
	calls  int
}

func (c *cancelingLLM) Summarize(context.Context, string) (ports.TextResult, error) {
	c.calls++
	c.cancel()
	return c.result, nil
}

func (c *cancelingLLM) Answer(context.Context, string, string) (string, error) {
	c.calls++
	c.cancel()
	return c.result.Text, nil
}

func TestPipelineRetryBudgetExhaustion(t *testing.T) {
	tests := []struct {
		name                 string
		kind                 ports.ProviderErrorKind
		transientFailures    int
		providerWaitFailures int
		wantReasonCode       string
	}{
		{name: "transient", kind: ports.ProviderTransient, transientFailures: TransientRetryLimit - 1, wantReasonCode: "transient_retries_exhausted"},
		{name: "provider wait", kind: ports.ProviderUnavailable, providerWaitFailures: ProviderWaitRetryLimit - 1, wantReasonCode: "provider_retries_exhausted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
			speech := speechmock.New(speechmock.Scenario{Err: &ports.ProviderError{Kind: tt.kind, Err: errors.New("private response")}})
			pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Second)
			job := domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing, TransientFailures: tt.transientFailures, ProviderWaitFailures: tt.providerWaitFailures}
			result := pipeline.Process(context.Background(), job)
			if result.Status != domain.JobFailed || result.Stage != domain.StageFailed || result.NextAttemptAt != nil {
				t.Fatalf("exhausted result = %+v, want failed without next attempt", result)
			}
			if result.ReasonCode == nil || *result.ReasonCode != tt.wantReasonCode || result.Reason == nil || *result.Reason != "speech recognition failed" {
				t.Errorf("exhausted diagnostics = %+v, want safe %s", result, tt.wantReasonCode)
			}
		})
	}
}

func TestPipelineFailureClassSwitchRestartsBackoff(t *testing.T) {
	tests := []struct {
		name                 string
		kind                 ports.ProviderErrorKind
		transientFailures    int
		providerWaitFailures int
	}{
		{name: "provider wait after transient", kind: ports.ProviderUnavailable, transientFailures: 4, providerWaitFailures: 3},
		{name: "transient after provider wait", kind: ports.ProviderTransient, transientFailures: 3, providerWaitFailures: 19},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			retryer, err := NewRetryer(100*time.Millisecond, time.Second, 0, WithRetryRandom(func() float64 { return 1 }))
			if err != nil {
				t.Fatal(err)
			}
			store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
			speech := speechmock.New(speechmock.Scenario{Err: &ports.ProviderError{Kind: tt.kind}})
			pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Hour, WithRetryCalculator(retryer))
			pipeline.now = func() time.Time { return now }
			job := domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing, TransientFailures: tt.transientFailures, ProviderWaitFailures: tt.providerWaitFailures}
			result := pipeline.Process(context.Background(), job)
			if result.Status != domain.JobWaiting || result.NextAttemptAt == nil || result.NextAttemptAt.Sub(now) != 100*time.Millisecond {
				t.Errorf("switched failure result = %+v, want initial backoff", result)
			}
		})
	}
}
