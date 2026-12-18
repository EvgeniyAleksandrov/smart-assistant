package processing

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"go.uber.org/goleak"
)

func TestWorkerPoolHeartbeat(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, func(t *testing.T) {
		dispatcher := newFakeDispatcher(1)
		job, err := dispatcher.Claim(context.Background(), "worker-1")
		if err != nil {
			t.Fatalf("Claim() error = %v", err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(context.Context, domain.ProcessingJob) JobResult {
			close(started)
			<-release
			return JobResult{Status: domain.JobCompleted, Stage: domain.StageCompleted}
		}), 1, time.Hour, time.Hour)
		if err != nil {
			t.Fatalf("NewWorkerPool() error = %v", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pool.process(context.Background(), job, "worker-1")
		}()
		<-started
		synctest.Wait()
		if calls := dispatcher.heartbeatCount(); calls != 0 {
			t.Fatalf("heartbeat calls before interval = %d, want 0", calls)
		}
		synctest.Sleep(time.Hour - time.Nanosecond)
		synctest.Wait()
		if calls := dispatcher.heartbeatCount(); calls != 0 {
			t.Fatalf("heartbeat calls before boundary = %d, want 0", calls)
		}
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		if calls := dispatcher.heartbeatCount(); calls != 1 {
			t.Fatalf("heartbeat calls at boundary = %d, want 1", calls)
		}
		close(release)
		<-done
	})
}

func TestWorkerPoolHeartbeatFailureCancelsHandler(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, func(t *testing.T) {
		dispatcher := newFakeDispatcher(1)
		dispatcher.heartbeatErr = errors.New("heartbeat failed")
		job, err := dispatcher.Claim(context.Background(), "worker-1")
		if err != nil {
			t.Fatalf("Claim() error = %v", err)
		}
		started := make(chan struct{})
		canceled := make(chan struct{})
		pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(ctx context.Context, _ domain.ProcessingJob) JobResult {
			close(started)
			<-ctx.Done()
			close(canceled)
			return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed}
		}), 1, time.Hour, time.Hour)
		if err != nil {
			t.Fatalf("NewWorkerPool() error = %v", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pool.process(context.Background(), job, "worker-1")
		}()
		<-started
		synctest.Sleep(time.Hour)
		<-canceled
		<-done
		if calls := dispatcher.heartbeatCount(); calls != 1 {
			t.Errorf("heartbeat calls = %d, want 1", calls)
		}
		if dispatcher.releasedCount() != 0 || dispatcher.finishedCount() != 0 {
			t.Errorf("heartbeat failure wrote transition: released=%d finished=%d", dispatcher.releasedCount(), dispatcher.finishedCount())
		}
	})
}

func TestWorkerPoolHeartbeatStopsAfterHandler(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, func(t *testing.T) {
		dispatcher := newFakeDispatcher(1)
		job, err := dispatcher.Claim(context.Background(), "worker-1")
		if err != nil {
			t.Fatalf("Claim() error = %v", err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(context.Context, domain.ProcessingJob) JobResult {
			close(started)
			<-release
			return JobResult{Status: domain.JobCompleted, Stage: domain.StageCompleted}
		}), 1, time.Hour, time.Hour)
		if err != nil {
			t.Fatalf("NewWorkerPool() error = %v", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pool.process(context.Background(), job, "worker-1")
		}()
		<-started
		synctest.Wait()
		close(release)
		<-done
		calls := dispatcher.heartbeatCount()
		synctest.Sleep(2 * time.Hour)
		synctest.Wait()
		if after := dispatcher.heartbeatCount(); after != calls {
			t.Errorf("heartbeat calls after handler = %d, want %d", after, calls)
		}
	})
}

func TestWorkerPoolPollingUsesInterval(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, func(t *testing.T) {
		dispatcher := newFakeDispatcher(0)
		pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(context.Context, domain.ProcessingJob) JobResult {
			return JobResult{Status: domain.JobCompleted, Stage: domain.StageCompleted}
		}), 1, time.Hour, time.Hour)
		if err != nil {
			t.Fatalf("NewWorkerPool() error = %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			pool.Run(ctx)
		}()
		synctest.Wait()
		if claims := dispatcher.claimCallCount(); claims != 1 {
			t.Fatalf("initial claims = %d, want 1", claims)
		}
		synctest.Sleep(time.Hour - time.Nanosecond)
		synctest.Wait()
		if claims := dispatcher.claimCallCount(); claims != 1 {
			t.Fatalf("claims before poll interval = %d, want 1", claims)
		}
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		if claims := dispatcher.claimCallCount(); claims != 2 {
			t.Fatalf("claims after poll interval = %d, want 2", claims)
		}
		cancel()
		<-done
	})
}

func TestWorkerPoolLimitsConcurrencyAndFinishesJobs(t *testing.T) {
	defer goleak.VerifyNone(t)
	synctest.Test(t, func(t *testing.T) {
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
		synctest.Wait()
		select {
		case <-started:
			t.Fatal("third job started with two workers")
		default:
		}
		if claims := dispatcher.claimCount(); claims != 2 {
			t.Errorf("claims while all workers are busy = %d, want 2", claims)
		}
		close(gate)
		for range 6 {
			<-dispatcher.finishedCh
		}
		cancel()
		<-done
		if maximum.Load() > 2 {
			t.Errorf("maximum concurrency = %d, want at most 2", maximum.Load())
		}
		if dispatcher.finishedCount() != 6 {
			t.Errorf("finished jobs = %d, want 6", dispatcher.finishedCount())
		}
	})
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
	synctest.Test(t, func(t *testing.T) {
		dispatcher := newFakeDispatcher(1)
		started := make(chan struct{})
		pool, err := NewWorkerPool(dispatcher, JobHandlerFunc(func(ctx context.Context, job domain.ProcessingJob) JobResult {
			close(started)
			<-ctx.Done()
			return JobResult{Status: domain.JobFailed, Stage: domain.StageFailed}
		}), 1, time.Hour, time.Hour)
		if err != nil {
			t.Fatalf("NewWorkerPool() error = %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			pool.Run(ctx)
		}()
		<-started
		cancel()
		<-done
		result := <-dispatcher.releasedCh
		if result.Status != domain.JobQueued || result.Stage != domain.StageNormalizing {
			t.Errorf("released job = %+v, want queued/normalizing", result)
		}
	})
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
	mu           sync.Mutex
	jobs         []domain.ProcessingJob
	claims       int
	claimCalls   int
	heartbeats   int
	heartbeatErr error
	finishErr    error
	finished     []JobResult
	released     []JobResult
	finishedCh   chan struct{}
	releasedCh   chan JobResult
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
	d.claimCalls++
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
	d.mu.Lock()
	defer d.mu.Unlock()
	d.heartbeats++
	return job, d.heartbeatErr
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

func (d *fakeDispatcher) claimCallCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.claimCalls
}

func (d *fakeDispatcher) heartbeatCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.heartbeats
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
