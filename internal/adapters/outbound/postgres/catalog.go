package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type CatalogStore struct {
	pool *pgxpool.Pool
}

func NewCatalogStore(pool *pgxpool.Pool) *CatalogStore {
	return &CatalogStore{pool: pool}
}

func (s *CatalogStore) ListMeetings(ctx context.Context, ownerID int64, limit int) ([]domain.MeetingListItem, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT m.id, m.owner_id, m.upload_id, m.name, m.original_file_name, m.created_at, m.updated_at,
			j.status, j.stage, s.text
		FROM meetings m
		JOIN processing_jobs j ON j.meeting_id = m.id
		LEFT JOIN summaries s ON s.meeting_id = m.id
		WHERE m.owner_id = $1
		ORDER BY m.created_at DESC
		LIMIT $2`,
		ownerID,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query meetings: %w", err)
	}
	defer rows.Close()
	items := make([]domain.MeetingListItem, 0)
	for rows.Next() {
		var item domain.MeetingListItem
		var summary sql.NullString
		if err := rows.Scan(
			&item.Meeting.ID,
			&item.Meeting.OwnerID,
			&item.Meeting.UploadID,
			&item.Meeting.Name,
			&item.Meeting.OriginalFileName,
			&item.Meeting.CreatedAt,
			&item.Meeting.UpdatedAt,
			&item.Status,
			&item.Stage,
			&summary,
		); err != nil {
			return nil, fmt.Errorf("scan meeting: %w", err)
		}
		if summary.Valid {
			item.Summary = &summary.String
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate meetings: %w", err)
	}
	return items, nil
}

func (s *CatalogStore) MeetingDetails(ctx context.Context, ownerID, meetingID int64) (domain.MeetingDetails, error) {
	var details domain.MeetingDetails
	err := s.pool.QueryRow(ctx,
		"SELECT id, owner_id, upload_id, name, original_file_name, created_at, updated_at FROM meetings WHERE id = $1 AND owner_id = $2",
		meetingID,
		ownerID,
	).Scan(
		&details.Meeting.ID,
		&details.Meeting.OwnerID,
		&details.Meeting.UploadID,
		&details.Meeting.Name,
		&details.Meeting.OriginalFileName,
		&details.Meeting.CreatedAt,
		&details.Meeting.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.MeetingDetails{}, domain.ErrMeetingNotFound
	}
	if err != nil {
		return domain.MeetingDetails{}, fmt.Errorf("query meeting: %w", err)
	}
	job, err := scanJob(s.pool.QueryRow(ctx, "SELECT "+jobColumns+" FROM processing_jobs WHERE meeting_id = $1", meetingID))
	if err != nil {
		return domain.MeetingDetails{}, fmt.Errorf("query meeting job: %w", err)
	}
	details.Job = job
	var transcription domain.Transcription
	if err := s.pool.QueryRow(ctx,
		"SELECT meeting_id, text, language, provider, model, created_at FROM transcriptions WHERE meeting_id = $1",
		meetingID,
	).Scan(&transcription.MeetingID, &transcription.Text, &transcription.Language, &transcription.Provider, &transcription.Model, &transcription.CreatedAt); err == nil {
		details.Transcription = &transcription
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return domain.MeetingDetails{}, err
	}
	var summary domain.Summary
	if err := s.pool.QueryRow(ctx,
		"SELECT meeting_id, text, provider, model, created_at FROM summaries WHERE meeting_id = $1",
		meetingID,
	).Scan(&summary.MeetingID, &summary.Text, &summary.Provider, &summary.Model, &summary.CreatedAt); err == nil {
		details.Summary = &summary
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return domain.MeetingDetails{}, err
	}
	return details, nil
}
