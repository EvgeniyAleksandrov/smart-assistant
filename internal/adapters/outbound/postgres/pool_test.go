//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestPoolAndTransactions(t *testing.T) {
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
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{
		MaxConns:        3,
		MinConns:        1,
		MaxConnLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	if pool.Config().MaxConns != 3 || pool.Config().MinConns != 1 || pool.Config().MaxConnLifetime != time.Minute {
		t.Errorf("pool settings were not applied: max=%d min=%d lifetime=%s", pool.Config().MaxConns, pool.Config().MinConns, pool.Config().MaxConnLifetime)
	}
	if err := postgres.Migrate(dsn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	t.Run("commit", func(t *testing.T) {
		err := postgres.WithTransaction(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO users (login) VALUES ('committed')")
			return err
		})
		if err != nil {
			t.Fatalf("WithTransaction() error = %v", err)
		}
		assertUserCount(ctx, t, pool, "committed", 1)
	})

	t.Run("rollback", func(t *testing.T) {
		expectedErr := errors.New("abort")
		err := postgres.WithTransaction(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "INSERT INTO users (login) VALUES ('rolled-back')"); err != nil {
				return err
			}
			return expectedErr
		})
		if !errors.Is(err, expectedErr) {
			t.Fatalf("WithTransaction() error = %v, want %v", err, expectedErr)
		}
		assertUserCount(ctx, t, pool, "rolled-back", 0)
	})

	t.Run("context cancellation", func(t *testing.T) {
		transactionCtx, cancelTransaction := context.WithCancel(ctx)
		err := postgres.WithTransaction(transactionCtx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(transactionCtx, "INSERT INTO users (login) VALUES ('canceled')"); err != nil {
				return err
			}
			cancelTransaction()
			return transactionCtx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("WithTransaction() error = %v, want context.Canceled", err)
		}
		assertUserCount(ctx, t, pool, "canceled", 0)
	})
}

func assertUserCount(ctx context.Context, t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, login string, want int) {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM users WHERE login = $1", login).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != want {
		t.Errorf("user count for %q = %d, want %d", login, count, want)
	}
}
