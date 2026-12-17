//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// BenchmarkSearch uses Docker Desktop and a Testcontainers PostgreSQL 16 instance
// with 100 meetings containing Russian transcripts. Run with:
// go test -bench=Search -benchmem ./internal/adapters/outbound/postgres
func BenchmarkSearch(b *testing.B) {
	if testing.Short() {
		b.Skip("skipping PostgreSQL benchmark in short mode")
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
		b.Fatalf("start PostgreSQL container: %v", err)
	}
	b.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			b.Errorf("terminate PostgreSQL container: %v", err)
		}
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		b.Fatalf("container connection string: %v", err)
	}
	if err := postgres.Migrate(dsn); err != nil {
		b.Fatalf("Migrate() error = %v", err)
	}
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 4, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		b.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	var ownerID int64
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('search-benchmark') RETURNING id").Scan(&ownerID); err != nil {
		b.Fatalf("insert owner: %v", err)
	}
	if err := postgres.WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		for index := range 100 {
			var uploadID, meetingID int64
			if err := tx.QueryRow(ctx,
				`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
				VALUES ($1, $2, 'benchmark.wav', 4, 4, 1, $3, 'completed', $4) RETURNING id`,
				ownerID,
				fmt.Sprintf("benchmark-%d", index),
				make([]byte, 32),
				time.Now().Add(time.Hour),
			).Scan(&uploadID); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx,
				"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'benchmark.wav', 'benchmark.wav') RETURNING id",
				ownerID,
				uploadID,
			).Scan(&meetingID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'completed', 'completed')", meetingID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, $2, 'ru', 'mock', 'model')",
				meetingID,
				fmt.Sprintf("Встреча %d: обсуждение договорённостей, сроков и решений команды.", index),
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("insert benchmark data: %v", err)
	}
	service := meetings.NewSearchService(postgres.NewSearchStore(pool))
	b.Run("FTS", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := service.Search(ctx, ownerID, "договорённостей", 20); err != nil {
				b.Fatalf("Search() error = %v", err)
			}
		}
	})
	b.Run("Substring", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := service.Search(ctx, ownerID, "говорённост", 20); err != nil {
				b.Fatalf("Search() error = %v", err)
			}
		}
	})
}
