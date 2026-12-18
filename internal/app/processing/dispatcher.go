package processing

import (
	"context"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type JobStore interface {
	Claim(context.Context, string, time.Time, time.Duration) (domain.ProcessingJob, error)
	Heartbeat(context.Context, domain.ProcessingJob, time.Time, time.Duration) (domain.ProcessingJob, error)
	Release(context.Context, domain.ProcessingJob, domain.JobStatus, domain.JobStage, *time.Time, *string, *string, time.Time) error
	Finish(context.Context, domain.ProcessingJob, domain.JobStatus, domain.JobStage, *string, *string, time.Time) error
}

type Dispatcher struct {
	store JobStore
	lease time.Duration
	now   func() time.Time
}

type Option func(*Dispatcher)

func WithClock(now func() time.Time) Option {
	return func(dispatcher *Dispatcher) {
		dispatcher.now = now
	}
}

func NewDispatcher(store JobStore, lease time.Duration, options ...Option) *Dispatcher {
	dispatcher := &Dispatcher{store: store, lease: lease, now: time.Now}
	for _, option := range options {
		option(dispatcher)
	}
	return dispatcher
}

func (d *Dispatcher) Claim(ctx context.Context, workerID string) (domain.ProcessingJob, error) {
	return d.store.Claim(ctx, workerID, d.now(), d.lease)
}

func (d *Dispatcher) Heartbeat(ctx context.Context, job domain.ProcessingJob) (domain.ProcessingJob, error) {
	return d.store.Heartbeat(ctx, job, d.now(), d.lease)
}

func (d *Dispatcher) Release(ctx context.Context, job domain.ProcessingJob, status domain.JobStatus, stage domain.JobStage, nextAttemptAt *time.Time, reasonCode, reason *string) error {
	return d.store.Release(ctx, job, status, stage, nextAttemptAt, reasonCode, reason, d.now())
}

func (d *Dispatcher) Finish(ctx context.Context, job domain.ProcessingJob, status domain.JobStatus, stage domain.JobStage, reasonCode, reason *string) error {
	return d.store.Finish(ctx, job, status, stage, reasonCode, reason, d.now())
}
