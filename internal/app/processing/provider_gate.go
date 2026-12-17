package processing

import (
	"context"
	"sync"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type ProviderStateStore interface {
	ProviderState(context.Context, string) (domain.ProviderState, error)
	BlockProvider(context.Context, string, time.Time, string, time.Time) error
	ClearProvider(context.Context, string, time.Time) error
}

type ProviderGate struct {
	store  ProviderStateStore
	now    func() time.Time
	mu     sync.Mutex
	limit  int
	limits map[string]int
	slots  map[string]chan struct{}
}

type ProviderGateOption func(*ProviderGate)

func WithProviderConcurrency(limit int) ProviderGateOption {
	return func(gate *ProviderGate) {
		gate.limit = limit
	}
}

func WithProviderLimit(provider string, limit int) ProviderGateOption {
	return func(gate *ProviderGate) {
		gate.limits[provider] = limit
	}
}

func NewProviderGate(store ProviderStateStore, now func() time.Time, options ...ProviderGateOption) *ProviderGate {
	if now == nil {
		now = time.Now
	}
	gate := &ProviderGate{store: store, now: now, limit: 1, limits: make(map[string]int), slots: make(map[string]chan struct{})}
	for _, option := range options {
		option(gate)
	}
	return gate
}

func (g *ProviderGate) Check(ctx context.Context, provider string) error {
	state, err := g.store.ProviderState(ctx, provider)
	if err != nil {
		return err
	}
	now := g.now()
	if state.BlockedUntil != nil && now.Before(*state.BlockedUntil) {
		return &ports.ProviderError{
			Kind:       ports.ProviderRateLimited,
			Provider:   provider,
			RetryAfter: state.BlockedUntil.Sub(now),
		}
	}
	return nil
}

func (g *ProviderGate) Acquire(ctx context.Context, provider string) (func(), error) {
	if err := g.Check(ctx, provider); err != nil {
		return nil, err
	}
	g.mu.Lock()
	slots := g.slots[provider]
	if slots == nil {
		limit := g.limit
		if providerLimit := g.limits[provider]; providerLimit > 0 {
			limit = providerLimit
		}
		slots = make(chan struct{}, limit)
		g.slots[provider] = slots
	}
	g.mu.Unlock()
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := g.Check(ctx, provider); err != nil {
		<-slots
		return nil, err
	}
	logging.FromContext(ctx).Debug("provider gate acquired",
		zap.String("component", "provider_gate"),
		zap.String("provider", provider),
	)
	var once sync.Once
	return func() {
		once.Do(func() {
			<-slots
			logging.FromContext(ctx).Debug("provider gate released",
				zap.String("component", "provider_gate"),
				zap.String("provider", provider),
			)
		})
	}, nil
}

func (g *ProviderGate) Block(ctx context.Context, provider string, until time.Time, reason string) error {
	if err := g.store.BlockProvider(ctx, provider, until, reason, g.now()); err != nil {
		return err
	}
	logging.FromContext(ctx).Debug("provider gate blocked",
		zap.String("component", "provider_gate"),
		zap.String("provider", provider),
		zap.Time("blocked_until", until),
		zap.String("reason_code", reason),
	)
	return nil
}

func (g *ProviderGate) Clear(ctx context.Context, provider string) error {
	if err := g.store.ClearProvider(ctx, provider, g.now()); err != nil {
		return err
	}
	logging.FromContext(ctx).Debug("provider gate cleared",
		zap.String("component", "provider_gate"),
		zap.String("provider", provider),
	)
	return nil
}
