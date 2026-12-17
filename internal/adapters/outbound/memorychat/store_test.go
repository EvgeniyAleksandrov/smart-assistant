package memorychat

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestStoreLifecycleAndAtomicClaim(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := New(WithClock(func() time.Time { return now }))
	request := testRequest("request-1", 7)
	if err := store.Create(context.Background(), request); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	got, err := store.Get(context.Background(), 7, request.ID)
	if err != nil || got.Question != request.Question {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
	foreign, foreignErr := store.Get(context.Background(), 8, request.ID)
	unknown, unknownErr := store.Get(context.Background(), 7, "unknown")
	if !errors.Is(foreignErr, domain.ErrChatRequestNotFound) || !errors.Is(unknownErr, domain.ErrChatRequestNotFound) || foreignErr.Error() != unknownErr.Error() {
		t.Errorf("resource hiding: foreign=%+v/%v unknown=%+v/%v", foreign, foreignErr, unknown, unknownErr)
	}

	const workers = 32
	var claimed atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			claim, err := store.Claim(context.Background())
			if err == nil {
				if claim.ID != request.ID || claim.Attempt != 1 {
					t.Errorf("Claim() = %+v", claim)
				}
				claimed.Add(1)
				return
			}
			if !errors.Is(err, domain.ErrChatRequestUnavailable) {
				t.Errorf("Claim() error = %v", err)
			}
		}()
	}
	wg.Wait()
	if claimed.Load() != 1 {
		t.Fatalf("successful claims = %d, want 1", claimed.Load())
	}

	next := now.Add(2 * time.Second)
	if err := store.Retry(context.Background(), request.ID, 0, 1, next, "unavailable"); err != nil {
		t.Fatalf("Retry() error = %v", err)
	}
	if _, err := store.Claim(context.Background()); !errors.Is(err, domain.ErrChatRequestUnavailable) {
		t.Fatalf("early Claim() error = %v", err)
	}
	now = next
	retry, err := store.Claim(context.Background())
	if err != nil || retry.Attempt != 2 || retry.ProviderWaitFailures != 1 {
		t.Fatalf("retry Claim() = %+v, %v", retry, err)
	}
	if err := store.Complete(context.Background(), request.ID, "safe answer"); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if err := store.Complete(context.Background(), request.ID, "again"); !errors.Is(err, domain.ErrInvalidChatTransition) {
		t.Errorf("second Complete() error = %v", err)
	}
	got, err = store.Get(context.Background(), 7, request.ID)
	if err != nil || got.Status != domain.ChatCompleted || got.Answer != "safe answer" {
		t.Errorf("completed Get() = %+v, %v", got, err)
	}

	failed := testRequest("request-2", 7)
	_ = store.Create(context.Background(), failed)
	_, _ = store.Claim(context.Background())
	if err := store.Fail(context.Background(), failed.ID, "permanent", "question answering failed"); err != nil {
		t.Fatalf("Fail() error = %v", err)
	}
	got, err = store.Get(context.Background(), 7, failed.ID)
	if err != nil || got.Status != domain.ChatFailed || got.ReasonCode == nil || *got.ReasonCode != "permanent" {
		t.Errorf("failed Get() = %+v, %v", got, err)
	}
}

func testRequest(id domain.ChatRequestID, ownerID int64) domain.ChatRequest {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return domain.ChatRequest{ID: id, OwnerID: ownerID, MeetingID: 11, Question: "question", Status: domain.ChatQueued, CreatedAt: now, UpdatedAt: now}
}
