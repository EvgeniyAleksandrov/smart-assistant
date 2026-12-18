package postgres

import (
	"context"
	"errors"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *JobStore) PipelineState(ctx context.Context, jobID int64) (domain.PipelineState, error) {
	job, err := scanJob(s.pool.QueryRow(ctx, "SELECT "+jobColumns+" FROM processing_jobs WHERE id = $1", jobID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PipelineState{}, domain.ErrJobUnavailable
	}
	if err != nil {
		return domain.PipelineState{}, err
	}
	var state domain.PipelineState
	state.Completion.Job = job
	if err := s.pool.QueryRow(ctx,
		"SELECT id, owner_id, upload_id, name, original_file_name, created_at, updated_at FROM meetings WHERE id = $1",
		job.MeetingID,
	).Scan(
		&state.Completion.Meeting.ID,
		&state.Completion.Meeting.OwnerID,
		&state.Completion.Meeting.UploadID,
		&state.Completion.Meeting.Name,
		&state.Completion.Meeting.OriginalFileName,
		&state.Completion.Meeting.CreatedAt,
		&state.Completion.Meeting.UpdatedAt,
	); err != nil {
		return domain.PipelineState{}, err
	}
	upload, err := scanUpload(s.pool.QueryRow(ctx,
		"SELECT "+uploadColumns+" FROM upload_sessions WHERE id = $1",
		state.Completion.Meeting.UploadID,
	))
	if err != nil {
		return domain.PipelineState{}, err
	}
	state.Completion.Upload = upload
	if err := s.pool.QueryRow(ctx, "SELECT path FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", job.MeetingID).Scan(&state.OriginalPath); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.PipelineState{}, err
	}
	if err := s.pool.QueryRow(ctx, "SELECT path FROM audio_assets WHERE meeting_id = $1 AND kind = 'normalized'", job.MeetingID).Scan(&state.NormalizedPath); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.PipelineState{}, err
	}
	var transcription domain.Transcription
	if err := s.pool.QueryRow(ctx,
		"SELECT meeting_id, text, language, provider, model, created_at FROM transcriptions WHERE meeting_id = $1",
		job.MeetingID,
	).Scan(&transcription.MeetingID, &transcription.Text, &transcription.Language, &transcription.Provider, &transcription.Model, &transcription.CreatedAt); err == nil {
		state.Transcription = &transcription
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return domain.PipelineState{}, err
	}
	var summary domain.Summary
	if err := s.pool.QueryRow(ctx,
		"SELECT meeting_id, text, provider, model, created_at FROM summaries WHERE meeting_id = $1",
		job.MeetingID,
	).Scan(&summary.MeetingID, &summary.Text, &summary.Provider, &summary.Model, &summary.CreatedAt); err == nil {
		state.Summary = &summary
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return domain.PipelineState{}, err
	}
	return state, nil
}

func (s *JobStore) SaveNormalized(ctx context.Context, claimed domain.ProcessingJob, artifact ports.AudioArtifact, info ports.MediaInfo) error {
	return WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		meetingID, err := lockClaimedJob(ctx, tx, claimed)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO audio_assets (meeting_id, kind, path, size, container, codec, track_count, duration_seconds)
			VALUES ($1, 'normalized', $2, $3, $4, $5, $6, $7)
			ON CONFLICT (meeting_id, kind) DO UPDATE SET path = EXCLUDED.path,
				container = EXCLUDED.container, codec = EXCLUDED.codec,
				track_count = EXCLUDED.track_count, duration_seconds = EXCLUDED.duration_seconds`,
			meetingID,
			artifact.Path,
			artifact.Size,
			info.Container,
			info.Codec,
			info.TrackCount,
			info.Duration.Seconds(),
		)
		return err
	})
}

func (s *JobStore) SaveTranscription(ctx context.Context, claimed domain.ProcessingJob, transcription domain.Transcription) error {
	return WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		meetingID, err := lockClaimedJob(ctx, tx, claimed)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO transcriptions (meeting_id, text, language, provider, model, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (meeting_id) DO UPDATE SET text = EXCLUDED.text,
				language = EXCLUDED.language, provider = EXCLUDED.provider,
				model = EXCLUDED.model, created_at = EXCLUDED.created_at`,
			meetingID,
			transcription.Text,
			transcription.Language,
			transcription.Provider,
			transcription.Model,
			transcription.CreatedAt,
		)
		return err
	})
}

func (s *JobStore) SaveSummary(ctx context.Context, claimed domain.ProcessingJob, summary domain.Summary) error {
	return WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		meetingID, err := lockClaimedJob(ctx, tx, claimed)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO summaries (meeting_id, text, provider, model, created_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (meeting_id) DO UPDATE SET text = EXCLUDED.text,
				provider = EXCLUDED.provider, model = EXCLUDED.model, created_at = EXCLUDED.created_at`,
			meetingID,
			summary.Text,
			summary.Provider,
			summary.Model,
			summary.CreatedAt,
		)
		return err
	})
}
