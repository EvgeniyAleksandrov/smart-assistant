package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *AuthStore) CredentialsByLogin(ctx context.Context, login string) (domain.User, domain.Credentials, error) {
	var user domain.User
	var credentials domain.Credentials
	err := s.pool.QueryRow(ctx,
		`SELECT u.id, u.login, u.created_at, c.user_id, c.password_hash, c.salt,
			c.argon2_memory_kib, c.argon2_iterations, c.argon2_parallelism
		FROM users u
		JOIN user_credentials c ON c.user_id = u.id
		WHERE u.login = $1`,
		login,
	).Scan(
		&user.ID,
		&user.Login,
		&user.CreatedAt,
		&credentials.UserID,
		&credentials.PasswordHash,
		&credentials.Salt,
		&credentials.Argon2MemoryKiB,
		&credentials.Argon2Iterations,
		&credentials.Argon2Parallelism,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.Credentials{}, domain.ErrInvalidCredentials
	}
	if err != nil {
		return domain.User{}, domain.Credentials{}, fmt.Errorf("query credentials: %w", err)
	}
	return user, credentials, nil
}

func (s *AuthStore) CreateSession(ctx context.Context, session domain.Session) (domain.Session, error) {
	err := s.pool.QueryRow(ctx,
		"INSERT INTO sessions (user_id, token_hash, expires_at, created_at) VALUES ($1, $2, $3, $4) RETURNING id",
		session.UserID,
		session.TokenHash,
		session.ExpiresAt,
		session.CreatedAt,
	).Scan(&session.ID)
	if err != nil {
		return domain.Session{}, fmt.Errorf("insert session: %w", err)
	}
	return session, nil
}

func (s *AuthStore) SessionByTokenHash(ctx context.Context, hash []byte) (domain.Session, error) {
	var session domain.Session
	err := s.pool.QueryRow(ctx,
		"SELECT id, user_id, token_hash, expires_at, revoked_at, created_at FROM sessions WHERE token_hash = $1",
		hash,
	).Scan(&session.ID, &session.UserID, &session.TokenHash, &session.ExpiresAt, &session.RevokedAt, &session.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	if err != nil {
		return domain.Session{}, fmt.Errorf("query session: %w", err)
	}
	return session, nil
}

func (s *AuthStore) RevokeSession(ctx context.Context, hash []byte, revokedAt time.Time) error {
	result, err := s.pool.Exec(ctx,
		"UPDATE sessions SET revoked_at = $2 WHERE token_hash = $1 AND revoked_at IS NULL",
		hash,
		revokedAt,
	)
	if err != nil {
		return fmt.Errorf("update session revocation: %w", err)
	}
	if result.RowsAffected() == 0 {
		return domain.ErrSessionNotFound
	}
	return nil
}
