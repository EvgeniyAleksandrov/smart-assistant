//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestAuthSessionsAcrossDevices(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping PostgreSQL integration test in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := tcpostgres.Run(ctx,
		"postgres:16-alpine",
		tcpostgres.WithDatabase("assistant"),
		tcpostgres.WithUsername("assistant"),
		tcpostgres.WithPassword("test-password"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start PostgreSQL container: %v", err)
	}
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Errorf("terminate PostgreSQL container: %v", err)
		}
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("container connection string: %v", err)
	}
	if err := postgres.Migrate(dsn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 3, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	passwords, err := auth.NewArgon2id(auth.Argon2Params{MemoryKiB: 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32})
	if err != nil {
		t.Fatalf("NewArgon2id() error = %v", err)
	}
	store := postgres.NewAuthStore(pool)
	service := auth.NewService(store, passwords, auth.RandomTokenGenerator{}, time.Hour)

	registered, err := service.Register(ctx, "alice", "correct-horse")
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	secondDevice, err := service.Login(ctx, "alice", "correct-horse")
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if registered.Token == secondDevice.Token {
		t.Error("devices received identical session tokens")
	}
	for name, token := range map[string]string{"first device": registered.Token, "second device": secondDevice.Token} {
		session, err := service.Authenticate(ctx, token)
		if err != nil {
			t.Fatalf("Authenticate(%s) error = %v", name, err)
		}
		if session.UserID != registered.User.ID {
			t.Errorf("Authenticate(%s) user ID = %d, want %d", name, session.UserID, registered.User.ID)
		}
	}

	unknownLoginErr := loginError(ctx, service, "nobody", "correct-horse")
	wrongPasswordErr := loginError(ctx, service, "alice", "wrong-password")
	if !errors.Is(unknownLoginErr, domain.ErrInvalidCredentials) || !errors.Is(wrongPasswordErr, domain.ErrInvalidCredentials) {
		t.Errorf("login errors do not hide credential difference: %v, %v", unknownLoginErr, wrongPasswordErr)
	}
	if unknownLoginErr.Error() != wrongPasswordErr.Error() {
		t.Errorf("login error messages differ: %q and %q", unknownLoginErr, wrongPasswordErr)
	}

	if err := service.Logout(ctx, registered.Token); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if _, err := service.Authenticate(ctx, registered.Token); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Errorf("revoked session authentication error = %v, want ErrSessionNotFound", err)
	}
	if _, err := service.Authenticate(ctx, secondDevice.Token); err != nil {
		t.Errorf("second device was revoked with first: %v", err)
	}

	secondHash, err := auth.HashToken(secondDevice.Token)
	if err != nil {
		t.Fatalf("HashToken() error = %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE sessions SET expires_at = $1 WHERE token_hash = $2", time.Now().Add(-time.Minute), secondHash); err != nil {
		t.Fatalf("expire second session: %v", err)
	}
	if _, err := service.Authenticate(ctx, secondDevice.Token); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Errorf("expired session authentication error = %v, want ErrSessionNotFound", err)
	}
}

func loginError(ctx context.Context, service *auth.Service, login, password string) error {
	_, err := service.Login(ctx, login, password)
	return err
}
