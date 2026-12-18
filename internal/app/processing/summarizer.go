package processing

import (
	"context"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type SummaryStore interface {
	SummaryParts(context.Context, int64, int) ([]domain.SummaryPart, error)
	SaveSummaryPart(context.Context, domain.ProcessingJob, domain.SummaryPart) error
}

type Summarizer struct {
	store           SummaryStore
	llm             ports.LLMClient
	chunkBytes      int
	reduceBytes     int
	externalTimeout time.Duration
	saveTimeout     time.Duration
	now             func() time.Time
	gate            *ProviderGate
	provider        string
}

type SummarizerOption func(*Summarizer)

func WithSummarizerExternalTimeout(timeout time.Duration) SummarizerOption {
	return func(summarizer *Summarizer) {
		summarizer.externalTimeout = timeout
	}
}

func WithSummarizerSaveTimeout(timeout time.Duration) SummarizerOption {
	return func(summarizer *Summarizer) {
		summarizer.saveTimeout = timeout
	}
}

func WithSummarizerProviderGate(provider string, gate *ProviderGate) SummarizerOption {
	return func(summarizer *Summarizer) {
		summarizer.provider = provider
		summarizer.gate = gate
	}
}

func NewSummarizer(store SummaryStore, llm ports.LLMClient, chunkBytes, reduceBytes int, options ...SummarizerOption) (*Summarizer, error) {
	if chunkBytes <= 0 || reduceBytes <= 0 {
		return nil, fmt.Errorf("summary chunk sizes must be positive")
	}
	summarizer := &Summarizer{store: store, llm: llm, chunkBytes: chunkBytes, reduceBytes: reduceBytes, now: time.Now}
	for _, option := range options {
		option(summarizer)
	}
	return summarizer, nil
}

func (s *Summarizer) Summarize(ctx context.Context, job domain.ProcessingJob, text string) (domain.Summary, error) {
	chunks := ChunkText(text, s.chunkBytes)
	if len(chunks) == 0 {
		chunks = []TextChunk{{Text: "", Start: 0, End: 0}}
	}
	notes, provider, model, err := s.processRound(ctx, job, 0, chunks)
	if err != nil {
		return domain.Summary{}, err
	}
	for round := 1; len(notes) > 1; round++ {
		chunks = ChunkText(joinNotes(notes), s.reduceBytes)
		notes, provider, model, err = s.processRound(ctx, job, round, chunks)
		if err != nil {
			return domain.Summary{}, err
		}
	}
	return domain.Summary{Text: notes[0], Provider: provider, Model: model, CreatedAt: s.now()}, nil
}

func (s *Summarizer) processRound(ctx context.Context, job domain.ProcessingJob, round int, chunks []TextChunk) ([]string, string, string, error) {
	existing, err := s.store.SummaryParts(ctx, job.ID, round)
	if err != nil {
		return nil, "", "", err
	}
	logging.FromContext(ctx).Debug("summary parts loaded",
		zap.String("component", "summarizer"),
		zap.Int64("job_id", job.ID),
		zap.Int("round", round),
		zap.Int("part_count", len(existing)),
	)
	parts := make(map[int]domain.SummaryPart, len(existing))
	for _, part := range existing {
		parts[part.PartNumber] = part
	}
	notes := make([]string, 0, len(chunks))
	provider := ""
	model := ""
	for index, chunk := range chunks {
		partNumber := index + 1
		part, ok := parts[partNumber]
		if !ok {
			if err := ctx.Err(); err != nil {
				return nil, "", "", err
			}
			result, err := func() (ports.TextResult, error) {
				if s.gate != nil {
					release, err := s.gate.Acquire(ctx, s.provider)
					if err != nil {
						return ports.TextResult{}, err
					}
					defer release()
				}
				callCtx, cancel := optionalTimeout(ctx, s.externalTimeout)
				defer cancel()
				return s.llm.Summarize(callCtx, chunk.Text)
			}()
			if err != nil {
				return nil, "", "", err
			}
			part = domain.SummaryPart{
				JobID:       job.ID,
				Round:       round,
				PartNumber:  partNumber,
				SourceStart: chunk.Start,
				SourceEnd:   chunk.End,
				Text:        result.Text,
				Provider:    result.Provider,
				Model:       result.Model,
				CreatedAt:   s.now(),
			}
			saveCtx, saveCancel := optionalTimeout(context.WithoutCancel(ctx), s.saveTimeout)
			err = s.store.SaveSummaryPart(saveCtx, job, part)
			saveCancel()
			if err != nil {
				return nil, "", "", err
			}
			logging.FromContext(ctx).Debug("summary part saved",
				zap.String("component", "summarizer"),
				zap.Int64("job_id", job.ID),
				zap.Int("round", round),
				zap.Int("part_number", partNumber),
			)
			if err := ctx.Err(); err != nil {
				return nil, "", "", err
			}
		}
		notes = append(notes, part.Text)
		provider = part.Provider
		model = part.Model
	}
	return notes, provider, model, nil
}

func joinNotes(notes []string) string {
	joined := ""
	for index, note := range notes {
		if index > 0 {
			joined += "\n\n"
		}
		joined += note
	}
	return joined
}
