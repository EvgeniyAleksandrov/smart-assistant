package memorychat

import (
	"context"
	"sync"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type Option func(*Store)

func WithClock(now func() time.Time) Option {
	return func(s *Store) {
		s.now = now
	}
}

type Store struct {
	mu       sync.Mutex
	requests map[domain.ChatRequestID]*domain.ChatRequest
	now      func() time.Time
}

func New(options ...Option) *Store {
	s := &Store{requests: make(map[domain.ChatRequestID]*domain.ChatRequest), now: time.Now}
	for _, option := range options {
		option(s)
	}
	return s
}

func (s *Store) Create(ctx context.Context, request domain.ChatRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.requests[request.ID]; exists {
		return domain.ErrInvalidChatTransition
	}
	copy := cloneRequest(request)
	s.requests[request.ID] = &copy
	return nil
}

func (s *Store) Get(ctx context.Context, ownerID int64, id domain.ChatRequestID) (domain.ChatRequest, error) {
	if err := ctx.Err(); err != nil {
		return domain.ChatRequest{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request, err := s.ownedRequestLocked(ownerID, id)
	if err != nil {
		return domain.ChatRequest{}, err
	}
	return cloneRequest(*request), nil
}

func (s *Store) Claim(ctx context.Context) (domain.ChatRequest, error) {
	if err := ctx.Err(); err != nil {
		return domain.ChatRequest{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, request := range s.requests {
		if s.expiredLocked(id, now) {
			continue
		}
		available := request.Status == domain.ChatQueued
		if request.Status == domain.ChatWaiting && request.NextAttemptAt != nil {
			available = !now.Before(*request.NextAttemptAt)
		}
		if !available {
			continue
		}
		if err := request.Transition(domain.ChatRunning); err != nil {
			return domain.ChatRequest{}, err
		}
		request.Attempt++
		request.UpdatedAt = now
		request.NextAttemptAt = nil
		return cloneRequest(*request), nil
	}
	return domain.ChatRequest{}, domain.ErrChatRequestUnavailable
}

func (s *Store) Retry(ctx context.Context, id domain.ChatRequestID, transientFailures, providerWaitFailures int, nextAttemptAt time.Time, reasonCode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.requests[id]
	if request == nil {
		return domain.ErrChatRequestNotFound
	}
	if err := request.Transition(domain.ChatWaiting); err != nil {
		return err
	}
	request.TransientFailures = transientFailures
	request.ProviderWaitFailures = providerWaitFailures
	request.NextAttemptAt = &nextAttemptAt
	request.ReasonCode = &reasonCode
	request.Reason = nil
	request.UpdatedAt = s.now()
	return nil
}

func (s *Store) Complete(ctx context.Context, id domain.ChatRequestID, answer string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.requests[id]
	if request == nil {
		return domain.ErrChatRequestNotFound
	}
	if err := request.Transition(domain.ChatCompleted); err != nil {
		return err
	}
	now := s.now()
	request.Answer = answer
	request.ReasonCode = nil
	request.Reason = nil
	request.TransientFailures = 0
	request.ProviderWaitFailures = 0
	request.NextAttemptAt = nil
	request.UpdatedAt = now
	request.ResultReadyAt = &now
	expiresAt := now.Add(chat.ChatResultTTL)
	request.ExpiresAt = &expiresAt
	return nil
}

func (s *Store) Fail(ctx context.Context, id domain.ChatRequestID, reasonCode, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.requests[id]
	if request == nil {
		return domain.ErrChatRequestNotFound
	}
	if err := request.Transition(domain.ChatFailed); err != nil {
		return err
	}
	now := s.now()
	request.ReasonCode = &reasonCode
	request.Reason = &reason
	request.NextAttemptAt = nil
	request.UpdatedAt = now
	request.ResultReadyAt = &now
	expiresAt := now.Add(chat.ChatResultTTL)
	request.ExpiresAt = &expiresAt
	return nil
}

func (s *Store) Ack(ctx context.Context, ownerID int64, id domain.ChatRequestID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request, err := s.ownedRequestLocked(ownerID, id)
	if err != nil {
		return err
	}
	if !request.Terminal() {
		return domain.ErrChatResultNotReady
	}
	delete(s.requests, id)
	return nil
}

func (s *Store) DeleteExpired(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	deleted := 0
	for id := range s.requests {
		if s.expiredLocked(id, now) {
			deleted++
		}
	}
	return deleted, nil
}

func (s *Store) ownedRequestLocked(ownerID int64, id domain.ChatRequestID) (*domain.ChatRequest, error) {
	s.expiredLocked(id, s.now())
	request := s.requests[id]
	if request == nil || request.OwnerID != ownerID {
		return nil, domain.ErrChatRequestNotFound
	}
	return request, nil
}

func (s *Store) expiredLocked(id domain.ChatRequestID, now time.Time) bool {
	request := s.requests[id]
	if request == nil || request.ExpiresAt == nil || now.Before(*request.ExpiresAt) {
		return false
	}
	delete(s.requests, id)
	return true
}

func cloneRequest(request domain.ChatRequest) domain.ChatRequest {
	copy := request
	if request.ReasonCode != nil {
		value := *request.ReasonCode
		copy.ReasonCode = &value
	}
	if request.Reason != nil {
		value := *request.Reason
		copy.Reason = &value
	}
	if request.NextAttemptAt != nil {
		value := *request.NextAttemptAt
		copy.NextAttemptAt = &value
	}
	if request.ResultReadyAt != nil {
		value := *request.ResultReadyAt
		copy.ResultReadyAt = &value
	}
	if request.ExpiresAt != nil {
		value := *request.ExpiresAt
		copy.ExpiresAt = &value
	}
	return copy
}

var _ chat.ChatRequestStore = (*Store)(nil)
