package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type Store interface {
	RegistrationStore
	CredentialsByLogin(context.Context, string) (domain.User, domain.Credentials, error)
	CreateSession(context.Context, domain.Session) (domain.Session, error)
	SessionByTokenHash(context.Context, []byte) (domain.Session, error)
	RevokeSession(context.Context, []byte, time.Time) error
}

func (s *Service) Login(ctx context.Context, login, password string) (Result, error) {
	user, credentials, err := s.store.CredentialsByLogin(ctx, strings.TrimSpace(login))
	if err != nil {
		if errors.Is(err, domain.ErrInvalidCredentials) {
			logSessionRejected(ctx)
			return Result{}, domain.ErrInvalidCredentials
		}
		logAuthError(ctx, "find_credentials")
		return Result{}, fmt.Errorf("find credentials: %w", err)
	}
	if !s.passwords.Verify(password, credentials) {
		logSessionRejected(ctx)
		return Result{}, domain.ErrInvalidCredentials
	}
	token, err := s.tokens.Generate()
	if err != nil {
		return Result{}, err
	}
	now := s.now()
	session, err := s.store.CreateSession(ctx, domain.Session{
		UserID:    user.ID,
		TokenHash: token.Hash,
		ExpiresAt: now.Add(s.sessionTTL),
		CreatedAt: now,
	})
	if err != nil {
		logAuthError(ctx, "create_session")
		return Result{}, fmt.Errorf("create session: %w", err)
	}
	logging.FromContext(ctx).Info("session created",
		zap.String("component", "auth"),
		zap.Int64("user_id", user.ID),
		zap.Int64("session_id", session.ID),
		zap.Time("expires_at", session.ExpiresAt),
	)
	return Result{User: user, Token: token.Value, ExpiresAt: session.ExpiresAt}, nil
}

func (s *Service) Logout(ctx context.Context, token string) error {
	hash, err := HashToken(token)
	if err != nil {
		return domain.ErrSessionNotFound
	}
	if err := s.store.RevokeSession(ctx, hash, s.now()); err != nil {
		if !errors.Is(err, domain.ErrSessionNotFound) {
			logAuthError(ctx, "revoke_session")
		}
		return fmt.Errorf("revoke session: %w", err)
	}
	logging.FromContext(ctx).Info("session revoked", zap.String("component", "auth"))
	return nil
}

func (s *Service) Authenticate(ctx context.Context, token string) (domain.Session, error) {
	hash, err := HashToken(token)
	if err != nil {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	session, err := s.store.SessionByTokenHash(ctx, hash)
	if err != nil {
		if !errors.Is(err, domain.ErrSessionNotFound) {
			logAuthError(ctx, "find_session")
		}
		return domain.Session{}, fmt.Errorf("find session: %w", err)
	}
	now := s.now()
	if session.RevokedAt != nil || !now.Before(session.ExpiresAt) {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	return session, nil
}

func logSessionRejected(ctx context.Context) {
	logging.FromContext(ctx).Warn("session rejected",
		zap.String("component", "auth"),
		zap.String("reason_code", "invalid_credentials"),
	)
}
