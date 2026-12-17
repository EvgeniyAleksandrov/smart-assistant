//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/migrations"
	"github.com/golang-migrate/migrate/v4"
	migratepostgres "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestMigrationsUpDownAndRepeatedUp(t *testing.T) {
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
	poolConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("ParseConfig() error = %v", err)
	}
	db := stdlib.OpenDB(*poolConfig)
	defer db.Close()
	source, err := iofs.New(migrations.Files, ".")
	if err != nil {
		t.Fatalf("open embedded migrations: %v", err)
	}
	driver, err := migratepostgres.WithInstance(db, &migratepostgres.Config{})
	if err != nil {
		t.Fatalf("create PostgreSQL migration driver: %v", err)
	}
	migrator, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if err != nil {
		t.Fatalf("create migrator: %v", err)
	}
	defer migrator.Close()

	if err := migrator.Migrate(1); err != nil {
		t.Fatalf("migrate initial schema: %v", err)
	}
	var jobID int64
	if err := db.QueryRowContext(ctx, `
		WITH owner AS (
			INSERT INTO users (login) VALUES ('migration-owner') RETURNING id
		), upload AS (
			INSERT INTO upload_sessions (
				owner_id, idempotency_key, file_name, file_size, part_size, part_count,
				checksum_sha256, status, expires_at
			)
			SELECT id, 'migration-key', 'meeting.wav', 4, 4, 1,
				decode(repeat('00', 32), 'hex'), 'completed', now() + interval '1 hour'
			FROM owner RETURNING id
		), meeting AS (
			INSERT INTO meetings (owner_id, upload_id, name, original_file_name)
			SELECT owner.id, upload.id, 'meeting.wav', 'meeting.wav'
			FROM owner, upload RETURNING id
		)
		INSERT INTO processing_jobs (meeting_id, status, stage, consecutive_failures)
		SELECT id, 'waiting', 'transcribing', 3 FROM meeting RETURNING id`,
	).Scan(&jobID); err != nil {
		t.Fatalf("seed legacy processing job: %v", err)
	}
	if err := migrator.Up(); err != nil {
		t.Fatalf("first Up() error = %v", err)
	}
	if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("repeated Up() error = %v", err)
	}
	var failureColumnExists bool
	if err := db.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'processing_jobs' AND column_name = 'consecutive_failures'
		)`,
	).Scan(&failureColumnExists); err != nil {
		t.Fatalf("query consecutive failures column: %v", err)
	}
	if !failureColumnExists {
		t.Error("consecutive_failures column does not exist after Up()")
	}
	var transientFailures, providerWaitFailures int
	if err := db.QueryRowContext(ctx,
		"SELECT transient_failures, provider_wait_failures FROM processing_jobs WHERE id = $1",
		jobID,
	).Scan(&transientFailures, &providerWaitFailures); err != nil {
		t.Fatalf("query migrated retry counters: %v", err)
	}
	if transientFailures != 3 || providerWaitFailures != 0 {
		t.Errorf("migrated retry counters = %d/%d, want 3/0", transientFailures, providerWaitFailures)
	}
	for _, text := range []string{"first", "updated"} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO transcription_parts (
				job_id, part_number, start_seconds, end_seconds, path, text, language, provider, model
			) VALUES ($1, 1, 0, 60, '/tmp/part-1.wav', $2, 'ru', 'whispercpp', 'small')
			ON CONFLICT (job_id, part_number) DO UPDATE SET
				text = EXCLUDED.text, language = EXCLUDED.language,
				provider = EXCLUDED.provider, model = EXCLUDED.model, updated_at = now()`,
			jobID,
			text,
		); err != nil {
			t.Fatalf("upsert transcription part %q: %v", text, err)
		}
	}
	var partCount int
	var partText string
	if err := db.QueryRowContext(ctx,
		"SELECT count(*), min(text) FROM transcription_parts WHERE job_id = $1 AND part_number = 1",
		jobID,
	).Scan(&partCount, &partText); err != nil {
		t.Fatalf("query transcription part: %v", err)
	}
	if partCount != 1 || partText != "updated" {
		t.Errorf("transcription parts = %d/%q, want 1/updated", partCount, partText)
	}
	var indexCount int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname IN ('transcriptions_fts_idx', 'summaries_fts_idx')").Scan(&indexCount); err != nil {
		t.Fatalf("query indexes: %v", err)
	}
	if indexCount != 2 {
		t.Errorf("FTS index count = %d, want 2", indexCount)
	}
	if err := migrator.Down(); err != nil {
		t.Fatalf("Down() error = %v", err)
	}
	var usersExist bool
	if err := db.QueryRowContext(ctx, "SELECT to_regclass('public.users') IS NOT NULL").Scan(&usersExist); err != nil {
		t.Fatalf("query users table: %v", err)
	}
	if usersExist {
		t.Error("users table exists after Down()")
	}
}
