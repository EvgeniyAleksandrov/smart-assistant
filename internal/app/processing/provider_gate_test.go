package processing

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestProviderGatePauseUpdateRules(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("shorter active pause does not replace longer pause", func(t *testing.T) {
		store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
		gate := NewProviderGate(store, func() time.Time { return now })
		blockedUntil := now.Add(time.Minute)
		if err := gate.Block(context.Background(), "speech", blockedUntil, "rate_limited"); err != nil {
			t.Fatal(err)
		}
		if err := gate.Block(context.Background(), "speech", now.Add(time.Second), "unavailable"); err != nil {
			t.Fatal(err)
		}

		state := store.states["speech"]
		if state.BlockedUntil == nil || !state.BlockedUntil.Equal(blockedUntil) {
			t.Errorf("blocked until = %v, want %v", state.BlockedUntil, blockedUntil)
		}
		if state.ReasonCode == nil || *state.ReasonCode != "rate_limited" {
			t.Errorf("reason code = %v, want rate_limited", state.ReasonCode)
		}
	})

	t.Run("longer active pause extends pause", func(t *testing.T) {
		store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
		gate := NewProviderGate(store, func() time.Time { return now })
		if err := gate.Block(context.Background(), "speech", now.Add(time.Second), "unavailable"); err != nil {
			t.Fatal(err)
		}
		blockedUntil := now.Add(time.Minute)
		if err := gate.Block(context.Background(), "speech", blockedUntil, "rate_limited"); err != nil {
			t.Fatal(err)
		}

		state := store.states["speech"]
		if state.BlockedUntil == nil || !state.BlockedUntil.Equal(blockedUntil) {
			t.Errorf("blocked until = %v, want %v", state.BlockedUntil, blockedUntil)
		}
		if state.ReasonCode == nil || *state.ReasonCode != "rate_limited" {
			t.Errorf("reason code = %v, want rate_limited", state.ReasonCode)
		}
	})

	t.Run("clear preserves active pause", func(t *testing.T) {
		store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
		gate := NewProviderGate(store, func() time.Time { return now })
		blockedUntil := now.Add(time.Minute)
		if err := gate.Block(context.Background(), "speech", blockedUntil, "rate_limited"); err != nil {
			t.Fatal(err)
		}
		if err := gate.Clear(context.Background(), "speech"); err != nil {
			t.Fatal(err)
		}

		state := store.states["speech"]
		if state.BlockedUntil == nil || !state.BlockedUntil.Equal(blockedUntil) {
			t.Errorf("blocked until = %v, want %v", state.BlockedUntil, blockedUntil)
		}
		if state.ReasonCode == nil || *state.ReasonCode != "rate_limited" {
			t.Errorf("reason code = %v, want rate_limited", state.ReasonCode)
		}
	})

	t.Run("new block replaces expired pause", func(t *testing.T) {
		store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
		gate := NewProviderGate(store, func() time.Time { return now })
		if err := gate.Block(context.Background(), "speech", now.Add(-time.Minute), "unavailable"); err != nil {
			t.Fatal(err)
		}
		blockedUntil := now.Add(time.Minute)
		if err := gate.Block(context.Background(), "speech", blockedUntil, "rate_limited"); err != nil {
			t.Fatal(err)
		}

		state := store.states["speech"]
		if state.BlockedUntil == nil || !state.BlockedUntil.Equal(blockedUntil) {
			t.Errorf("blocked until = %v, want %v", state.BlockedUntil, blockedUntil)
		}
		if state.ReasonCode == nil || *state.ReasonCode != "rate_limited" {
			t.Errorf("reason code = %v, want rate_limited", state.ReasonCode)
		}
	})

	t.Run("clear removes expired pause", func(t *testing.T) {
		store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
		gate := NewProviderGate(store, func() time.Time { return now })
		if err := gate.Block(context.Background(), "speech", now.Add(-time.Minute), "rate_limited"); err != nil {
			t.Fatal(err)
		}
		if err := gate.Clear(context.Background(), "speech"); err != nil {
			t.Fatal(err)
		}

		state := store.states["speech"]
		if state.BlockedUntil != nil || state.ReasonCode != nil {
			t.Errorf("state after clear = %+v, want no pause", state)
		}
	})
}

func TestProviderGateConcurrencyAndRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
	gate := NewProviderGate(store, func() time.Time { return now }, WithProviderConcurrency(2))
	blockedUntil := now.Add(time.Minute)
	if err := gate.Block(context.Background(), "speech", blockedUntil, "rate_limited"); err != nil {
		t.Fatalf("Block() error = %v", err)
	}
	_, err := gate.Acquire(context.Background(), "speech")
	var providerErr *ports.ProviderError
	if !errors.As(err, &providerErr) {
		t.Fatalf("Acquire() error = %v, want ProviderError", err)
	}
	if providerErr.RetryAfter != time.Minute {
		t.Errorf("Retry-After = %s, want 1m", providerErr.RetryAfter)
	}

	now = blockedUntil
	var active atomic.Int32
	var maximum atomic.Int32
	acquired := make(chan struct{}, 5)
	releaseAll := make(chan struct{})
	var workers sync.WaitGroup
	for range 5 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			release, err := gate.Acquire(context.Background(), "speech")
			if err != nil {
				t.Errorf("Acquire() error = %v", err)
				return
			}
			current := active.Add(1)
			for {
				previous := maximum.Load()
				if current <= previous || maximum.CompareAndSwap(previous, current) {
					break
				}
			}
			acquired <- struct{}{}
			<-releaseAll
			active.Add(-1)
			release()
		}()
	}
	for range 2 {
		<-acquired
	}
	select {
	case <-acquired:
		t.Fatal("third provider call acquired a slot above the limit")
	case <-time.After(20 * time.Millisecond):
	}
	close(releaseAll)
	workers.Wait()
	if maximum.Load() > 2 {
		t.Errorf("provider concurrency = %d, want at most 2", maximum.Load())
	}
}

type memoryProviderStore struct {
	mu     sync.Mutex
	states map[string]domain.ProviderState
}

func (s *memoryProviderStore) ProviderState(_ context.Context, provider string) (domain.ProviderState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, ok := s.states[provider]; ok {
		return state, nil
	}
	return domain.ProviderState{Provider: provider}, nil
}

func (s *memoryProviderStore) BlockProvider(_ context.Context, provider string, until time.Time, reason string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.states[provider]
	if state.BlockedUntil != nil && state.BlockedUntil.After(now) && !until.After(*state.BlockedUntil) {
		return nil
	}
	s.states[provider] = domain.ProviderState{Provider: provider, BlockedUntil: &until, ReasonCode: &reason, UpdatedAt: now}
	return nil
}

func (s *memoryProviderStore) ClearProvider(_ context.Context, provider string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.states[provider]
	if state.BlockedUntil != nil && state.BlockedUntil.After(now) {
		return nil
	}
	s.states[provider] = domain.ProviderState{Provider: provider, UpdatedAt: now}
	return nil
}

func TestProviderGateUsesSeparateLimitsAndPause(t *testing.T) {
	store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
	gate := NewProviderGate(store, time.Now,
		WithProviderConcurrency(3),
		WithProviderLimit(ports.ProviderKimiCode, 2),
		WithProviderLimit(ports.ProviderWhisperCPP, 1),
	)
	firstKimi, err := gate.Acquire(context.Background(), ports.ProviderKimiCode)
	if err != nil {
		t.Fatal(err)
	}
	defer firstKimi()
	secondKimi, err := gate.Acquire(context.Background(), ports.ProviderKimiCode)
	if err != nil {
		t.Fatal(err)
	}
	defer secondKimi()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := gate.Acquire(ctx, ports.ProviderKimiCode); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("third Kimi acquire error = %v, want deadline", err)
	}
	whisper, err := gate.Acquire(context.Background(), ports.ProviderWhisperCPP)
	if err != nil {
		t.Fatalf("independent whisper acquire: %v", err)
	}
	whisperCtx, whisperCancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer whisperCancel()
	if _, err := gate.Acquire(whisperCtx, ports.ProviderWhisperCPP); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("second whisper acquire error = %v, want deadline", err)
	}
	whisper()
	blockedUntil := time.Now().Add(time.Minute)
	if err := gate.Block(context.Background(), ports.ProviderKimiCode, blockedUntil, "rate_limited"); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Acquire(context.Background(), ports.ProviderKimiCode); err == nil {
		t.Error("Kimi acquire succeeded during shared pause")
	}
	if _, err := gate.Acquire(context.Background(), ports.ProviderWhisperCPP); err != nil {
		t.Errorf("Kimi pause blocked whisper: %v", err)
	}
}
