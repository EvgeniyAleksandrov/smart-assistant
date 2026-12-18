package postgres

import (
	"context"
	"fmt"
)

func (s *UploadStore) ReferencedPaths(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT path FROM upload_parts
		UNION
		SELECT path FROM audio_assets`,
	)
	if err != nil {
		return nil, fmt.Errorf("query referenced audio paths: %w", err)
	}
	defer rows.Close()
	paths := make([]string, 0)
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("scan referenced audio path: %w", err)
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate referenced audio paths: %w", err)
	}
	return paths, nil
}

func (s *UploadStore) CompletedUploadIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT u.id
		FROM upload_sessions u
		JOIN meetings m ON m.upload_id = u.id
		JOIN audio_assets a ON a.meeting_id = m.id AND a.kind = 'original'
		WHERE u.status = 'completed'
		ORDER BY u.id`,
	)
	if err != nil {
		return nil, fmt.Errorf("query completed uploads with original assets: %w", err)
	}
	defer rows.Close()
	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan completed upload ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate completed upload IDs: %w", err)
	}
	return ids, nil
}
