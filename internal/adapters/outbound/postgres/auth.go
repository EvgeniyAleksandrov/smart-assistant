package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AuthStore struct {
	pool *pgxpool.Pool
}

func NewAuthStore(pool *pgxpool.Pool) *AuthStore {
	return &AuthStore{pool: pool}
}

func (s *AuthStore) Register(ctx context.Context, registration auth.Registration) (domain.User, error) {
	var user domain.User
	err := WithTransaction(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			"INSERT INTO users (login) VALUES ($1) RETURNING id, login, created_at",
			registration.Login,
		).Scan(&user.ID, &user.Login, &user.CreatedAt); err != nil {
			return err
		}
		credentials := registration.Credentials
		if _, err := tx.Exec(ctx,
			`INSERT INTO user_credentials (
				user_id, password_hash, salt, argon2_memory_kib, argon2_iterations, argon2_parallelism
			) VALUES ($1, $2, $3, $4, $5, $6)`,
			user.ID,
			credentials.PasswordHash,
			credentials.Salt,
			credentials.Argon2MemoryKiB,
			credentials.Argon2Iterations,
			credentials.Argon2Parallelism,
		); err != nil {
			return err
		}
		session := registration.Session
		_, err := tx.Exec(ctx,
			"INSERT INTO sessions (user_id, token_hash, expires_at, created_at) VALUES ($1, $2, $3, $4)",
			user.ID,
			session.TokenHash,
			session.ExpiresAt,
			session.CreatedAt,
		)
		return err
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_login_key" {
			return domain.User{}, domain.ErrLoginTaken
		}
		return domain.User{}, fmt.Errorf("store registration: %w", err)
	}
	return user, nil
}
