package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestChatLifecycleLoggingRedactsContentAndProviderErrors(t *testing.T) {
	tests := []struct {
		name        string
		scenario    llmmock.Scenario
		wantMessage string
		wantLevel   zapcore.Level
	}{
		{name: "completed", scenario: llmmock.Scenario{Result: ports.TextResult{Text: "private answer"}}, wantMessage: "chat request completed", wantLevel: zapcore.InfoLevel},
		{name: "waiting", scenario: llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient, Err: errors.New("raw provider response")}}, wantMessage: "chat request waiting", wantLevel: zapcore.WarnLevel},
		{name: "failed", scenario: llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderPermanent, Err: errors.New("token=secret raw provider response")}}, wantMessage: "chat request failed", wantLevel: zapcore.ErrorLevel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, entries := observer.New(zap.DebugLevel)
			ctx := logging.WithLogger(context.Background(), zap.New(core))
			store := &loggingStore{}
			llm := llmmock.New(tt.scenario)
			service, err := NewService(store, loggingContextBuilder{}, llm, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			request, err := service.Submit(ctx, 7, 11, "private question")
			if err != nil {
				t.Fatalf("Submit() error = %v", err)
			}
			claimed, err := store.Claim(ctx)
			if err != nil {
				t.Fatalf("Claim() error = %v", err)
			}
			service.process(ctx, claimed)
			logs := entries.All()
			if len(logs) != 3 {
				t.Fatalf("log entries = %d, want 3: %+v", len(logs), logs)
			}
			if logs[0].Message != "chat request queued" || logs[1].Message != "chat request started" || logs[2].Message != tt.wantMessage {
				t.Errorf("messages = %q, %q, %q", logs[0].Message, logs[1].Message, logs[2].Message)
			}
			if logs[2].Level != tt.wantLevel {
				t.Errorf("result level = %s, want %s", logs[2].Level, tt.wantLevel)
			}
			for _, log := range logs {
				serialized := fmt.Sprint(log.ContextMap())
				for _, sensitive := range []string{"private question", "private answer", "private meeting context", "raw provider response", "token=secret"} {
					if strings.Contains(serialized, sensitive) {
						t.Errorf("%q log contains %q: %#v", log.Message, sensitive, log.ContextMap())
					}
				}
			}
			fields := logs[2].ContextMap()
			if fields["request_id"] != string(request.ID) || fields["meeting_id"] != int64(11) || fields["provider"] != "llm" {
				t.Errorf("result fields = %#v", fields)
			}
		})
	}
}

type loggingContextBuilder struct{}

func (loggingContextBuilder) BuildContext(context.Context, int64, int64, string) (string, error) {
	return "private meeting context", nil
}

type loggingStore struct {
	request domain.ChatRequest
}

func (s *loggingStore) Create(_ context.Context, request domain.ChatRequest) error {
	s.request = request
	return nil
}

func (s *loggingStore) Get(context.Context, int64, domain.ChatRequestID) (domain.ChatRequest, error) {
	return s.request, nil
}

func (s *loggingStore) Claim(context.Context) (domain.ChatRequest, error) {
	if err := s.request.Transition(domain.ChatRunning); err != nil {
		return domain.ChatRequest{}, err
	}
	s.request.Attempt++
	return s.request, nil
}

func (s *loggingStore) Retry(_ context.Context, _ domain.ChatRequestID, transientFailures, providerWaitFailures int, nextAttemptAt time.Time, reasonCode string) error {
	if err := s.request.Transition(domain.ChatWaiting); err != nil {
		return err
	}
	s.request.TransientFailures = transientFailures
	s.request.ProviderWaitFailures = providerWaitFailures
	s.request.NextAttemptAt = &nextAttemptAt
	s.request.ReasonCode = &reasonCode
	s.request.Reason = nil
	return nil
}

func (s *loggingStore) Complete(_ context.Context, _ domain.ChatRequestID, answer string) error {
	if err := s.request.Transition(domain.ChatCompleted); err != nil {
		return err
	}
	s.request.Answer = answer
	s.request.ReasonCode = nil
	s.request.Reason = nil
	return nil
}

func (s *loggingStore) Fail(_ context.Context, _ domain.ChatRequestID, reasonCode, reason string) error {
	if err := s.request.Transition(domain.ChatFailed); err != nil {
		return err
	}
	s.request.ReasonCode = &reasonCode
	s.request.Reason = &reason
	return nil
}

func (s *loggingStore) Ack(context.Context, int64, domain.ChatRequestID) error {
	return nil
}

func (s *loggingStore) DeleteExpired(context.Context) (int, error) {
	return 0, nil
}

var _ ChatRequestStore = (*loggingStore)(nil)
