package chat_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestRetryAfterReleasesWorkerAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := memorychat.New()
		gate := &recordingProviderGate{}
		retryer, err := processing.NewRetryer(10*time.Millisecond, time.Second, 0, processing.WithRetryRandom(func() float64 { return 1 }))
		if err != nil {
			t.Fatal(err)
		}
		llm := llmmock.New(
			llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: 100 * time.Millisecond}},
			llmmock.Scenario{Result: ports.TextResult{Text: "recovered"}},
		)
		service, err := chat.NewService(store, staticContextBuilder{}, llm, time.Second,
			chat.WithClock(time.Now), chat.WithRetryer(retryer), chat.WithProviderGate("mock", gate))
		if err != nil {
			t.Fatal(err)
		}
		first := submitChat(t, service)
		second := submitChat(t, service)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := service.RunWorkers(ctx, 1, time.Millisecond); err != nil {
				t.Errorf("RunWorkers() error = %v", err)
			}
		}()

		waiting := waitForEitherChatStatus(t, store, first.ID, second.ID, domain.ChatWaiting)
		otherID := first.ID
		if waiting.ID == first.ID {
			otherID = second.ID
		}
		if waiting.ProviderWaitFailures != 1 || waiting.NextAttemptAt == nil {
			t.Fatalf("waiting request = %+v", waiting)
		}
		if waiting.Reason != nil {
			t.Errorf("waiting reason = %q, want empty", *waiting.Reason)
		}
		if delay := waiting.NextAttemptAt.Sub(waiting.UpdatedAt); delay != 100*time.Millisecond {
			t.Errorf("retry delay = %s, want Retry-After lower bound 100ms", delay)
		}
		if gate.blockedUntil == nil || !gate.blockedUntil.Equal(*waiting.NextAttemptAt) {
			t.Errorf("provider blocked until %v, want %v", gate.blockedUntil, waiting.NextAttemptAt)
		}
		other := waitForChatStatus(t, store, otherID, domain.ChatCompleted)
		if other.Answer != "recovered" {
			t.Errorf("other request answer = %q", other.Answer)
		}
		remaining := time.Until(*waiting.NextAttemptAt)
		synctest.Sleep(remaining - time.Nanosecond)
		synctest.Wait()
		if current, _ := store.Get(context.Background(), 7, waiting.ID); current.Status != domain.ChatWaiting {
			t.Errorf("waiting request was retried before nextAttemptAt: %+v", current)
		}
		synctest.Sleep(time.Nanosecond)
		recovered := waitForChatStatus(t, store, waiting.ID, domain.ChatCompleted)
		if recovered.Attempt != 2 || recovered.TransientFailures != 0 || recovered.ProviderWaitFailures != 0 {
			t.Errorf("recovered request = %+v", recovered)
		}
		cancel()
		<-done
	})
}

func TestRetryBackoffGrowsWithoutAttemptLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := memorychat.New()
		retryer, err := processing.NewRetryer(10*time.Millisecond, time.Second, 0, processing.WithRetryRandom(func() float64 { return 1 }))
		if err != nil {
			t.Fatal(err)
		}
		llm := llmmock.New(
			llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient}},
			llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient}},
			llmmock.Scenario{Result: ports.TextResult{Text: "third attempt"}},
		)
		service, err := chat.NewService(store, staticContextBuilder{}, llm, time.Second, chat.WithClock(time.Now), chat.WithRetryer(retryer))
		if err != nil {
			t.Fatal(err)
		}
		request := submitChat(t, service)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := service.RunWorkers(ctx, 1, time.Millisecond); err != nil {
				t.Errorf("RunWorkers() error = %v", err)
			}
		}()

		waitForChatFailures(t, store, request.ID, 1)
		first, _ := store.Get(context.Background(), 7, request.ID)
		if first.NextAttemptAt == nil || first.NextAttemptAt.Sub(first.UpdatedAt) != 10*time.Millisecond {
			t.Errorf("first backoff = %v, want 10ms", first.NextAttemptAt)
		}
		synctest.Sleep(time.Until(*first.NextAttemptAt))
		waitForChatFailures(t, store, request.ID, 2)
		second, _ := store.Get(context.Background(), 7, request.ID)
		if second.NextAttemptAt == nil || second.NextAttemptAt.Sub(second.UpdatedAt) != 20*time.Millisecond {
			t.Errorf("second backoff = %v, want 20ms", second.NextAttemptAt)
		}
		synctest.Sleep(time.Until(*second.NextAttemptAt))
		completed := waitForChatStatus(t, store, request.ID, domain.ChatCompleted)
		if completed.Answer != "third attempt" || completed.Attempt != 3 {
			t.Errorf("completed request = %+v", completed)
		}
		cancel()
		<-done
	})
}

type recordingProviderGate struct {
	mu           sync.Mutex
	blockedUntil *time.Time
}

func (g *recordingProviderGate) Acquire(context.Context, string) (func(), error) {
	return func() {}, nil
}

func (g *recordingProviderGate) Block(_ context.Context, _ string, until time.Time, _ string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blockedUntil = &until
	return nil
}

func (g *recordingProviderGate) Clear(context.Context, string) error {
	return nil
}

func waitForEitherChatStatus(t *testing.T, store *memorychat.Store, first, second domain.ChatRequestID, status domain.ChatStatus) domain.ChatRequest {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, id := range []domain.ChatRequestID{first, second} {
			request, err := store.Get(context.Background(), 7, id)
			if err == nil && request.Status == status {
				return request
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("neither request reached %s", status)
	return domain.ChatRequest{}
}

func waitForChatFailures(t *testing.T, store *memorychat.Store, id domain.ChatRequestID, failures int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		request, err := store.Get(context.Background(), 7, id)
		if err == nil && request.Status == domain.ChatWaiting && request.TransientFailures == failures {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("request did not reach failure count %d", failures)
}
