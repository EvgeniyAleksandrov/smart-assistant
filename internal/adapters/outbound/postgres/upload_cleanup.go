package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func (s *UploadStore) ExpireUploads(ctx context.Context, now time.Time) ([]domain.UploadSession, error) {
	rows, err := s.pool.Query(ctx,
		`UPDATE upload_sessions SET status = 'expired', updated_at = $1
		WHERE status = 'open' AND expires_at <= $1
		RETURNING `+uploadColumns,
		now,
	)
	if err != nil {
		return nil, fmt.Errorf("expire upload sessions: %w", err)
	}
	defer rows.Close()
	sessions := make([]domain.UploadSession, 0)
	for rows.Next() {
		session, err := scanUpload(rows)
		if err != nil {
			return nil, fmt.Errorf("scan expired upload: %w", err)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate expired uploads: %w", err)
	}
	return sessions, nil
}
