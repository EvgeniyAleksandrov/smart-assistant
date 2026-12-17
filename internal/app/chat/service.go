package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type ContextBuilder interface {
	BuildContext(context.Context, int64, int64, string) (string, error)
}

type Retryer interface {
	Delay(int, time.Duration) time.Duration
}

type ProviderGate interface {
	Acquire(context.Context, string) (func(), error)
	Block(context.Context, string, time.Time, string) error
	Clear(context.Context, string) error
}

type Option func(*Service)

func WithRetryer(retryer Retryer) Option {
	return func(s *Service) {
		s.retryer = retryer
	}
}

func WithProviderGate(provider string, gate ProviderGate) Option {
	return func(s *Service) {
		s.provider = provider
		s.gate = gate
	}
}

func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.now = now
	}
}

type Service struct {
	store          ChatRequestStore
	contextBuilder ContextBuilder
	llm            ports.LLMClient
	attemptTimeout time.Duration
	retryer        Retryer
	gate           ProviderGate
	provider       string
	now            func() time.Time
}

func NewService(store ChatRequestStore, contextBuilder ContextBuilder, llm ports.LLMClient, attemptTimeout time.Duration, options ...Option) (*Service, error) {
	if store == nil || contextBuilder == nil || llm == nil || attemptTimeout <= 0 {
		return nil, fmt.Errorf("invalid chat service configuration")
	}
	retryer, err := processing.NewRetryer(time.Second, 5*time.Minute, 0)
	if err != nil {
		return nil, err
	}
	s := &Service{
		store: store, contextBuilder: contextBuilder, llm: llm, attemptTimeout: attemptTimeout,
		retryer: retryer, provider: "llm", now: time.Now,
	}
	for _, option := range options {
		option(s)
	}
	if s.retryer == nil || s.now == nil {
		return nil, fmt.Errorf("invalid chat service configuration")
	}
	return s, nil
}

func (s *Service) Submit(ctx context.Context, ownerID, meetingID int64, question string) (domain.ChatRequest, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return domain.ChatRequest{}, domain.ErrInvalidQuestion
	}
	if _, err := s.contextBuilder.BuildContext(ctx, ownerID, meetingID, question); err != nil {
		return domain.ChatRequest{}, err
	}
	request := domain.NewChatRequest(ownerID, meetingID, question, s.now())
	if err := s.store.Create(ctx, request); err != nil {
		return domain.ChatRequest{}, fmt.Errorf("create chat request: %w", err)
	}
	logging.FromContext(ctx).Info("chat request queued",
		zap.String("component", "chat"),
		zap.String("request_id", string(request.ID)),
		zap.Int64("owner_id", ownerID),
		zap.Int64("meeting_id", meetingID),
		zap.String("status", string(request.Status)),
	)
	return request, nil
}

func (s *Service) Result(ctx context.Context, ownerID int64, id domain.ChatRequestID) (domain.ChatRequest, error) {
	return s.store.Get(ctx, ownerID, id)
}

func (s *Service) Ack(ctx context.Context, ownerID int64, id domain.ChatRequestID) error {
	return s.store.Ack(ctx, ownerID, id)
}

func (s *Service) RunWorkers(ctx context.Context, count int, pollInterval time.Duration) error {
	if count <= 0 || pollInterval <= 0 {
		return fmt.Errorf("chat worker count and poll interval must be positive")
	}
	logging.FromContext(ctx).Info("chat workers started",
		zap.String("component", "chat_worker"),
		zap.Int("workers", count),
	)
	defer logging.FromContext(ctx).Info("chat workers stopped", zap.String("component", "chat_worker"))
	var wg sync.WaitGroup
	wg.Add(count)
	for index := range count {
		go func() {
			defer wg.Done()
			s.runWorker(ctx, pollInterval, index+1)
		}()
	}
	wg.Wait()
	return nil
}

func (s *Service) RunCleanup(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return fmt.Errorf("chat cleanup interval must be positive")
	}
	logging.FromContext(ctx).Info("chat cleanup started", zap.String("component", "chat_cleanup"))
	defer logging.FromContext(ctx).Info("chat cleanup stopped", zap.String("component", "chat_cleanup"))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			logging.FromContext(ctx).Debug("chat cleanup tick", zap.String("component", "chat_cleanup"))
			deleted, err := s.store.DeleteExpired(ctx)
			if err != nil && !errors.Is(err, context.Canceled) {
				logging.FromContext(ctx).Error("chat cleanup failed",
					zap.String("component", "chat_cleanup"),
					zap.String("reason_code", "cleanup_failed"),
				)
				continue
			}
			if err == nil {
				logging.FromContext(ctx).Debug("chat cleanup completed",
					zap.String("component", "chat_cleanup"),
					zap.Int("deleted", deleted),
				)
			}
		}
	}
}

func (s *Service) runWorker(ctx context.Context, pollInterval time.Duration, workerID int) {
	for {
		if ctx.Err() != nil {
			return
		}
		request, err := s.store.Claim(ctx)
		if err != nil {
			if errors.Is(err, domain.ErrChatRequestUnavailable) {
				logging.FromContext(ctx).Debug("chat poll empty",
					zap.String("component", "chat_worker"),
					zap.Int("worker_id", workerID),
				)
			} else if ctx.Err() == nil {
				logging.FromContext(ctx).Error("chat poll failed",
					zap.String("component", "chat_worker"),
					zap.Int("worker_id", workerID),
					zap.String("reason_code", "claim_failed"),
				)
			}
			if !wait(ctx, pollInterval) {
				return
			}
			continue
		}
		s.process(ctx, request)
	}
}

func (s *Service) process(ctx context.Context, request domain.ChatRequest) {
	started := time.Now()
	ctx = logging.WithFields(ctx,
		zap.String("component", "chat"),
		zap.String("request_id", string(request.ID)),
		zap.Int64("owner_id", request.OwnerID),
		zap.Int64("meeting_id", request.MeetingID),
	)
	logging.FromContext(ctx).Info("chat request started",
		zap.Int("attempt", request.Attempt),
		zap.String("status", string(domain.ChatRunning)),
	)
	contextText, err := s.contextBuilder.BuildContext(ctx, request.OwnerID, request.MeetingID, request.Question)
	if err != nil {
		s.handleFailure(ctx, request, err, started)
		return
	}
	var release func()
	if s.gate != nil {
		release, err = s.gate.Acquire(ctx, s.provider)
		if err != nil {
			s.handleFailure(ctx, request, err, started)
			return
		}
	}
	attemptCtx, cancel := context.WithTimeout(ctx, s.attemptTimeout)
	answer, err := s.llm.Answer(attemptCtx, request.Question, contextText)
	cancel()
	if release != nil {
		release()
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		s.handleFailure(ctx, request, err, started)
		return
	}
	if s.gate != nil {
		if err := s.gate.Clear(ctx, s.provider); err != nil {
			logging.FromContext(ctx).Error("provider gate update failed",
				zap.String("operation", "clear"),
				zap.String("provider", s.provider),
				zap.String("reason_code", "gate_update_failed"),
			)
		}
	}
	if err := s.store.Complete(ctx, request.ID, answer); err != nil {
		logging.FromContext(ctx).Error("chat transition save failed",
			zap.String("status", string(domain.ChatCompleted)),
			zap.Int("attempt", request.Attempt),
		)
		return
	}
	logging.FromContext(ctx).Info("chat request completed",
		zap.String("status", string(domain.ChatCompleted)),
		zap.String("provider", s.provider),
		zap.Int("attempt", request.Attempt),
		zap.Duration("duration", time.Since(started)),
	)
}

func (s *Service) handleFailure(ctx context.Context, request domain.ChatRequest, cause error, started time.Time) {
	if ctx.Err() != nil {
		return
	}
	policy := processing.ClassifyError(cause, processing.StageChat)
	transientFailures, providerWaitFailures := request.TransientFailures, request.ProviderWaitFailures
	if policy.Action == processing.ActionRetry || policy.Action == processing.ActionWaitProvider {
		policy, transientFailures, providerWaitFailures = processing.ApplyRetryBudget(policy, processing.StageChat, transientFailures, providerWaitFailures)
	}
	switch policy.Action {
	case processing.ActionRetry, processing.ActionWaitProvider, processing.ActionQueue:
		failures := 1
		if policy.Action == processing.ActionRetry {
			failures = transientFailures
		} else if policy.Action == processing.ActionWaitProvider {
			failures = providerWaitFailures
		}
		delay := s.retryer.Delay(failures, policy.RetryAfter)
		nextAttemptAt := s.now().Add(delay)
		if s.gate != nil && policy.Action == processing.ActionWaitProvider {
			if err := s.gate.Block(ctx, s.provider, nextAttemptAt, policy.ReasonCode); err != nil {
				logging.FromContext(ctx).Error("provider gate update failed",
					zap.String("operation", "block"),
					zap.String("provider", s.provider),
					zap.String("reason_code", "gate_update_failed"),
				)
			}
		}
		if err := s.store.Retry(ctx, request.ID, transientFailures, providerWaitFailures, nextAttemptAt, policy.ReasonCode); err != nil {
			logging.FromContext(ctx).Error("chat transition save failed",
				zap.String("status", string(domain.ChatWaiting)),
				zap.Int("attempt", request.Attempt),
			)
			return
		}
		logging.FromContext(ctx).Warn("chat request waiting",
			zap.String("status", string(domain.ChatWaiting)),
			zap.String("provider", s.provider),
			zap.Int("attempt", request.Attempt),
			zap.String("reason_code", policy.ReasonCode),
			zap.Time("next_attempt_at", nextAttemptAt),
			zap.Duration("duration", time.Since(started)),
		)
	default:
		reasonCode := policy.ReasonCode
		if reasonCode == "" {
			reasonCode = "chat_failed"
		}
		if err := s.store.Fail(ctx, request.ID, reasonCode, policy.Reason); err != nil {
			logging.FromContext(ctx).Error("chat transition save failed",
				zap.String("status", string(domain.ChatFailed)),
				zap.Int("attempt", request.Attempt),
			)
			return
		}
		logging.FromContext(ctx).Error("chat request failed",
			zap.String("status", string(domain.ChatFailed)),
			zap.String("provider", s.provider),
			zap.Int("attempt", request.Attempt),
			zap.String("reason_code", reasonCode),
			zap.String("reason", policy.Reason),
			zap.Duration("duration", time.Since(started)),
		)
	}
}

func wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
