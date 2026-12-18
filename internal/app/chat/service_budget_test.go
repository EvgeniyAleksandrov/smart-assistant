package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestProcessFailureBudgets(t *testing.T) {
	tests := []struct {
		name                 string
		kind                 ports.ProviderErrorKind
		transientFailures    int
		providerWaitFailures int
		wantReasonCode       string
	}{
		{name: "transient exhausted", kind: ports.ProviderTransient, transientFailures: processing.TransientRetryLimit - 1, wantReasonCode: "transient_retries_exhausted"},
		{name: "provider wait exhausted", kind: ports.ProviderUnavailable, providerWaitFailures: processing.ProviderWaitRetryLimit - 1, wantReasonCode: "provider_retries_exhausted"},
		{name: "misconfigured", kind: ports.ProviderMisconfigured, wantReasonCode: "misconfigured"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := domain.NewChatRequest(7, 11, "question", time.Now())
			if err := request.Transition(domain.ChatRunning); err != nil {
				t.Fatal(err)
			}
			request.TransientFailures = tt.transientFailures
			request.ProviderWaitFailures = tt.providerWaitFailures
			store := &budgetStore{request: request}
			llm := llmmock.New(llmmock.Scenario{Err: &ports.ProviderError{Kind: tt.kind, Err: errors.New("private response")}})
			service, err := NewService(store, budgetContextBuilder{}, llm, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			service.process(context.Background(), request)
			got := store.request
			if got.Status != domain.ChatFailed || got.NextAttemptAt != nil || got.ResultReadyAt == nil {
				t.Fatalf("failed request = %+v", got)
			}
			if got.ReasonCode == nil || *got.ReasonCode != tt.wantReasonCode || got.Reason == nil || *got.Reason != "question answering failed" {
				t.Errorf("failure diagnostics = %+v, want safe %s", got, tt.wantReasonCode)
			}
			if llm.Calls() != 1 {
				t.Errorf("LLM calls = %d, want 1", llm.Calls())
			}
		})
	}
}

type budgetContextBuilder struct{}

func (budgetContextBuilder) BuildContext(context.Context, int64, int64, string) (string, error) {
	return "context", nil
}

type budgetStore struct {
	request domain.ChatRequest
}

func (s *budgetStore) Create(_ context.Context, request domain.ChatRequest) error {
	s.request = request
	return nil
}

func (s *budgetStore) Get(context.Context, int64, domain.ChatRequestID) (domain.ChatRequest, error) {
	return s.request, nil
}

func (s *budgetStore) Claim(context.Context) (domain.ChatRequest, error) {
	return s.request, nil
}

func (s *budgetStore) Retry(_ context.Context, _ domain.ChatRequestID, transientFailures, providerWaitFailures int, nextAttemptAt time.Time, reasonCode string) error {
	s.request.Status = domain.ChatWaiting
	s.request.TransientFailures = transientFailures
	s.request.ProviderWaitFailures = providerWaitFailures
	s.request.NextAttemptAt = &nextAttemptAt
	s.request.ReasonCode = &reasonCode
	return nil
}

func (s *budgetStore) Complete(_ context.Context, _ domain.ChatRequestID, answer string) error {
	s.request.Status = domain.ChatCompleted
	s.request.Answer = answer
	return nil
}

func (s *budgetStore) Fail(_ context.Context, _ domain.ChatRequestID, reasonCode, reason string) error {
	now := time.Now()
	s.request.Status = domain.ChatFailed
	s.request.ReasonCode = &reasonCode
	s.request.Reason = &reason
	s.request.NextAttemptAt = nil
	s.request.ResultReadyAt = &now
	return nil
}

func (s *budgetStore) Ack(context.Context, int64, domain.ChatRequestID) error {
	return nil
}

func (s *budgetStore) DeleteExpired(context.Context) (int, error) {
	return 0, nil
}
