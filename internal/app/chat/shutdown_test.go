package chat_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"go.uber.org/goleak"
)

func TestWorkerAndCleanupShutdown(t *testing.T) {
	defer goleak.VerifyNone(t)
	llm := &cancellationLLM{started: make(chan struct{}), canceled: make(chan struct{})}
	service, store := newWorkerService(t, llm, time.Hour)
	active := submitChat(t, service)
	ctx, cancel := context.WithCancel(context.Background())
	workersDone := make(chan struct{})
	go func() {
		defer close(workersDone)
		if err := service.RunWorkers(ctx, 1, time.Millisecond); err != nil {
			t.Errorf("RunWorkers() error = %v", err)
		}
	}()
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		if err := service.RunCleanup(ctx, time.Hour); err != nil {
			t.Errorf("RunCleanup() error = %v", err)
		}
	}()
	select {
	case <-llm.started:
	case <-time.After(time.Second):
		t.Fatal("LLM attempt did not start")
	}
	queued := submitChat(t, service)
	cancel()
	for _, done := range []<-chan struct{}{llm.canceled, workersDone, cleanupDone} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("chat goroutine did not stop after cancellation")
		}
	}
	activeResult, err := store.Get(context.Background(), 7, active.ID)
	if err != nil || activeResult.Status != domain.ChatRunning {
		t.Errorf("active request after shutdown = %+v, %v", activeResult, err)
	}
	if activeResult.Status == domain.ChatFailed {
		t.Error("shutdown marked active request failed")
	}
	queuedResult, err := store.Get(context.Background(), 7, queued.ID)
	if err != nil || queuedResult.Status != domain.ChatQueued {
		t.Errorf("new claim occurred during shutdown: %+v, %v", queuedResult, err)
	}
}

type cancellationLLM struct {
	started   chan struct{}
	canceled  chan struct{}
	startOnce sync.Once
	stopOnce  sync.Once
}

func (l *cancellationLLM) Answer(ctx context.Context, _, _ string) (string, error) {
	l.startOnce.Do(func() { close(l.started) })
	<-ctx.Done()
	l.stopOnce.Do(func() { close(l.canceled) })
	return "", ctx.Err()
}

func (l *cancellationLLM) Summarize(context.Context, string) (ports.TextResult, error) {
	return ports.TextResult{}, nil
}
