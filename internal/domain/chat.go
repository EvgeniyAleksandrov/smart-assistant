package domain

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var (
	ErrChatRequestNotFound    = errors.New("chat request not found")
	ErrChatRequestUnavailable = errors.New("chat request is unavailable")
	ErrChatResultNotReady     = errors.New("chat result is not ready")
	ErrInvalidChatTransition  = errors.New("invalid chat request transition")
)

type ChatRequestID string

func NewChatRequestID() ChatRequestID {
	return ChatRequestID(uuid.NewString())
}

type ChatStatus string

const (
	ChatQueued    ChatStatus = "queued"
	ChatRunning   ChatStatus = "running"
	ChatWaiting   ChatStatus = "waiting"
	ChatCompleted ChatStatus = "completed"
	ChatFailed    ChatStatus = "failed"
)

var allowedChatStatusTransitions = map[ChatStatus]map[ChatStatus]bool{
	ChatQueued:  {ChatRunning: true},
	ChatRunning: {ChatWaiting: true, ChatCompleted: true, ChatFailed: true},
	ChatWaiting: {ChatRunning: true},
}

type ChatRequest struct {
	ID                   ChatRequestID
	OwnerID              int64
	MeetingID            int64
	Question             string
	Status               ChatStatus
	Answer               string
	ReasonCode           *string
	Reason               *string
	Attempt              int
	TransientFailures    int
	ProviderWaitFailures int
	NextAttemptAt        *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	ResultReadyAt        *time.Time
	ExpiresAt            *time.Time
}

func NewChatRequest(ownerID, meetingID int64, question string, now time.Time) ChatRequest {
	return ChatRequest{
		ID:        NewChatRequestID(),
		OwnerID:   ownerID,
		MeetingID: meetingID,
		Question:  question,
		Status:    ChatQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func (r *ChatRequest) Transition(status ChatStatus) error {
	if !allowedChatStatusTransitions[r.Status][status] {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidChatTransition, r.Status, status)
	}
	r.Status = status
	return nil
}

func (r ChatRequest) Terminal() bool {
	return r.Status == ChatCompleted || r.Status == ChatFailed
}
