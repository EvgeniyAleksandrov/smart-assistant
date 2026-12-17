package processing

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type JobDispatcher interface {
	Claim(context.Context, string) (domain.ProcessingJob, error)
	Heartbeat(context.Context, int64, string) (domain.ProcessingJob, error)
	Release(context.Context, domain.ProcessingJob, string, domain.JobStatus, domain.JobStage, *time.Time, *string, *string) error
	Finish(context.Context, domain.ProcessingJob, string, domain.JobStatus, domain.JobStage, *string, *string) error
}

type JobResult struct {
	Status          domain.JobStatus
	Stage           domain.JobStage
	NextAttemptAt   *time.Time
	ReasonCode      *string
	Reason          *string
	TransitionSaved bool
}

type JobHandler interface {
	Process(context.Context, domain.ProcessingJob) JobResult
}

type JobHandlerFunc func(context.Context, domain.ProcessingJob) JobResult

func (f JobHandlerFunc) Process(ctx context.Context, job domain.ProcessingJob) JobResult {
	return f(ctx, job)
}

type WorkerPool struct {
	dispatcher        JobDispatcher
	handler           JobHandler
	workers           int
	pollInterval      time.Duration
	heartbeatInterval time.Duration
}

func NewWorkerPool(dispatcher JobDispatcher, handler JobHandler, workers int, pollInterval, heartbeatInterval time.Duration) (*WorkerPool, error) {
	if workers <= 0 || pollInterval <= 0 || heartbeatInterval <= 0 {
		return nil, fmt.Errorf("worker count and intervals must be positive")
	}
	return &WorkerPool{dispatcher: dispatcher, handler: handler, workers: workers, pollInterval: pollInterval, heartbeatInterval: heartbeatInterval}, nil
}

func (p *WorkerPool) Run(ctx context.Context) {
	logging.FromContext(ctx).Info("worker pool started",
		zap.String("component", "worker"),
		zap.Int("workers", p.workers),
	)
	defer logging.FromContext(ctx).Info("worker pool stopped", zap.String("component", "worker"))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan domain.ProcessingJob, p.workers)
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		p.dispatch(runCtx, jobs)
	}()

	var workers sync.WaitGroup
	workers.Add(p.workers)
	for index := range p.workers {
		workerID := fmt.Sprintf("worker-%d", index+1)
		go func() {
			defer workers.Done()
			p.work(runCtx, jobs, workerID)
		}()
	}
	<-dispatchDone
	close(jobs)
	workers.Wait()
}

func (p *WorkerPool) dispatch(ctx context.Context, jobs chan<- domain.ProcessingJob) {
	for {
		job, err := p.dispatcher.Claim(ctx, "dispatcher")
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, domain.ErrJobUnavailable) {
				logging.FromContext(ctx).Debug("worker poll empty",
					zap.String("component", "worker"),
					zap.String("worker_id", "dispatcher"),
				)
			} else {
				logging.FromContext(ctx).Error("worker poll failed",
					zap.String("component", "worker"),
					zap.String("worker_id", "dispatcher"),
					zap.String("reason_code", "claim_failed"),
				)
			}
			if !waitContext(ctx, p.pollInterval) {
				return
			}
			continue
		}
		select {
		case jobs <- job:
		case <-ctx.Done():
			p.release(ctx, job, "dispatcher", domain.JobQueued, job.Stage, nil, nil, nil)
			return
		}
	}
}

func (p *WorkerPool) work(ctx context.Context, jobs <-chan domain.ProcessingJob, workerID string) {
	for job := range jobs {
		p.process(ctx, job, workerID)
	}
}

func (p *WorkerPool) process(ctx context.Context, job domain.ProcessingJob, workerID string) {
	ownerID := workerID
	if job.LockedBy != nil {
		ownerID = *job.LockedBy
	}
	jobCtx, cancel := context.WithCancel(ctx)
	heartbeatDone := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(p.heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-jobCtx.Done():
				heartbeatDone <- nil
				return
			case <-ticker.C:
				if _, err := p.dispatcher.Heartbeat(jobCtx, job.ID, ownerID); err != nil {
					logging.FromContext(jobCtx).Error("worker heartbeat failed",
						zap.String("component", "worker"),
						zap.String("worker_id", ownerID),
						zap.Int64("job_id", job.ID),
						zap.Int64("meeting_id", job.MeetingID),
						zap.String("reason_code", "heartbeat_failed"),
					)
					cancel()
					heartbeatDone <- err
					return
				}
				logging.FromContext(jobCtx).Debug("worker heartbeat",
					zap.String("component", "worker"),
					zap.String("worker_id", ownerID),
					zap.Int64("job_id", job.ID),
					zap.Int64("meeting_id", job.MeetingID),
				)
			}
		}
	}()

	result := p.handler.Process(jobCtx, job)
	cancel()
	heartbeatErr := <-heartbeatDone
	if result.TransitionSaved {
		return
	}
	if ctx.Err() != nil {
		p.release(ctx, job, ownerID, domain.JobQueued, job.Stage, nil, nil, nil)
		return
	}
	if heartbeatErr != nil {
		return
	}
	p.release(ctx, job, ownerID, result.Status, result.Stage, result.NextAttemptAt, result.ReasonCode, result.Reason)
}

func (p *WorkerPool) release(ctx context.Context, job domain.ProcessingJob, workerID string, status domain.JobStatus, stage domain.JobStage, nextAttemptAt *time.Time, reasonCode, reason *string) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if status == domain.JobCompleted || status == domain.JobFailed {
		if err := p.dispatcher.Finish(releaseCtx, job, workerID, status, stage, reasonCode, reason); err != nil {
			logTransitionError(releaseCtx, job, workerID, status, stage)
		}
		return
	}
	if err := p.dispatcher.Release(releaseCtx, job, workerID, status, stage, nextAttemptAt, reasonCode, reason); err != nil {
		logTransitionError(releaseCtx, job, workerID, status, stage)
	}
}

func logTransitionError(ctx context.Context, job domain.ProcessingJob, workerID string, status domain.JobStatus, stage domain.JobStage) {
	logging.FromContext(ctx).Error("job transition save failed",
		zap.String("component", "worker"),
		zap.String("worker_id", workerID),
		zap.Int64("job_id", job.ID),
		zap.Int64("meeting_id", job.MeetingID),
		zap.String("status", string(status)),
		zap.String("stage", string(stage)),
		zap.String("reason_code", "transition_save_failed"),
	)
}

func waitContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
