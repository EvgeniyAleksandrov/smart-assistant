package postgres

import (
	"context"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *JobStore) SummaryParts(ctx context.Context, jobID int64, round int) ([]domain.SummaryPart, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT job_id, round, part_number, source_start, source_end, text, provider, model, created_at
		FROM summary_parts WHERE job_id = $1 AND round = $2 ORDER BY part_number`,
		jobID,
		round,
	)
	if err != nil {
		return nil, fmt.Errorf("query summary parts: %w", err)
	}
	defer rows.Close()
	parts := make([]domain.SummaryPart, 0)
	for rows.Next() {
		var part domain.SummaryPart
		if err := rows.Scan(&part.JobID, &part.Round, &part.PartNumber, &part.SourceStart, &part.SourceEnd, &part.Text, &part.Provider, &part.Model, &part.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan summary part: %w", err)
		}
		parts = append(parts, part)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate summary parts: %w", err)
	}
	return parts, nil
}

func (s *JobStore) SaveSummaryPart(ctx context.Context, claimed domain.ProcessingJob, part domain.SummaryPart) error {
	return WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockClaimedJob(ctx, tx, claimed); err != nil {
			return err
		}
		result, err := tx.Exec(ctx,
			`INSERT INTO summary_parts (job_id, round, part_number, source_start, source_end, text, provider, model, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (job_id, round, part_number) DO NOTHING`,
			claimed.ID,
			part.Round,
			part.PartNumber,
			part.SourceStart,
			part.SourceEnd,
			part.Text,
			part.Provider,
			part.Model,
			part.CreatedAt,
		)
		if err != nil {
			return fmt.Errorf("insert summary part: %w", err)
		}
		if result.RowsAffected() > 0 {
			return nil
		}
		var existing domain.SummaryPart
		if err := tx.QueryRow(ctx,
			"SELECT source_start, source_end, text, provider, model FROM summary_parts WHERE job_id = $1 AND round = $2 AND part_number = $3",
			claimed.ID,
			part.Round,
			part.PartNumber,
		).Scan(&existing.SourceStart, &existing.SourceEnd, &existing.Text, &existing.Provider, &existing.Model); err != nil {
			return fmt.Errorf("query existing summary part: %w", err)
		}
		if existing.SourceStart != part.SourceStart || existing.SourceEnd != part.SourceEnd || existing.Text != part.Text || existing.Provider != part.Provider || existing.Model != part.Model {
			return domain.ErrSummaryConflict
		}
		return nil
	})
}
