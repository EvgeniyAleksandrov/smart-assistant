package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *JobStore) TranscriptionParts(ctx context.Context, jobID int64) ([]domain.TranscriptionPart, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT job_id, part_number, start_seconds, end_seconds, path, text, language, provider, model, created_at, updated_at
		FROM transcription_parts WHERE job_id = $1 ORDER BY part_number`,
		jobID,
	)
	if err != nil {
		return nil, fmt.Errorf("load transcription parts: %w", err)
	}
	defer rows.Close()
	return scanTranscriptionParts(rows)
}

func (s *JobStore) RegisterTranscriptionParts(ctx context.Context, parts []domain.TranscriptionPart) error {
	return WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		for _, part := range parts {
			if _, err := tx.Exec(ctx,
				`INSERT INTO transcription_parts (job_id, part_number, start_seconds, end_seconds, path)
				VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (job_id, part_number) DO UPDATE SET
					start_seconds = EXCLUDED.start_seconds, end_seconds = EXCLUDED.end_seconds, path = EXCLUDED.path`,
				part.JobID,
				part.PartNumber,
				part.StartSeconds,
				part.EndSeconds,
				part.Path,
			); err != nil {
				return fmt.Errorf("register transcription part: %w", err)
			}
		}
		return nil
	})
}

func (s *JobStore) SaveTranscriptionPart(ctx context.Context, part domain.TranscriptionPart) error {
	if part.Text == nil {
		return fmt.Errorf("transcription part text is required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO transcription_parts (
			job_id, part_number, start_seconds, end_seconds, path, text, language, provider, model
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (job_id, part_number) DO UPDATE SET
			text = EXCLUDED.text, language = EXCLUDED.language, provider = EXCLUDED.provider,
			model = EXCLUDED.model, updated_at = now()`,
		part.JobID,
		part.PartNumber,
		part.StartSeconds,
		part.EndSeconds,
		part.Path,
		part.Text,
		part.Language,
		part.Provider,
		part.Model,
	)
	if err != nil {
		return fmt.Errorf("save transcription part: %w", err)
	}
	_, err = s.pool.Exec(ctx,
		"UPDATE processing_jobs SET transient_failures = 0, provider_wait_failures = 0, updated_at = now() WHERE id = $1",
		part.JobID,
	)
	if err != nil {
		return fmt.Errorf("reset transcription retry counters: %w", err)
	}
	return nil
}

func (s *JobStore) CompleteTranscription(ctx context.Context, jobID int64) error {
	return WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		var meetingID int64
		if err := tx.QueryRow(ctx, "SELECT meeting_id FROM processing_jobs WHERE id = $1 FOR UPDATE", jobID).Scan(&meetingID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx,
			`SELECT job_id, part_number, start_seconds, end_seconds, path, text, language, provider, model, created_at, updated_at
			FROM transcription_parts WHERE job_id = $1 ORDER BY part_number FOR UPDATE`,
			jobID,
		)
		if err != nil {
			return err
		}
		parts, scanErr := scanTranscriptionParts(rows)
		rows.Close()
		if scanErr != nil {
			return scanErr
		}
		if len(parts) == 0 {
			return fmt.Errorf("transcription parts are not ready")
		}
		texts := make([]string, 0, len(parts))
		for index, part := range parts {
			if part.PartNumber != index+1 || part.Text == nil {
				return fmt.Errorf("transcription parts are not ready")
			}
			if *part.Text != "" {
				texts = append(texts, *part.Text)
			}
		}
		first := parts[0]
		if _, err := tx.Exec(ctx,
			`INSERT INTO transcriptions (meeting_id, text, language, provider, model)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (meeting_id) DO UPDATE SET text = EXCLUDED.text,
				language = EXCLUDED.language, provider = EXCLUDED.provider,
				model = EXCLUDED.model, created_at = now()`,
			meetingID,
			strings.Join(texts, "\n\n"),
			first.Language,
			first.Provider,
			first.Model,
		); err != nil {
			return err
		}
		return nil
	})
}

func scanTranscriptionParts(rows pgx.Rows) ([]domain.TranscriptionPart, error) {
	var parts []domain.TranscriptionPart
	for rows.Next() {
		var part domain.TranscriptionPart
		var language, provider, model *string
		if err := rows.Scan(
			&part.JobID,
			&part.PartNumber,
			&part.StartSeconds,
			&part.EndSeconds,
			&part.Path,
			&part.Text,
			&language,
			&provider,
			&model,
			&part.CreatedAt,
			&part.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if language != nil {
			part.Language = *language
		}
		if provider != nil {
			part.Provider = *provider
		}
		if model != nil {
			part.Model = *model
		}
		parts = append(parts, part)
	}
	return parts, rows.Err()
}
