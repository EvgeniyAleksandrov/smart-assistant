package processing

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"go.uber.org/goleak"
)

func TestWorkerPoolLimitsConcurrencyAndFinishesJobs(t *testing.T) {
	defer goleak.VerifyNone(t)
	dispatcher := newFakeDispatcher(6)
	pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(ctx context.Context, job domain.ProcessingJob) JobResult {
		return JobResult{Status: domain.JobCompleted, Stage: domain.StageCompleted}
	}), 0, time.Millisecond, time.Millisecond)
	if err == nil {
		t.Fatal("NewWorkerPool() accepted zero workers")
	}

	var active atomic.Int32
	var maximum atomic.Int32
	started := make(chan struct{}, 6)
	gate := make(chan struct{})
	pool, err = NewWorkerPool(dispatcher, JobHandlerFunc(func(ctx context.Context, job domain.ProcessingJob) JobResult {
		current := active.Add(1)
		defer active.Add(-1)
		for {
			previous := maximum.Load()
			if current <= previous || maximum.CompareAndSwap(previous, current) {
				break
			}
		}
		started <- struct{}{}
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return JobResult{Status: domain.JobCompleted, Stage: domain.StageCompleted}
	}), 2, time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWorkerPool() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()
	for range 2 {
		<-started
	}
	select {
	case <-started:
		t.Fatal("third job started with two workers")
	case <-time.After(20 * time.Millisecond):
	}
	if claims := dispatcher.claimCount(); claims != 2 {
		t.Errorf("claims while all workers are busy = %d, want 2", claims)
	}
	close(gate)
	for range 6 {
		select {
		case <-dispatcher.finishedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("jobs were not finished")
		}
	}
	cancel()
	waitPool(t, done)
	if maximum.Load() > 2 {
		t.Errorf("maximum concurrency = %d, want at most 2", maximum.Load())
	}
	if dispatcher.finishedCount() != 6 {
		t.Errorf("finished jobs = %d, want 6", dispatcher.finishedCount())
	}
}

func TestWorkerPoolPassesFailureReason(t *testing.T) {
	defer goleak.VerifyNone(t)
	dispatcher := newFakeDispatcher(1)
	reasonCode := "permanent"
	reason := "speech recognition failed"
	pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(context.Context, domain.ProcessingJob) JobResult {
		return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed, ReasonCode: &reasonCode, Reason: &reason}
	}), 1, time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWorkerPool() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()
	<-dispatcher.finishedCh
	cancel()
	waitPool(t, done)
	finished := dispatcher.finished[0]
	if finished.ReasonCode == nil || *finished.ReasonCode != reasonCode || finished.Reason == nil || *finished.Reason != reason {
		t.Errorf("finished result = %+v, want reason_code=%q reason=%q", finished, reasonCode, reason)
	}
}

func TestWorkerPoolSkipsSavedTransition(t *testing.T) {
	defer goleak.VerifyNone(t)
	dispatcher := newFakeDispatcher(1)
	started := make(chan struct{})
	pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(context.Context, domain.ProcessingJob) JobResult {
		close(started)
		return JobResult{Status: domain.JobQueued, Stage: domain.StageNormalizing, TransitionSaved: true}
	}), 1, time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWorkerPool() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()
	<-started
	cancel()
	waitPool(t, done)
	if dispatcher.finishedCount() != 0 || dispatcher.releasedCount() != 0 {
		t.Errorf("saved transition was written again: finished=%d released=%d", dispatcher.finishedCount(), dispatcher.releasedCount())
	}
}

func TestWorkerPoolSkipsClaimLostTransition(t *testing.T) {
	defer goleak.VerifyNone(t)
	dispatcher := newFakeDispatcher(1)
	started := make(chan struct{})
	pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(context.Context, domain.ProcessingJob) JobResult {
		close(started)
		return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed, ClaimLost: true}
	}), 1, time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWorkerPool() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()
	<-started
	cancel()
	waitPool(t, done)
	if dispatcher.finishedCount() != 0 || dispatcher.releasedCount() != 0 {
		t.Errorf("lost claim wrote transition: finished=%d released=%d", dispatcher.finishedCount(), dispatcher.releasedCount())
	}
}

func TestWorkerPoolReturnsActiveJobOnShutdown(t *testing.T) {
	defer goleak.VerifyNone(t)
	dispatcher := newFakeDispatcher(1)
	started := make(chan struct{})
	pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(ctx context.Context, job domain.ProcessingJob) JobResult {
		close(started)
		<-ctx.Done()
		return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed}
	}), 1, time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWorkerPool() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()
	<-started
	cancel()
	waitPool(t, done)
	result := <-dispatcher.releasedCh
	if result.Status != domain.JobQueued || result.Stage != domain.StageNormalizing {
		t.Errorf("released job = %+v, want queued/normalizing", result)
	}
}

func waitPool(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker pool did not stop")
	}
}

type fakeDispatcher struct {
	mu         sync.Mutex
	jobs       []domain.ProcessingJob
	claims     int
	finishErr  error
	finished   []JobResult
	released   []JobResult
	finishedCh chan struct{}
	releasedCh chan JobResult
}

func newFakeDispatcher(count int) *fakeDispatcher {
	jobs := make([]domain.ProcessingJob, 0, count)
	for index := range count {
		owner := "dispatcher"
		jobs = append(jobs, domain.ProcessingJob{ID: int64(index + 1), Status: domain.JobRunning, Stage: domain.StageNormalizing, LockedBy: &owner})
	}
	return &fakeDispatcher{jobs: jobs, finishedCh: make(chan struct{}, count), releasedCh: make(chan JobResult, count)}
}

func (d *fakeDispatcher) Claim(ctx context.Context, workerID string) (domain.ProcessingJob, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProcessingJob{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.jobs) == 0 {
		return domain.ProcessingJob{}, domain.ErrJobUnavailable
	}
	d.claims++
	job := d.jobs[0]
	job.LockedBy = &workerID
	d.jobs = d.jobs[1:]
	return job, nil
}

func (d *fakeDispatcher) Heartbeat(_ context.Context, job domain.ProcessingJob) (domain.ProcessingJob, error) {
	return job, nil
}

func (d *fakeDispatcher) Release(_ context.Context, job domain.ProcessingJob, status domain.JobStatus, stage domain.JobStage, nextAttemptAt *time.Time, reasonCode, reason *string) error {
	result := JobResult{Status: status, Stage: stage, NextAttemptAt: nextAttemptAt, ReasonCode: reasonCode, Reason: reason}
	d.mu.Lock()
	d.released = append(d.released, result)
	if status == domain.JobQueued {
		job.Status = status
		job.Stage = stage
		d.jobs = append(d.jobs, job)
	}
	d.mu.Unlock()
	select {
	case d.releasedCh <- result:
	default:
	}
	return nil
}

func (d *fakeDispatcher) Finish(_ context.Context, _ domain.ProcessingJob, status domain.JobStatus, stage domain.JobStage, reasonCode, reason *string) error {
	d.mu.Lock()
	d.finished = append(d.finished, JobResult{Status: status, Stage: stage, ReasonCode: reasonCode, Reason: reason})
	d.mu.Unlock()
	d.finishedCh <- struct{}{}
	return d.finishErr
}

func (d *fakeDispatcher) claimCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.claims
}

func (d *fakeDispatcher) finishedCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.finished)
}

func (d *fakeDispatcher) releasedCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.released)
}
