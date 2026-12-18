package postgres

import (
	"context"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

type SearchStore struct {
	pool *pgxpool.Pool
}

func NewSearchStore(pool *pgxpool.Pool) *SearchStore {
	return &SearchStore{pool: pool}
}

func (s *SearchStore) SearchFTS(ctx context.Context, ownerID int64, query string, limit int) ([]domain.SearchResult, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT m.id, m.created_at, j.status,
			ts_headline('russian', concat_ws(E'\n', t.text, s.text), websearch_to_tsquery('russian', $2), 'MaxWords=20,MinWords=10,MaxFragments=2'),
			ts_rank(to_tsvector('russian', coalesce(t.text, '')) || to_tsvector('russian', coalesce(s.text, '')), websearch_to_tsquery('russian', $2)) AS rank
		FROM meetings m
		JOIN processing_jobs j ON j.meeting_id = m.id
		LEFT JOIN transcriptions t ON t.meeting_id = m.id
		LEFT JOIN summaries s ON s.meeting_id = m.id
		WHERE m.owner_id = $1
			AND (to_tsvector('russian', coalesce(t.text, '')) || to_tsvector('russian', coalesce(s.text, ''))) @@ websearch_to_tsquery('russian', $2)
		ORDER BY rank DESC, m.created_at DESC
		LIMIT $3`,
		ownerID,
		query,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query FTS meetings: %w", err)
	}
	return scanSearchResults(rows)
}

func (s *SearchStore) SearchSubstring(ctx context.Context, ownerID int64, query, escapedQuery string, limit int) ([]domain.SearchResult, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT m.id, m.created_at, j.status,
			substring(concat_ws(E'\n', t.text, s.text) FROM greatest(1, strpos(lower(concat_ws(E'\n', t.text, s.text)), lower($2)) - 40) FOR 160),
			0.0::float8 AS rank
		FROM meetings m
		JOIN processing_jobs j ON j.meeting_id = m.id
		LEFT JOIN transcriptions t ON t.meeting_id = m.id
		LEFT JOIN summaries s ON s.meeting_id = m.id
		WHERE m.owner_id = $1
			AND (lower(t.text) LIKE '%' || $3 || '%' ESCAPE '\' OR lower(s.text) LIKE '%' || $3 || '%' ESCAPE '\')
		ORDER BY m.created_at DESC
		LIMIT $4`,
		ownerID,
		query,
		escapedQuery,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query substring meetings: %w", err)
	}
	return scanSearchResults(rows)
}

type searchRows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close()
}

func scanSearchResults(rows searchRows) ([]domain.SearchResult, error) {
	defer rows.Close()
	results := make([]domain.SearchResult, 0)
	for rows.Next() {
		var result domain.SearchResult
		if err := rows.Scan(&result.MeetingID, &result.CreatedAt, &result.Status, &result.Snippet, &result.Rank); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate search results: %w", err)
	}
	return results, nil
}

func (s *SearchStore) SearchMeetingFragments(ctx context.Context, ownerID, meetingID int64, query string, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT ts_headline('russian', t.text, websearch_to_tsquery('russian', $3), 'MaxWords=20,MinWords=10,MaxFragments=2')
		FROM transcriptions t
		JOIN meetings m ON m.id = t.meeting_id
		WHERE m.id = $1 AND m.owner_id = $2
			AND to_tsvector('russian', t.text) @@ websearch_to_tsquery('russian', $3)
		LIMIT $4`,
		meetingID,
		ownerID,
		query,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query meeting fragments: %w", err)
	}
	defer rows.Close()
	fragments := make([]string, 0)
	for rows.Next() {
		var fragment string
		if err := rows.Scan(&fragment); err != nil {
			return nil, fmt.Errorf("scan meeting fragment: %w", err)
		}
		fragments = append(fragments, fragment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate meeting fragments: %w", err)
	}
	return fragments, nil
}
