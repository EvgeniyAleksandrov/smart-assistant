package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestChatRequestTransition(t *testing.T) {
	tests := []struct {
		name    string
		current ChatStatus
		next    ChatStatus
		wantErr bool
	}{
		{name: "claim queued", current: ChatQueued, next: ChatRunning},
		{name: "complete", current: ChatRunning, next: ChatCompleted},
		{name: "fail", current: ChatRunning, next: ChatFailed},
		{name: "retry", current: ChatRunning, next: ChatWaiting},
		{name: "claim waiting", current: ChatWaiting, next: ChatRunning},
		{name: "queue running", current: ChatRunning, next: ChatQueued, wantErr: true},
		{name: "complete queued", current: ChatQueued, next: ChatCompleted, wantErr: true},
		{name: "retry waiting", current: ChatWaiting, next: ChatWaiting, wantErr: true},
		{name: "restart completed", current: ChatCompleted, next: ChatRunning, wantErr: true},
		{name: "repeat completed", current: ChatCompleted, next: ChatCompleted, wantErr: true},
		{name: "fail completed", current: ChatCompleted, next: ChatFailed, wantErr: true},
		{name: "restart failed", current: ChatFailed, next: ChatRunning, wantErr: true},
		{name: "repeat failed", current: ChatFailed, next: ChatFailed, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := ChatRequest{Status: tt.current}
			err := request.Transition(tt.next)
			if tt.wantErr && !errors.Is(err, ErrInvalidChatTransition) {
				t.Fatalf("Transition() error = %v, want ErrInvalidChatTransition", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Transition() error = %v", err)
			}
			if !tt.wantErr && request.Status != tt.next {
				t.Errorf("status = %s, want %s", request.Status, tt.next)
			}
		})
	}
}

func TestNewChatRequest(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	request := NewChatRequest(7, 11, "question", now)
	if _, err := uuid.Parse(string(request.ID)); err != nil {
		t.Fatalf("ID is not UUID: %q", request.ID)
	}
	if request.Status != ChatQueued || request.OwnerID != 7 || request.MeetingID != 11 {
		t.Errorf("unexpected request: %+v", request)
	}
	if request.ID == NewChatRequest(7, 11, "question", now).ID {
		t.Error("request IDs are not unique")
	}
}
