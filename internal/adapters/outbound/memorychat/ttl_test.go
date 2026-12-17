package memorychat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestAckTerminalResults(t *testing.T) {
	for _, status := range []domain.ChatStatus{domain.ChatCompleted, domain.ChatFailed} {
		t.Run(string(status), func(t *testing.T) {
			store, request := terminalRequest(t, status)
			if err := store.Ack(context.Background(), 8, request.ID); !errors.Is(err, domain.ErrChatRequestNotFound) {
				t.Errorf("foreign Ack() error = %v", err)
			}
			if err := store.Ack(context.Background(), 7, request.ID); err != nil {
				t.Fatalf("Ack() error = %v", err)
			}
			if _, err := store.Get(context.Background(), 7, request.ID); !errors.Is(err, domain.ErrChatRequestNotFound) {
				t.Errorf("Get() after ack error = %v", err)
			}
			if err := store.Ack(context.Background(), 7, request.ID); !errors.Is(err, domain.ErrChatRequestNotFound) {
				t.Errorf("second Ack() error = %v", err)
			}
		})
	}
}

func TestAckBeforeResultIsRejected(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := New(WithClock(func() time.Time { return now }))
	request := testRequest("request-1", 7)
	_ = store.Create(context.Background(), request)
	for _, state := range []domain.ChatStatus{domain.ChatQueued, domain.ChatRunning, domain.ChatWaiting} {
		if state == domain.ChatRunning {
			_, _ = store.Claim(context.Background())
		}
		if state == domain.ChatWaiting {
			_ = store.Retry(context.Background(), request.ID, 0, 1, now.Add(time.Second), "unavailable")
		}
		if err := store.Ack(context.Background(), 7, request.ID); !errors.Is(err, domain.ErrChatResultNotReady) {
			t.Errorf("Ack() in %s error = %v", state, err)
		}
		if _, err := store.Get(context.Background(), 7, request.ID); err != nil {
			t.Errorf("early ack removed %s request: %v", state, err)
		}
	}
}

func TestResultReadTTLAndCleanup(t *testing.T) {
	if chat.ChatResultTTL != time.Minute {
		t.Fatalf("ChatResultTTL = %s, want one minute", chat.ChatResultTTL)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := New(WithClock(func() time.Time { return now }))
	request := testRequest("request-1", 7)
	_ = store.Create(context.Background(), request)
	_, _ = store.Claim(context.Background())
	_ = store.Complete(context.Background(), request.ID, "answer")

	for range 2 {
		got, err := store.Get(context.Background(), 7, request.ID)
		if err != nil || got.Answer != "answer" {
			t.Fatalf("repeated Get() = %+v, %v", got, err)
		}
		if got.ExpiresAt == nil || !got.ExpiresAt.Equal(now.Add(chat.ChatResultTTL)) {
			t.Errorf("ExpiresAt = %v", got.ExpiresAt)
		}
	}
	now = now.Add(chat.ChatResultTTL)
	if _, err := store.Get(context.Background(), 7, request.ID); !errors.Is(err, domain.ErrChatRequestNotFound) {
		t.Errorf("expired Get() error = %v", err)
	}
	if len(store.requests) != 0 {
		t.Errorf("expired request remains after read: %d records", len(store.requests))
	}

	completed := testRequest("completed", 7)
	_ = store.Create(context.Background(), completed)
	_, _ = store.Claim(context.Background())
	_ = store.Complete(context.Background(), completed.ID, "answer")
	failed := testRequest("failed", 7)
	_ = store.Create(context.Background(), failed)
	_, _ = store.Claim(context.Background())
	_ = store.Fail(context.Background(), failed.ID, "permanent", "question answering failed")
	active := testRequest("active", 7)
	_ = store.Create(context.Background(), active)
	now = now.Add(chat.ChatResultTTL)
	deleted, err := store.DeleteExpired(context.Background())
	if err != nil || deleted != 2 {
		t.Errorf("DeleteExpired() = %d, %v, want 2", deleted, err)
	}
	if len(store.requests) != 1 {
		t.Errorf("records after cleanup = %d, want only active request", len(store.requests))
	}
	if _, err := store.Get(context.Background(), 7, active.ID); err != nil {
		t.Errorf("active request was removed: %v", err)
	}
}

func TestAckPreventsRecordAccumulation(t *testing.T) {
	store := New()
	for i := range 20 {
		request := testRequest(domain.ChatRequestID(time.Unix(int64(i), 0).String()), 7)
		if err := store.Create(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		claimed, err := store.Claim(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Complete(context.Background(), claimed.ID, "answer"); err != nil {
			t.Fatal(err)
		}
		if err := store.Ack(context.Background(), 7, claimed.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.requests) != 0 {
		t.Errorf("records accumulated: %d", len(store.requests))
	}
}

func terminalRequest(t *testing.T, status domain.ChatStatus) (*Store, domain.ChatRequest) {
	t.Helper()
	store := New()
	request := testRequest(domain.ChatRequestID(status), 7)
	if err := store.Create(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	var err error
	if status == domain.ChatCompleted {
		err = store.Complete(context.Background(), request.ID, "answer")
	} else {
		err = store.Fail(context.Background(), request.ID, "permanent", "question answering failed")
	}
	if err != nil {
		t.Fatal(err)
	}
	return store, request
}
