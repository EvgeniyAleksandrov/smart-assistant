package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestWorkerTerminalResults(t *testing.T) {
	tests := []struct {
		name     string
		scenario llmmock.Scenario
		status   domain.ChatStatus
	}{
		{name: "completed", scenario: llmmock.Scenario{Result: ports.TextResult{Text: "safe answer"}}, status: domain.ChatCompleted},
		{name: "failed", scenario: llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderPermanent, Err: errors.New("provider secret")}}, status: domain.ChatFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llm := llmmock.New(tt.scenario)
			service, store := newWorkerService(t, llm, 100*time.Millisecond)
			request := submitChat(t, service)
			ctx, cancel := context.WithCancel(context.Background())
			done := runChatWorkers(t, ctx, cancel, service, 1)
			result := waitForChatStatus(t, store, request.ID, tt.status)
			cancel()
			<-done
			if tt.status == domain.ChatCompleted && result.Answer != "safe answer" {
				t.Errorf("answer = %q", result.Answer)
			}
			if tt.status == domain.ChatFailed {
				if result.ReasonCode == nil || *result.ReasonCode != string(ports.ProviderPermanent) {
					t.Errorf("reason code = %v", result.ReasonCode)
				}
				if result.Reason == nil || *result.Reason != "question answering failed" || strings.Contains(*result.Reason, "secret") {
					t.Errorf("unsafe failure reason = %v", result.Reason)
				}
			}
		})
	}
}

func TestWorkerAttemptTimeoutRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		llm := llmmock.New(
			llmmock.Scenario{Delay: 200 * time.Millisecond},
			llmmock.Scenario{Result: ports.TextResult{Text: "after timeout"}},
		)
		service, store := newWorkerService(t, llm, 20*time.Millisecond, chat.WithRetryer(delayRetryer(time.Millisecond)))
		request := submitChat(t, service)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := service.RunWorkers(ctx, 1, time.Millisecond); err != nil {
				t.Errorf("RunWorkers() error = %v", err)
			}
		}()
		result := waitForChatStatus(t, store, request.ID, domain.ChatCompleted)
		if result.Answer != "after timeout" || result.Attempt != 2 || llm.Calls() != 2 {
			t.Errorf("result = %+v, LLM calls = %d", result, llm.Calls())
		}
		if ctx.Err() != nil {
			t.Errorf("attempt timeout canceled worker context: %v", ctx.Err())
		}
		cancel()
		<-done
	})
}

func TestWorkerCountBoundsConcurrentAttempts(t *testing.T) {
	llm := &boundedLLM{started: make(chan struct{}, 4), release: make(chan struct{})}
	service, store := newWorkerService(t, llm, time.Second)
	requests := make([]domain.ChatRequest, 4)
	for i := range requests {
		requests[i] = submitChat(t, service)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := runChatWorkers(t, ctx, cancel, service, 2)
	for range 2 {
		select {
		case <-llm.started:
		case <-time.After(time.Second):
			t.Fatal("workers did not start attempts")
		}
	}
	select {
	case <-llm.started:
		t.Fatal("more than two attempts started")
	case <-time.After(20 * time.Millisecond):
	}
	close(llm.release)
	for _, request := range requests {
		waitForChatStatus(t, store, request.ID, domain.ChatCompleted)
	}
	cancel()
	<-done
	if llm.maximum.Load() != 2 {
		t.Errorf("maximum concurrent attempts = %d, want 2", llm.maximum.Load())
	}
}

type staticContextBuilder struct{}

func (staticContextBuilder) BuildContext(context.Context, int64, int64, string) (string, error) {
	return "limited context", nil
}

type delayRetryer time.Duration

func (d delayRetryer) Delay(_ int, retryAfter time.Duration) time.Duration {
	return max(time.Duration(d), retryAfter)
}

func newWorkerService(t *testing.T, llm ports.LLMClient, timeout time.Duration, options ...chat.Option) (*chat.Service, *memorychat.Store) {
	t.Helper()
	store := memorychat.New()
	service, err := chat.NewService(store, staticContextBuilder{}, llm, timeout, options...)
	if err != nil {
		t.Fatal(err)
	}
	return service, store
}

func submitChat(t *testing.T, service *chat.Service) domain.ChatRequest {
	t.Helper()
	request, err := service.Submit(context.Background(), 7, 11, "question")
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func runChatWorkers(t *testing.T, ctx context.Context, cancel context.CancelFunc, service *chat.Service, count int) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := service.RunWorkers(ctx, count, time.Millisecond); err != nil {
			t.Errorf("RunWorkers() error = %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("workers did not stop")
		}
	})
	return done
}

func waitForChatStatus(t *testing.T, store *memorychat.Store, id domain.ChatRequestID, status domain.ChatStatus) domain.ChatRequest {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		request, err := store.Get(context.Background(), 7, id)
		if err == nil && request.Status == status {
			return request
		}
		time.Sleep(time.Millisecond)
	}
	request, err := store.Get(context.Background(), 7, id)
	t.Fatalf("request did not reach %s: %+v, %v", status, request, err)
	return domain.ChatRequest{}
}

type boundedLLM struct {
	active  atomic.Int32
	maximum atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *boundedLLM) Answer(ctx context.Context, _, _ string) (string, error) {
	active := l.active.Add(1)
	defer l.active.Add(-1)
	for {
		maximum := l.maximum.Load()
		if active <= maximum || l.maximum.CompareAndSwap(maximum, active) {
			break
		}
	}
	l.started <- struct{}{}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-l.release:
		return "answer", nil
	}
}

func (l *boundedLLM) Summarize(context.Context, string) (ports.TextResult, error) {
	return ports.TextResult{}, nil
}
