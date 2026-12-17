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

type Registration struct {
	Login       string
	Credentials domain.Credentials
	Session     domain.Session
}

type RegistrationStore interface {
	Register(context.Context, Registration) (domain.User, error)
}

type Result struct {
	User      domain.User
	Token     string
	ExpiresAt time.Time
}

type Service struct {
	store      Store
	passwords  *Argon2id
	tokens     TokenGenerator
	sessionTTL time.Duration
	now        func() time.Time
}

func NewService(store Store, passwords *Argon2id, tokens TokenGenerator, sessionTTL time.Duration) *Service {
	return &Service{
		store:      store,
		passwords:  passwords,
		tokens:     tokens,
		sessionTTL: sessionTTL,
		now:        time.Now,
	}
}

func (s *Service) Register(ctx context.Context, login, password string) (Result, error) {
	login = strings.TrimSpace(login)
	if len(login) < 3 || len(login) > 64 {
		return Result{}, fmt.Errorf("login must contain between 3 and 64 characters")
	}
	if len(password) < 8 || len(password) > 128 {
		return Result{}, fmt.Errorf("password must contain between 8 and 128 characters")
	}
	credentials, err := s.passwords.Hash(password)
	if err != nil {
		return Result{}, err
	}
	token, err := s.tokens.Generate()
	if err != nil {
		return Result{}, err
	}
	now := s.now()
	user, err := s.store.Register(ctx, Registration{
		Login:       login,
		Credentials: credentials,
		Session: domain.Session{
			TokenHash: token.Hash,
			ExpiresAt: now.Add(s.sessionTTL),
			CreatedAt: now,
		},
	})
	if err != nil {
		if errors.Is(err, domain.ErrLoginTaken) {
			logging.FromContext(ctx).Warn("registration rejected",
				zap.String("component", "auth"),
				zap.String("reason_code", "login_taken"),
			)
		} else {
			logAuthError(ctx, "register")
		}
		return Result{}, fmt.Errorf("register user: %w", err)
	}
	logging.FromContext(ctx).Info("user registered",
		zap.String("component", "auth"),
		zap.Int64("user_id", user.ID),
		zap.Time("expires_at", now.Add(s.sessionTTL)),
	)
	return Result{User: user, Token: token.Value, ExpiresAt: now.Add(s.sessionTTL)}, nil
}

func logAuthError(ctx context.Context, operation string) {
	logging.FromContext(ctx).Error("auth storage failed",
		zap.String("component", "auth"),
		zap.String("operation", operation),
		zap.String("reason_code", "storage_failed"),
	)
}
