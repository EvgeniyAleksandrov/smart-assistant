package processing

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestSummarizerAttemptTimeoutAndResume(t *testing.T) {
	store := &fakeSummaryStore{}
	llm := llmmock.New(
		llmmock.Scenario{Result: ports.TextResult{Text: "ready"}},
		llmmock.Scenario{Delay: time.Second},
		llmmock.Scenario{Result: ports.TextResult{Text: "recovered"}},
		llmmock.Scenario{Result: ports.TextResult{Text: "final"}},
	)
	summarizer, err := NewSummarizer(
		store,
		llm,
		2,
		100,
		WithSummarizerExternalTimeout(5*time.Millisecond),
		WithSummarizerSaveTimeout(50*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewSummarizer() error = %v", err)
	}
	if _, err := summarizer.Summarize(context.Background(), summaryJob(), "aaaa"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Summarize() error = %v, want DeadlineExceeded", err)
	}
	if llm.Calls() != 2 {
		t.Fatalf("LLM calls before resume = %d, want 2", llm.Calls())
	}
	parts, err := store.SummaryParts(context.Background(), 31, 0)
	if err != nil {
		t.Fatalf("SummaryParts() error = %v", err)
	}
	if len(parts) != 1 || parts[0].Text != "ready" {
		t.Fatalf("saved map parts = %+v, want only ready part", parts)
	}
	if store.saveInheritedCancel || store.saveMissingDeadline {
		t.Errorf("summary part save context: inherited cancel=%v missing deadline=%v", store.saveInheritedCancel, store.saveMissingDeadline)
	}

	summary, err := summarizer.Summarize(context.Background(), summaryJob(), "aaaa")
	if err != nil {
		t.Fatalf("resumed Summarize() error = %v", err)
	}
	if summary.Text != "final" || llm.Calls() != 4 {
		t.Errorf("resumed summary = %+v, LLM calls = %d, want final and 4", summary, llm.Calls())
	}
	parts, err = store.SummaryParts(context.Background(), 31, 0)
	if err != nil {
		t.Fatalf("SummaryParts() after resume error = %v", err)
	}
	if len(parts) != 2 || parts[0].Text != "ready" || parts[1].Text != "recovered" {
		t.Errorf("resumed map parts = %+v", parts)
	}
	if _, err := summarizer.Summarize(context.Background(), summaryJob(), "aaaa"); err != nil {
		t.Fatalf("repeated Summarize() error = %v", err)
	}
	if llm.Calls() != 4 {
		t.Errorf("completed summarization repeated LLM calls: %d", llm.Calls())
	}
	assertClaimIDs(t, store.savedClaims, "summary-claim")
}

func TestSummarizerSavesPartAndStopsAtCancellationBoundary(t *testing.T) {
	store := &fakeSummaryStore{}
	ctx, cancel := context.WithCancel(context.Background())
	llm := &cancelingLLM{cancel: cancel, result: ports.TextResult{Text: "boundary part"}}
	summarizer, err := NewSummarizer(store, llm, 1, 100, WithSummarizerSaveTimeout(50*time.Millisecond))
	if err != nil {
		t.Fatalf("NewSummarizer() error = %v", err)
	}
	if _, err := summarizer.Summarize(ctx, summaryJob(), "aa"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Summarize() error = %v, want Canceled", err)
	}
	if llm.calls != 1 {
		t.Errorf("LLM calls after cancellation = %d, want 1", llm.calls)
	}
	parts, err := store.SummaryParts(context.Background(), 31, 0)
	if err != nil {
		t.Fatalf("SummaryParts() error = %v", err)
	}
	if len(parts) != 1 || parts[0].Text != "boundary part" {
		t.Fatalf("boundary part was not saved: %+v", parts)
	}
	if store.saveInheritedCancel || store.saveMissingDeadline {
		t.Errorf("boundary save context: inherited cancel=%v missing deadline=%v", store.saveInheritedCancel, store.saveMissingDeadline)
	}

	recoveryLLM := llmmock.New(
		llmmock.Scenario{Result: ports.TextResult{Text: "second part"}},
		llmmock.Scenario{Result: ports.TextResult{Text: "final"}},
	)
	recovery, err := NewSummarizer(store, recoveryLLM, 1, 100)
	if err != nil {
		t.Fatalf("NewSummarizer() error = %v", err)
	}
	summary, err := recovery.Summarize(context.Background(), summaryJob(), "aa")
	if err != nil {
		t.Fatalf("resumed Summarize() error = %v", err)
	}
	if summary.Text != "final" || recoveryLLM.Calls() != 2 {
		t.Errorf("resumed summary = %+v, recovery calls = %d, want final and 2", summary, recoveryLLM.Calls())
	}
}

func summaryJob() domain.ProcessingJob {
	claimID := "summary-claim"
	return domain.ProcessingJob{ID: 31, ClaimID: &claimID}
}

type summaryPartKey struct {
	round int
	part  int
}

type fakeSummaryStore struct {
	parts               map[summaryPartKey]domain.SummaryPart
	savedClaims         []domain.ProcessingJob
	saveInheritedCancel bool
	saveMissingDeadline bool
	onSave              func()
}

func (s *fakeSummaryStore) SummaryParts(_ context.Context, _ int64, round int) ([]domain.SummaryPart, error) {
	parts := make([]domain.SummaryPart, 0)
	for key, part := range s.parts {
		if key.round == round {
			parts = append(parts, part)
		}
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	return parts, nil
}

func (s *fakeSummaryStore) SaveSummaryPart(ctx context.Context, job domain.ProcessingJob, part domain.SummaryPart) error {
	s.savedClaims = append(s.savedClaims, job)
	if s.onSave != nil {
		s.onSave()
	}
	if ctx.Err() != nil {
		s.saveInheritedCancel = true
	}
	if _, ok := ctx.Deadline(); !ok {
		s.saveMissingDeadline = true
	}
	if s.parts == nil {
		s.parts = make(map[summaryPartKey]domain.SummaryPart)
	}
	s.parts[summaryPartKey{round: part.Round, part: part.PartNumber}] = part
	return nil
}

func TestSummarizerReleasesProviderSlotBeforeSaving(t *testing.T) {
	providerStore := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
	gate := NewProviderGate(providerStore, time.Now, WithProviderLimit(ports.ProviderKimiCode, 1))
	store := &fakeSummaryStore{}
	acquires := 0
	store.onSave = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		release, err := gate.Acquire(ctx, ports.ProviderKimiCode)
		if err != nil {
			t.Errorf("acquire provider during save: %v", err)
			return
		}
		acquires++
		release()
	}
	llm := llmmock.New(llmmock.Scenario{Result: ports.TextResult{Text: "note"}})
	summarizer, err := NewSummarizer(store, llm, 1, 100, WithSummarizerProviderGate(ports.ProviderKimiCode, gate))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := summarizer.Summarize(context.Background(), summaryJob(), "aa"); err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if llm.Calls() != 3 || acquires != 3 {
		t.Errorf("LLM calls/save acquires = %d/%d, want 3/3", llm.Calls(), acquires)
	}
}
