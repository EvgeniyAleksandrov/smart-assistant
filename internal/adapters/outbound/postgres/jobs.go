package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type JobStore struct {
	pool *pgxpool.Pool
}

func NewJobStore(pool *pgxpool.Pool) *JobStore {
	return &JobStore{pool: pool}
}

func (s *JobStore) Claim(ctx context.Context, workerID string, now time.Time, lease time.Duration) (domain.ProcessingJob, error) {
	var job domain.ProcessingJob
	err := WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		var jobID int64
		err := tx.QueryRow(ctx,
			`SELECT id FROM processing_jobs
			WHERE (status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= $1))
				OR (status = 'waiting' AND next_attempt_at <= $1)
				OR (status = 'running' AND lease_expires_at < $1)
			ORDER BY created_at
			FOR UPDATE SKIP LOCKED
			LIMIT 1`,
			now,
		).Scan(&jobID)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrJobUnavailable
		}
		if err != nil {
			return err
		}
		job, err = scanJob(tx.QueryRow(ctx,
			`UPDATE processing_jobs
			SET status = 'running', claim_id = gen_random_uuid(), locked_by = $2, locked_at = $3,
				lease_expires_at = $4, heartbeat_at = $3, attempt = attempt + 1,
				next_attempt_at = NULL, updated_at = $3
			WHERE id = $1
			RETURNING `+jobColumns,
			jobID,
			workerID,
			now,
			now.Add(lease),
		))
		return err
	})
	if err != nil {
		return domain.ProcessingJob{}, fmt.Errorf("claim processing job: %w", err)
	}
	return job, nil
}

func lockClaimedJob(ctx context.Context, tx pgx.Tx, claimed domain.ProcessingJob) (int64, error) {
	var meetingID int64
	err := tx.QueryRow(ctx,
		`SELECT meeting_id FROM processing_jobs
		WHERE id = $1 AND claim_id = $2::uuid AND status = 'running'
		FOR UPDATE`,
		claimed.ID,
		claimed.ClaimID,
	).Scan(&meetingID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrJobUnavailable
	}
	if err != nil {
		return 0, fmt.Errorf("lock claimed processing job: %w", err)
	}
	return meetingID, nil
}

func (s *JobStore) Heartbeat(ctx context.Context, claimed domain.ProcessingJob, now time.Time, lease time.Duration) (domain.ProcessingJob, error) {
	job, err := scanJob(s.pool.QueryRow(ctx,
		`UPDATE processing_jobs SET heartbeat_at = $3, lease_expires_at = $4, updated_at = $3
		WHERE id = $1 AND claim_id = $2::uuid AND status = 'running' AND lease_expires_at > $3
		RETURNING `+jobColumns,
		claimed.ID,
		claimed.ClaimID,
		now,
		now.Add(lease),
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProcessingJob{}, domain.ErrJobUnavailable
	}
	if err != nil {
		return domain.ProcessingJob{}, fmt.Errorf("heartbeat processing job: %w", err)
	}
	return job, nil
}

func (s *JobStore) Release(ctx context.Context, claimed domain.ProcessingJob, status domain.JobStatus, stage domain.JobStage, nextAttemptAt *time.Time, reasonCode, _ *string, now time.Time) error {
	result, err := s.pool.Exec(ctx,
		`UPDATE processing_jobs
		SET status = $3, stage = $4, next_attempt_at = $5, reason_code = $6, reason = NULL, claim_id = NULL, locked_by = NULL,
			locked_at = NULL, lease_expires_at = NULL, heartbeat_at = NULL,
			transient_failures = CASE
				WHEN $3 = 'waiting' AND $6 IN ('rate_limited', 'unavailable') THEN 0
				WHEN $3 = 'waiting' AND provider_wait_failures > 0 THEN 1
				WHEN $3 = 'waiting' THEN transient_failures + 1
				WHEN $3 = 'queued' AND $4 <> stage THEN 0
				ELSE transient_failures
			END,
			provider_wait_failures = CASE
				WHEN $3 = 'waiting' AND $6 IN ('rate_limited', 'unavailable') AND transient_failures > 0 THEN 1
				WHEN $3 = 'waiting' AND $6 IN ('rate_limited', 'unavailable') THEN provider_wait_failures + 1
				WHEN $3 = 'waiting' THEN 0
				WHEN $3 = 'queued' AND $4 <> stage THEN 0
				ELSE provider_wait_failures
			END,
			updated_at = $7
		WHERE id = $1 AND claim_id = $2::uuid AND status = 'running'`,
		claimed.ID,
		claimed.ClaimID,
		status,
		stage,
		nextAttemptAt,
		reasonCode,
		now,
	)
	if err != nil {
		return fmt.Errorf("release processing job: %w", err)
	}
	if result.RowsAffected() == 0 {
		return domain.ErrJobUnavailable
	}
	return nil
}

const jobColumns = "id, meeting_id, status, stage, attempt, transient_failures, provider_wait_failures, reason_code, reason, next_attempt_at, claim_id::text, locked_by, locked_at, lease_expires_at, heartbeat_at, created_at, updated_at"

func scanJob(row pgx.Row) (domain.ProcessingJob, error) {
	var job domain.ProcessingJob
	err := row.Scan(
		&job.ID,
		&job.MeetingID,
		&job.Status,
		&job.Stage,
		&job.Attempt,
		&job.TransientFailures,
		&job.ProviderWaitFailures,
		&job.ReasonCode,
		&job.Reason,
		&job.NextAttemptAt,
		&job.ClaimID,
		&job.LockedBy,
		&job.LockedAt,
		&job.LeaseExpiresAt,
		&job.HeartbeatAt,
		&job.CreatedAt,
		&job.UpdatedAt,
	)
	return job, err
}

func (s *JobStore) Finish(ctx context.Context, claimed domain.ProcessingJob, status domain.JobStatus, stage domain.JobStage, reasonCode, reason *string, now time.Time) error {
	result, err := s.pool.Exec(ctx,
		`UPDATE processing_jobs
		SET status = $3, stage = $4, reason_code = $5, reason = $6, next_attempt_at = NULL,
			claim_id = NULL, locked_by = NULL, locked_at = NULL, lease_expires_at = NULL, heartbeat_at = NULL,
			transient_failures = 0, provider_wait_failures = 0, updated_at = $7
		WHERE id = $1 AND claim_id = $2::uuid AND status = 'running'`,
		claimed.ID,
		claimed.ClaimID,
		status,
		stage,
		reasonCode,
		reason,
		now,
	)
	if err != nil {
		return fmt.Errorf("finish processing job: %w", err)
	}
	if result.RowsAffected() == 0 {
		return domain.ErrJobUnavailable
	}
	return nil
}
