package processing

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"time"
)

type Sleeper interface {
	Sleep(context.Context, time.Duration) error
}

type RetryOption func(*Retryer)

func WithRetrySleeper(sleeper Sleeper) RetryOption {
	return func(retryer *Retryer) {
		retryer.sleeper = sleeper
	}
}

func WithRetryRandom(random func() float64) RetryOption {
	return func(retryer *Retryer) {
		retryer.random = random
	}
}

type Retryer struct {
	initialDelay time.Duration
	maxDelay     time.Duration
	maxAttempts  int
	sleeper      Sleeper
	random       func() float64
}

func NewRetryer(initialDelay, maxDelay time.Duration, maxAttempts int, options ...RetryOption) (*Retryer, error) {
	if initialDelay <= 0 || maxDelay < initialDelay || maxAttempts < 0 {
		return nil, fmt.Errorf("invalid retry configuration")
	}
	retryer := &Retryer{initialDelay: initialDelay, maxDelay: maxDelay, maxAttempts: maxAttempts, sleeper: realSleeper{}, random: rand.Float64}
	for _, option := range options {
		option(retryer)
	}
	return retryer, nil
}

func (r *Retryer) Do(ctx context.Context, operation func(context.Context) error) error {
	for attempt := 1; ; attempt++ {
		err := operation(ctx)
		if err == nil {
			return nil
		}
		policy := ClassifyError(err, StageUnknown)
		if policy.Action != ActionRetry && policy.Action != ActionWaitProvider {
			return err
		}
		if r.maxAttempts > 0 && attempt >= r.maxAttempts {
			return fmt.Errorf("retry attempts exhausted: %w", err)
		}
		if err := r.sleeper.Sleep(ctx, r.Delay(attempt, policy.RetryAfter)); err != nil {
			return err
		}
	}
}

func (r *Retryer) Delay(attempt int, retryAfter time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	shift := min(attempt-1, 30)
	base := time.Duration(float64(r.initialDelay) * math.Pow(2, float64(shift)))
	jitterFactor := 0.5 + r.random()/2
	delay := time.Duration(float64(base) * jitterFactor)
	if delay > r.maxDelay {
		delay = r.maxDelay
	}
	if delay < retryAfter {
		delay = retryAfter
	}
	return delay
}

type realSleeper struct{}

func (realSleeper) Sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
