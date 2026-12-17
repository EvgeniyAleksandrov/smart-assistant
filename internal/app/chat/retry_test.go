package chat_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestRetryAfterReleasesWorkerAndRecovers(t *testing.T) {
	clock := &controlledClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	store := memorychat.New(memorychat.WithClock(clock.Now))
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
		chat.WithClock(clock.Now), chat.WithRetryer(retryer), chat.WithProviderGate("mock", gate))
	if err != nil {
		t.Fatal(err)
	}
	first := submitChat(t, service)
	second := submitChat(t, service)
	ctx, cancel := context.WithCancel(context.Background())
	done := runChatWorkers(t, ctx, cancel, service, 1)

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
	if delay := waiting.NextAttemptAt.Sub(clock.Now()); delay != 100*time.Millisecond {
		t.Errorf("retry delay = %s, want Retry-After lower bound 100ms", delay)
	}
	if gate.blockedUntil == nil || !gate.blockedUntil.Equal(*waiting.NextAttemptAt) {
		t.Errorf("provider blocked until %v, want %v", gate.blockedUntil, waiting.NextAttemptAt)
	}
	other := waitForChatStatus(t, store, otherID, domain.ChatCompleted)
	if other.Answer != "recovered" {
		t.Errorf("other request answer = %q", other.Answer)
	}
	if current, _ := store.Get(context.Background(), 7, waiting.ID); current.Status != domain.ChatWaiting {
		t.Errorf("waiting request was retried before nextAttemptAt: %+v", current)
	}

	clock.Advance(100 * time.Millisecond)
	recovered := waitForChatStatus(t, store, waiting.ID, domain.ChatCompleted)
	if recovered.Attempt != 2 || recovered.TransientFailures != 0 || recovered.ProviderWaitFailures != 0 {
		t.Errorf("recovered request = %+v", recovered)
	}
	cancel()
	<-done
}

func TestRetryBackoffGrowsWithoutAttemptLimit(t *testing.T) {
	clock := &controlledClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	store := memorychat.New(memorychat.WithClock(clock.Now))
	retryer, err := processing.NewRetryer(10*time.Millisecond, time.Second, 0, processing.WithRetryRandom(func() float64 { return 1 }))
	if err != nil {
		t.Fatal(err)
	}
	llm := llmmock.New(
		llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient}},
		llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient}},
		llmmock.Scenario{Result: ports.TextResult{Text: "third attempt"}},
	)
	service, err := chat.NewService(store, staticContextBuilder{}, llm, time.Second, chat.WithClock(clock.Now), chat.WithRetryer(retryer))
	if err != nil {
		t.Fatal(err)
	}
	request := submitChat(t, service)
	ctx, cancel := context.WithCancel(context.Background())
	done := runChatWorkers(t, ctx, cancel, service, 1)

	waitForChatFailures(t, store, request.ID, 1)
	first, _ := store.Get(context.Background(), 7, request.ID)
	if first.NextAttemptAt == nil || first.NextAttemptAt.Sub(clock.Now()) != 10*time.Millisecond {
		t.Errorf("first backoff = %v", first.NextAttemptAt)
	}
	clock.Advance(10 * time.Millisecond)
	waitForChatFailures(t, store, request.ID, 2)
	second, _ := store.Get(context.Background(), 7, request.ID)
	if second.NextAttemptAt == nil || second.NextAttemptAt.Sub(clock.Now()) != 20*time.Millisecond {
		t.Errorf("second backoff = %v, want 20ms", second.NextAttemptAt)
	}
	clock.Advance(20 * time.Millisecond)
	completed := waitForChatStatus(t, store, request.ID, domain.ChatCompleted)
	if completed.Answer != "third attempt" || completed.Attempt != 3 {
		t.Errorf("completed request = %+v", completed)
	}
	cancel()
	<-done
}

type controlledClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *controlledClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *controlledClock) Advance(delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(delay)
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
