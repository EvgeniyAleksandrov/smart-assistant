//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestProviderRecoveryWithoutManualRetry(t *testing.T) {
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
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 5, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	var userID, uploadID, meetingID, jobID int64
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('recovery-owner') RETURNING id").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'recovery-key', 'recovery.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID,
		make([]byte, 32),
		time.Now().Add(time.Hour),
	).Scan(&uploadID); err != nil {
		t.Fatalf("insert upload: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'recovery.wav', 'recovery.wav') RETURNING id",
		userID,
		uploadID,
	).Scan(&meetingID); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'queued', 'transcribing') RETURNING id",
		meetingID,
	).Scan(&jobID); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO audio_assets (meeting_id, kind, path, size) VALUES ($1, 'normalized', '/tmp/recovery-normalized.wav', 100)",
		meetingID,
	); err != nil {
		t.Fatalf("insert normalized asset: %v", err)
	}
	var otherUploadID, otherMeetingID, otherJobID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'other-key', 'other.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID,
		make([]byte, 32),
		time.Now().Add(time.Hour),
	).Scan(&otherUploadID); err != nil {
		t.Fatalf("insert other upload: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'other.wav', 'other.wav') RETURNING id",
		userID,
		otherUploadID,
	).Scan(&otherMeetingID); err != nil {
		t.Fatalf("insert other meeting: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO processing_jobs (meeting_id, status, stage, created_at, updated_at)
		VALUES ($1, 'queued', 'summarizing', $2, $2) RETURNING id`,
		otherMeetingID,
		time.Now().Add(time.Second),
	).Scan(&otherJobID); err != nil {
		t.Fatalf("insert other job: %v", err)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, 'other transcript', 'ru', 'mock', 'mock')",
		otherMeetingID,
	); err != nil {
		t.Fatalf("insert other transcription: %v", err)
	}

	speech := speechmock.New(
		speechmock.Scenario{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: 250 * time.Millisecond}},
		speechmock.Scenario{Result: ports.TextResult{Text: "recovered transcript", Language: "ru"}},
	)
	llm := llmmock.New(llmmock.Scenario{Result: ports.TextResult{Text: "recovered summary"}})
	jobStore := postgres.NewJobStore(pool)
	gate := processing.NewProviderGate(postgres.NewProviderStore(pool), time.Now, processing.WithProviderConcurrency(1))
	pipeline := processing.NewPipeline(jobStore, pipelineAssemblyStub{}, mediaStub{}, speech, llm, 10*time.Millisecond, processing.WithProviderGate(gate), processing.WithProviderNames(ports.ProviderWhisperCPP, ports.ProviderKimiCode))
	dispatcher := processing.NewDispatcher(jobStore, time.Second)
	worker, err := processing.NewWorkerPool(dispatcher, pipeline, 1, 5*time.Millisecond, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("NewWorkerPool() error = %v", err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		worker.Run(workerCtx)
	}()

	waitingSeen := false
	otherCompletedDuringBackoff := false
	var scheduledRetry time.Time
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status domain.JobStatus
		var stage domain.JobStage
		var reasonCode *string
		var nextAttemptAt *time.Time
		var lockedBy *string
		if err := pool.QueryRow(ctx,
			"SELECT status, stage, reason_code, next_attempt_at, locked_by FROM processing_jobs WHERE id = $1",
			jobID,
		).Scan(&status, &stage, &reasonCode, &nextAttemptAt, &lockedBy); err != nil {
			t.Fatalf("query job: %v", err)
		}
		var otherStatus domain.JobStatus
		if err := pool.QueryRow(ctx, "SELECT status FROM processing_jobs WHERE id = $1", otherJobID).Scan(&otherStatus); err != nil {
			t.Fatalf("query other job: %v", err)
		}
		if status == domain.JobWaiting {
			waitingSeen = true
			if reasonCode == nil || nextAttemptAt == nil || lockedBy != nil {
				t.Errorf("waiting diagnostics are incomplete: reason=%v next=%v locked=%v", reasonCode, nextAttemptAt, lockedBy)
			}
			if nextAttemptAt != nil && scheduledRetry.IsZero() {
				scheduledRetry = *nextAttemptAt
			}
			if speech.Calls() != 1 {
				t.Errorf("provider called while blocked: calls=%d", speech.Calls())
			}
			var blockedUntil *time.Time
			if err := pool.QueryRow(ctx, "SELECT blocked_until FROM provider_states WHERE provider = 'whispercpp'").Scan(&blockedUntil); err != nil {
				t.Fatalf("query provider gate: %v", err)
			}
			if blockedUntil == nil {
				t.Error("provider gate was not preserved during backoff")
			}
			otherCompletedDuringBackoff = otherCompletedDuringBackoff || otherStatus == domain.JobCompleted
		}
		if status == domain.JobCompleted {
			break
		}
		if status == domain.JobFailed || time.Now().After(deadline) {
			t.Fatalf("job did not recover: status=%s stage=%s reason=%v", status, stage, reasonCode)
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopWorker()
	<-workerDone
	if !waitingSeen {
		t.Error("waiting state with diagnostics was not observed")
	}
	if !otherCompletedDuringBackoff {
		t.Error("worker did not complete the independent job during backoff")
	}
	if speech.Calls() != 2 || llm.Calls() != 2 {
		t.Errorf("unexpected provider calls: speech=%d llm=%d", speech.Calls(), llm.Calls())
	}
	var transcript, summary string
	var transcriptionCreatedAt time.Time
	if err := pool.QueryRow(ctx, "SELECT text, created_at FROM transcriptions WHERE meeting_id = $1", meetingID).Scan(&transcript, &transcriptionCreatedAt); err != nil {
		t.Fatalf("query transcript: %v", err)
	}
	if scheduledRetry.IsZero() || transcriptionCreatedAt.Before(scheduledRetry) {
		t.Errorf("retry started before next_attempt_at: scheduled=%s transcription=%s", scheduledRetry, transcriptionCreatedAt)
	}
	if err := pool.QueryRow(ctx, "SELECT text FROM summaries WHERE meeting_id = $1", meetingID).Scan(&summary); err != nil {
		t.Fatalf("query summary: %v", err)
	}
	if transcript != "recovered transcript" || summary != "recovered summary" {
		t.Errorf("unexpected results: transcript=%q summary=%q", transcript, summary)
	}
}

type pipelineAssemblyStub struct{}

func (pipelineAssemblyStub) ProcessAssembly(context.Context, domain.ProcessingJob, domain.CompletionResult) error {
	return nil
}

func (pipelineAssemblyStub) DeleteNormalized(context.Context, domain.PipelineState) error {
	return nil
}

type mediaStub struct{}

func (mediaStub) Probe(context.Context, string) (ports.MediaInfo, error) {
	return ports.MediaInfo{}, nil
}

func (mediaStub) Normalize(context.Context, string, string) (ports.MediaInfo, error) {
	return ports.MediaInfo{}, nil
}
