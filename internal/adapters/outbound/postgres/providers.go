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

type ProviderStore struct {
	pool *pgxpool.Pool
}

func NewProviderStore(pool *pgxpool.Pool) *ProviderStore {
	return &ProviderStore{pool: pool}
}

func (s *ProviderStore) ProviderState(ctx context.Context, provider string) (domain.ProviderState, error) {
	var state domain.ProviderState
	err := s.pool.QueryRow(ctx,
		"SELECT provider, blocked_until, reason_code, updated_at FROM provider_states WHERE provider = $1",
		provider,
	).Scan(&state.Provider, &state.BlockedUntil, &state.ReasonCode, &state.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProviderState{Provider: provider}, nil
	}
	if err != nil {
		return domain.ProviderState{}, fmt.Errorf("query provider state: %w", err)
	}
	return state, nil
}

func (s *ProviderStore) BlockProvider(ctx context.Context, provider string, until time.Time, reason string, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO provider_states (provider, blocked_until, reason_code, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (provider) DO UPDATE SET blocked_until = EXCLUDED.blocked_until,
			reason_code = EXCLUDED.reason_code, updated_at = EXCLUDED.updated_at
			WHERE provider_states.blocked_until IS NULL
				OR provider_states.blocked_until <= EXCLUDED.updated_at
				OR EXCLUDED.blocked_until > provider_states.blocked_until`,
		provider,
		until,
		reason,
		now,
	)
	if err != nil {
		return fmt.Errorf("block provider: %w", err)
	}
	return nil
}

func (s *ProviderStore) ClearProvider(ctx context.Context, provider string, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO provider_states (provider, blocked_until, reason_code, updated_at)
		VALUES ($1, NULL, NULL, $2)
		ON CONFLICT (provider) DO UPDATE SET blocked_until = NULL, reason_code = NULL, updated_at = EXCLUDED.updated_at
			WHERE provider_states.blocked_until IS NULL
				OR provider_states.blocked_until <= EXCLUDED.updated_at`,
		provider,
		now,
	)
	if err != nil {
		return fmt.Errorf("clear provider state: %w", err)
	}
	return nil
}
