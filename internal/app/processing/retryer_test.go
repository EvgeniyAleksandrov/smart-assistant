package processing

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

func TestRetryerBackoffAndJitter(t *testing.T) {
	retryer := newTestRetryer(t, 100*time.Millisecond, 400*time.Millisecond, 0)
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{attempt: 1, want: 75 * time.Millisecond},
		{attempt: 2, want: 150 * time.Millisecond},
		{attempt: 3, want: 300 * time.Millisecond},
		{attempt: 4, want: 400 * time.Millisecond},
		{attempt: 5, want: 400 * time.Millisecond},
	}
	for _, tt := range tests {
		if got := retryer.Delay(tt.attempt, 0); got != tt.want {
			t.Errorf("Delay(%d) = %s, want %s", tt.attempt, got, tt.want)
		}
	}
	if got := retryer.Delay(1, time.Second); got != time.Second {
		t.Errorf("Retry-After delay = %s, want 1s", got)
	}
}

func TestRetryerRetriesTransientUntilSuccess(t *testing.T) {
	retryer := newTestRetryer(t, 100*time.Millisecond, 400*time.Millisecond, 0)
	sleeper := &fakeSleeper{}
	retryer.sleeper = sleeper
	calls := 0
	err := retryer.Do(context.Background(), func(context.Context) error {
		calls++
		if calls < 3 {
			return &ports.ProviderError{Kind: ports.ProviderTransient}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if calls != 3 {
		t.Errorf("operation calls = %d, want 3", calls)
	}
	wantDelays := []time.Duration{75 * time.Millisecond, 150 * time.Millisecond}
	if !reflect.DeepEqual(sleeper.delays, wantDelays) {
		t.Errorf("sleep delays = %v, want %v", sleeper.delays, wantDelays)
	}
}

func TestRetryerDoesNotRetryPermanentError(t *testing.T) {
	retryer := newTestRetryer(t, 100*time.Millisecond, 400*time.Millisecond, 0)
	sleeper := &fakeSleeper{}
	retryer.sleeper = sleeper
	permanent := &ports.ProviderError{Kind: ports.ProviderPermanent}
	calls := 0
	err := retryer.Do(context.Background(), func(context.Context) error {
		calls++
		return permanent
	})
	if !errors.Is(err, permanent) {
		t.Fatalf("Do() error = %v, want permanent error", err)
	}
	if calls != 1 || len(sleeper.delays) != 0 {
		t.Errorf("permanent error retried: calls=%d delays=%v", calls, sleeper.delays)
	}
}

func TestRetryerStopsOnCancellation(t *testing.T) {
	retryer := newTestRetryer(t, 100*time.Millisecond, 400*time.Millisecond, 0)
	ctx, cancel := context.WithCancel(context.Background())
	sleeper := &fakeSleeper{err: context.Canceled, cancel: cancel}
	retryer.sleeper = sleeper
	calls := 0
	err := retryer.Do(ctx, func(context.Context) error {
		calls++
		return &ports.ProviderError{Kind: ports.ProviderTransient}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Do() error = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Errorf("operation calls after cancellation = %d, want 1", calls)
	}
}

func newTestRetryer(t *testing.T, initial, maximum time.Duration, attempts int) *Retryer {
	t.Helper()
	retryer, err := NewRetryer(initial, maximum, attempts, WithRetryRandom(func() float64 { return 0.5 }))
	if err != nil {
		t.Fatalf("NewRetryer() error = %v", err)
	}
	return retryer
}

type fakeSleeper struct {
	delays []time.Duration
	err    error
	cancel context.CancelFunc
}

func (s *fakeSleeper) Sleep(_ context.Context, delay time.Duration) error {
	s.delays = append(s.delays, delay)
	if s.cancel != nil {
		s.cancel()
	}
	return s.err
}
