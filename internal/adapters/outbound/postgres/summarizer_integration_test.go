//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestSummarizerMapReduceAndResume(t *testing.T) {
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
	var userID, uploadID, meetingID, jobID int64
	var claimID string
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('summary-owner') RETURNING id").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'summary-key', 'summary.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID,
		make([]byte, 32),
		time.Now().Add(time.Hour),
	).Scan(&uploadID); err != nil {
		t.Fatalf("insert upload: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'summary.wav', 'summary.wav') RETURNING id",
		userID,
		uploadID,
	).Scan(&meetingID); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO processing_jobs (meeting_id, status, stage, claim_id, locked_by, locked_at, lease_expires_at, heartbeat_at)
		VALUES ($1, 'running', 'summarizing', gen_random_uuid(), 'worker', now(), now() + interval '1 hour', now())
		RETURNING id, claim_id::text`,
		meetingID,
	).Scan(&jobID, &claimID); err != nil {
		t.Fatalf("insert job: %v", err)
	}

	store := postgres.NewJobStore(pool)
	claimed := domain.ProcessingJob{ID: jobID, MeetingID: meetingID, ClaimID: &claimID}
	stale := claimed
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET lease_expires_at = now() - interval '1 second' WHERE id = $1", jobID); err != nil {
		t.Fatalf("expire summary lease: %v", err)
	}
	dispatcher := processing.NewDispatcher(store, time.Minute)
	current, err := dispatcher.Claim(ctx, "worker")
	if err != nil {
		t.Fatalf("reclaim summary job: %v", err)
	}
	claimed = current
	stalePart := domain.SummaryPart{JobID: jobID, PartNumber: 1, Text: "stale", Provider: "stale", Model: "stale"}
	if err := store.SaveSummaryPart(ctx, stale, stalePart); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale SaveSummaryPart() error = %v, want ErrJobUnavailable", err)
	}
	var stalePartCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM summary_parts WHERE job_id = $1", jobID).Scan(&stalePartCount); err != nil {
		t.Fatal(err)
	}
	if stalePartCount != 0 {
		t.Errorf("stale summary parts = %d, want 0", stalePartCount)
	}
	failingLLM := llmmock.New(
		llmmock.Scenario{Result: ports.TextResult{Text: "коротко"}},
		llmmock.Scenario{Result: ports.TextResult{Text: "коротко"}},
		llmmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderTransient}},
	)
	failingSummarizer, err := processing.NewSummarizer(store, failingLLM, 60, 30)
	if err != nil {
		t.Fatalf("NewSummarizer() error = %v", err)
	}
	text := strings.Repeat("Предложение для суммаризации встречи. ", 8)
	if _, err := failingSummarizer.Summarize(ctx, claimed, text); err == nil {
		t.Fatal("Summarize() succeeded during mid-map provider failure")
	}
	if failingLLM.Calls() != 3 {
		t.Fatalf("calls before failure = %d, want 3", failingLLM.Calls())
	}
	llm := llmmock.New(llmmock.Scenario{Result: ports.TextResult{Text: "коротко"}})
	summarizer, err := processing.NewSummarizer(store, llm, 60, 30)
	if err != nil {
		t.Fatalf("NewSummarizer() error = %v", err)
	}
	summary, err := summarizer.Summarize(ctx, claimed, text)
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if summary.Text == "" || summary.Provider == "" || summary.Model == "" {
		t.Errorf("summary metadata is incomplete: %+v", summary)
	}
	calls := llm.Calls()
	var partCount, maxRound int
	if err := pool.QueryRow(ctx, "SELECT count(*), COALESCE(max(round), 0) FROM summary_parts WHERE job_id = $1", jobID).Scan(&partCount, &maxRound); err != nil {
		t.Fatalf("query summary parts: %v", err)
	}
	if maxRound < 2 {
		t.Errorf("reduce rounds = %d, want at least 2", maxRound)
	}
	if partCount != calls+2 {
		t.Errorf("summary parts = %d, want %d saved before failure plus %d recovery calls", partCount, 2, calls)
	}
	if calls >= partCount {
		t.Errorf("resume repeated ready notes: recovery calls=%d parts=%d", calls, partCount)
	}
	if _, err := summarizer.Summarize(ctx, claimed, text); err != nil {
		t.Fatalf("repeated Summarize() error = %v", err)
	}
	if llm.Calls() != calls {
		t.Errorf("resume repeated LLM calls: before=%d after=%d", calls, llm.Calls())
	}
	var repeatedCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM summary_parts WHERE job_id = $1", jobID).Scan(&repeatedCount); err != nil {
		t.Fatalf("count summary parts: %v", err)
	}
	if repeatedCount != partCount {
		t.Errorf("summary parts changed after resume: before=%d after=%d", partCount, repeatedCount)
	}
	var provider, model string
	if err := pool.QueryRow(ctx, "SELECT DISTINCT provider, model FROM summary_parts WHERE job_id = $1 LIMIT 1", jobID).Scan(&provider, &model); err != nil {
		t.Fatalf("query provider metadata: %v", err)
	}
	if provider == "" || model == "" {
		t.Errorf("provider/model not saved: %q/%q", provider, model)
	}
}
