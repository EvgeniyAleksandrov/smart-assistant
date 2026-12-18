package processing

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestPipelineTranscriptionPartsResumeAndCleanup(t *testing.T) {
	first := "first"
	store := &chunkStore{fakePipelineStore: &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}}
	store.parts = []domain.TranscriptionPart{
		{JobID: 31, PartNumber: 1, StartSeconds: 0, EndSeconds: 60, Path: "/audio/part-1.wav", Text: &first, Language: "ru", Provider: "mock", Model: "mock"},
		{JobID: 31, PartNumber: 2, StartSeconds: 60, EndSeconds: 120, Path: "/audio/part-2.wav"},
		{JobID: 31, PartNumber: 3, StartSeconds: 120, EndSeconds: 180, Path: "/audio/part-3.wav"},
	}
	splitter := &fakeTranscriptionSplitter{}
	speech := speechmock.New(
		speechmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient}},
		speechmock.Scenario{Result: ports.TextResult{Text: "second", Language: "ru"}},
		speechmock.Scenario{Result: ports.TextResult{Text: "third", Language: "ru"}},
	)
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Millisecond,
		WithTranscriptionSplitter(splitter), WithSaveTimeout(time.Second))
	claimID := "transcription-claim"
	job := domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing, ClaimID: &claimID}
	result := pipeline.Process(context.Background(), job)
	if result.Status != domain.JobWaiting || speech.Calls() != 1 || store.parts[1].Text != nil {
		t.Fatalf("mid-part failure = %+v, calls=%d, parts=%+v", result, speech.Calls(), store.parts)
	}
	result = pipeline.Process(context.Background(), job)
	if result.Stage != domain.StageSummarizing || speech.Calls() != 3 {
		t.Fatalf("resume result = %+v, calls=%d", result, speech.Calls())
	}
	if store.state.Transcription == nil || store.state.Transcription.Text != "first\n\nsecond\n\nthird" || splitter.deleted != 1 {
		t.Errorf("completed state = %+v, deleted=%d", store.state.Transcription, splitter.deleted)
	}
	if !store.savedWithoutCancel || !store.saveHasDeadline {
		t.Error("part save did not use SAVE_TIMEOUT without external cancellation")
	}
	result = pipeline.Process(context.Background(), job)
	if result.Stage != domain.StageSummarizing || speech.Calls() != 3 || splitter.deleted != 2 {
		t.Errorf("idempotent cleanup = %+v, calls=%d, deleted=%d", result, speech.Calls(), splitter.deleted)
	}
	assertClaimIDs(t, store.savedClaims, claimID)
}

func TestPipelineReleasesSpeechSlotBeforePartSave(t *testing.T) {
	providerStore := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
	gate := NewProviderGate(providerStore, time.Now, WithProviderLimit(ports.ProviderWhisperCPP, 1))
	store := &chunkStore{fakePipelineStore: &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}}
	acquires := 0
	store.onSave = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		release, err := gate.Acquire(ctx, ports.ProviderWhisperCPP)
		if err != nil {
			t.Errorf("acquire during part save: %v", err)
			return
		}
		acquires++
		release()
	}
	splitter := &fakeTranscriptionSplitter{parts: []domain.TranscriptionPart{
		{PartNumber: 1, StartSeconds: 0, EndSeconds: 60, Path: "/audio/part-1.wav"},
		{PartNumber: 2, StartSeconds: 60, EndSeconds: 120, Path: "/audio/part-2.wav"},
	}}
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speechmock.New(), llmmock.New(), time.Millisecond,
		WithProviderGate(gate), WithProviderNames(ports.ProviderWhisperCPP, "mock"), WithTranscriptionSplitter(splitter))
	result := pipeline.Process(context.Background(), domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if result.Stage != domain.StageSummarizing || acquires != 2 || splitter.splitCalls != 1 {
		t.Errorf("part pipeline = %+v, save acquires=%d, splits=%d", result, acquires, splitter.splitCalls)
	}
}

func TestPipelineStopsAfterCancellationBoundaryBetweenParts(t *testing.T) {
	store := &chunkStore{fakePipelineStore: &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}}
	store.parts = []domain.TranscriptionPart{
		{JobID: 31, PartNumber: 1, StartSeconds: 0, EndSeconds: 60, Path: "/audio/part-1.wav"},
		{JobID: 31, PartNumber: 2, StartSeconds: 60, EndSeconds: 120, Path: "/audio/part-2.wav"},
	}
	ctx, cancel := context.WithCancel(context.Background())
	speech := &cancelingSpeech{cancel: cancel, result: ports.TextResult{Text: "boundary", Language: "ru"}}
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Millisecond,
		WithTranscriptionSplitter(&fakeTranscriptionSplitter{}), WithSaveTimeout(time.Second))
	result := pipeline.Process(ctx, domain.ProcessingJob{ID: 31, Stage: domain.StageTranscribing})
	if result.Status != domain.JobQueued || speech.calls != 1 || store.state.Transcription != nil {
		t.Errorf("cancellation result = %+v, calls=%d, transcription=%+v", result, speech.calls, store.state.Transcription)
	}
	if store.parts[0].Text == nil || *store.parts[0].Text != "boundary" || store.parts[1].Text != nil || !store.savedWithoutCancel {
		t.Errorf("boundary parts = %+v", store.parts)
	}
}

type chunkStore struct {
	*fakePipelineStore
	parts   []domain.TranscriptionPart
	onSave  func()
	created bool
}

func (s *chunkStore) TranscriptionParts(context.Context, int64) ([]domain.TranscriptionPart, error) {
	return s.parts, nil
}

func (s *chunkStore) RegisterTranscriptionParts(_ context.Context, job domain.ProcessingJob, parts []domain.TranscriptionPart) error {
	s.savedClaims = append(s.savedClaims, job)
	s.parts = parts
	return nil
}

func (s *chunkStore) SaveTranscriptionPart(ctx context.Context, job domain.ProcessingJob, part domain.TranscriptionPart) error {
	s.savedClaims = append(s.savedClaims, job)
	s.savedWithoutCancel = ctx.Err() == nil
	s.saveDeadline, s.saveHasDeadline = ctx.Deadline()
	if s.onSave != nil {
		s.onSave()
	}
	for index := range s.parts {
		if s.parts[index].PartNumber == part.PartNumber {
			s.parts[index] = part
			return nil
		}
	}
	s.parts = append(s.parts, part)
	return nil
}

func (s *chunkStore) CompleteTranscription(_ context.Context, job domain.ProcessingJob) error {
	s.savedClaims = append(s.savedClaims, job)
	texts := make([]string, 0, len(s.parts))
	for _, part := range s.parts {
		if part.Text == nil {
			return domain.ErrMaterialNotReady
		}
		if *part.Text != "" {
			texts = append(texts, *part.Text)
		}
	}
	first := s.parts[0]
	s.state.Transcription = &domain.Transcription{Text: strings.Join(texts, "\n\n"), Language: first.Language, Provider: first.Provider, Model: first.Model}
	return nil
}

type fakeTranscriptionSplitter struct {
	parts      []domain.TranscriptionPart
	splitCalls int
	deleted    int
}

func (s *fakeTranscriptionSplitter) SplitTranscription(_ context.Context, jobID int64, _ string) ([]domain.TranscriptionPart, error) {
	s.splitCalls++
	parts := make([]domain.TranscriptionPart, len(s.parts))
	copy(parts, s.parts)
	for index := range parts {
		parts[index].JobID = jobID
	}
	return parts, nil
}

func (s *fakeTranscriptionSplitter) DeleteTranscriptionParts(context.Context, []domain.TranscriptionPart) error {
	s.deleted++
	return nil
}
