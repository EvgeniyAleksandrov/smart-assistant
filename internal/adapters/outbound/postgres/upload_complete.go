package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *UploadStore) CompleteUpload(ctx context.Context, ownerID, uploadID int64, completionKey string, now time.Time) (domain.CompletionResult, error) {
	var result domain.CompletionResult
	err := WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		session, err := scanUpload(tx.QueryRow(ctx,
			"SELECT "+uploadColumns+" FROM upload_sessions WHERE id = $1 AND owner_id = $2 FOR UPDATE",
			uploadID,
			ownerID,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrUploadNotFound
		}
		if err != nil {
			return err
		}
		if session.Status == domain.UploadCompleted {
			if session.CompletionKey == nil || *session.CompletionKey != completionKey {
				return domain.ErrUploadConflict
			}
			result, err = completionResult(ctx, tx, session)
			return err
		}
		if session.Status == domain.UploadExpired || !now.Before(session.ExpiresAt) {
			return domain.ErrUploadExpired
		}
		if session.Status != domain.UploadOpen {
			return domain.ErrUploadConflict
		}
		rows, err := tx.Query(ctx, "SELECT part_number, size FROM upload_parts WHERE upload_id = $1 ORDER BY part_number", uploadID)
		if err != nil {
			return err
		}
		defer rows.Close()
		confirmed := 0
		for rows.Next() {
			var partNumber int
			var size int64
			if err := rows.Scan(&partNumber, &size); err != nil {
				return err
			}
			confirmed++
			expectedSize := session.PartSize
			if partNumber == session.PartCount {
				expectedSize = session.FileSize - int64(partNumber-1)*session.PartSize
			}
			if partNumber != confirmed || partNumber > session.PartCount || size != expectedSize {
				return domain.ErrUploadIncomplete
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if confirmed != session.PartCount {
			return domain.ErrUploadIncomplete
		}
		completedAt := now
		session, err = scanUpload(tx.QueryRow(ctx,
			`UPDATE upload_sessions
			SET status = $2, completion_key = $3, completed_at = $4, updated_at = $4
			WHERE id = $1
			RETURNING `+uploadColumns,
			uploadID,
			domain.UploadCompleted,
			completionKey,
			completedAt,
		))
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx,
			`INSERT INTO meetings (owner_id, upload_id, name, original_file_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $5)
			RETURNING id, owner_id, upload_id, name, original_file_name, created_at, updated_at`,
			ownerID,
			uploadID,
			session.FileName,
			session.FileName,
			now,
		).Scan(
			&result.Meeting.ID,
			&result.Meeting.OwnerID,
			&result.Meeting.UploadID,
			&result.Meeting.Name,
			&result.Meeting.OriginalFileName,
			&result.Meeting.CreatedAt,
			&result.Meeting.UpdatedAt,
		); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx,
			`INSERT INTO processing_jobs (meeting_id, status, stage, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4)
			RETURNING id, meeting_id, status, stage, attempt, transient_failures, provider_wait_failures, created_at, updated_at`,
			result.Meeting.ID,
			domain.JobQueued,
			domain.StageAssembling,
			now,
		).Scan(&result.Job.ID, &result.Job.MeetingID, &result.Job.Status, &result.Job.Stage, &result.Job.Attempt, &result.Job.TransientFailures, &result.Job.ProviderWaitFailures, &result.Job.CreatedAt, &result.Job.UpdatedAt); err != nil {
			return err
		}
		result.Upload = session
		return nil
	})
	if err != nil {
		return domain.CompletionResult{}, fmt.Errorf("complete upload transaction: %w", err)
	}
	return result, nil
}

func completionResult(ctx context.Context, tx pgx.Tx, session domain.UploadSession) (domain.CompletionResult, error) {
	result := domain.CompletionResult{Upload: session}
	if err := tx.QueryRow(ctx,
		"SELECT id, owner_id, upload_id, name, original_file_name, created_at, updated_at FROM meetings WHERE upload_id = $1 AND owner_id = $2",
		session.ID,
		session.OwnerID,
	).Scan(
		&result.Meeting.ID,
		&result.Meeting.OwnerID,
		&result.Meeting.UploadID,
		&result.Meeting.Name,
		&result.Meeting.OriginalFileName,
		&result.Meeting.CreatedAt,
		&result.Meeting.UpdatedAt,
	); err != nil {
		return domain.CompletionResult{}, err
	}
	if err := tx.QueryRow(ctx,
		"SELECT id, meeting_id, status, stage, attempt, transient_failures, provider_wait_failures, created_at, updated_at FROM processing_jobs WHERE meeting_id = $1",
		result.Meeting.ID,
	).Scan(&result.Job.ID, &result.Job.MeetingID, &result.Job.Status, &result.Job.Stage, &result.Job.Attempt, &result.Job.TransientFailures, &result.Job.ProviderWaitFailures, &result.Job.CreatedAt, &result.Job.UpdatedAt); err != nil {
		return domain.CompletionResult{}, err
	}
	return result, nil
}

func (s *UploadStore) RecordAssembly(ctx context.Context, claimed domain.ProcessingJob, result domain.CompletionResult, artifact ports.AudioArtifact) (ports.AudioArtifact, bool, error) {
	var confirmed ports.AudioArtifact
	inserted := false
	err := WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		meetingID, err := lockClaimedJob(ctx, tx, claimed)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx,
			`INSERT INTO audio_assets (meeting_id, kind, path, size, checksum_sha256)
			VALUES ($1, 'original', $2, $3, $4)
			ON CONFLICT (meeting_id, kind) DO NOTHING
			RETURNING path, size, checksum_sha256`,
			meetingID,
			artifact.Path,
			artifact.Size,
			artifact.SHA256,
		).Scan(&confirmed.Path, &confirmed.Size, &confirmed.SHA256)
		if err == nil {
			inserted = true
		} else if errors.Is(err, pgx.ErrNoRows) {
			if err := tx.QueryRow(ctx,
				"SELECT path, size, checksum_sha256 FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'",
				meetingID,
			).Scan(&confirmed.Path, &confirmed.Size, &confirmed.SHA256); err != nil {
				return err
			}
			if confirmed.Size != artifact.Size || !bytes.Equal(confirmed.SHA256, artifact.SHA256) {
				return domain.ErrUploadConflict
			}
		} else {
			return err
		}
		_, err = tx.Exec(ctx,
			`UPDATE processing_jobs
			SET status = 'queued', stage = 'normalizing', transient_failures = 0, provider_wait_failures = 0,
				reason_code = NULL, reason = NULL, next_attempt_at = NULL, claim_id = NULL,
				locked_by = NULL, locked_at = NULL, lease_expires_at = NULL, heartbeat_at = NULL, updated_at = $2
			WHERE id = $1`,
			claimed.ID,
			time.Now(),
		)
		return err
	})
	if err != nil {
		return ports.AudioArtifact{}, false, fmt.Errorf("record assembly transaction: %w", err)
	}
	return confirmed, inserted, nil
}
