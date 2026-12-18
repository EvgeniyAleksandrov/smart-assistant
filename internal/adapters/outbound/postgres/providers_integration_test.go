//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestProviderStorePauseUpdateRules(t *testing.T) {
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
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 8, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	store := postgres.NewProviderStore(pool)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("shorter active pause preserves longer pause and reason", func(t *testing.T) {
		provider := "shorter-active"
		blockedUntil := now.Add(time.Minute)
		if err := store.BlockProvider(ctx, provider, blockedUntil, "rate_limited", now); err != nil {
			t.Fatal(err)
		}
		if err := store.BlockProvider(ctx, provider, now.Add(time.Second), "unavailable", now); err != nil {
			t.Fatal(err)
		}
		assertProviderPause(t, store, ctx, provider, blockedUntil, "rate_limited")
	})

	t.Run("clear preserves active pause and reason", func(t *testing.T) {
		provider := "clear-active"
		blockedUntil := now.Add(time.Minute)
		if err := store.BlockProvider(ctx, provider, blockedUntil, "rate_limited", now); err != nil {
			t.Fatal(err)
		}
		if err := store.ClearProvider(ctx, provider, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		assertProviderPause(t, store, ctx, provider, blockedUntil, "rate_limited")
	})

	t.Run("new block replaces expired pause", func(t *testing.T) {
		provider := "replace-expired"
		if err := store.BlockProvider(ctx, provider, now.Add(-time.Minute), "unavailable", now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		blockedUntil := now.Add(time.Minute)
		if err := store.BlockProvider(ctx, provider, blockedUntil, "rate_limited", now); err != nil {
			t.Fatal(err)
		}
		assertProviderPause(t, store, ctx, provider, blockedUntil, "rate_limited")
	})

	t.Run("clear removes expired pause", func(t *testing.T) {
		provider := "clear-expired"
		if err := store.BlockProvider(ctx, provider, now.Add(-time.Minute), "rate_limited", now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := store.ClearProvider(ctx, provider, now); err != nil {
			t.Fatal(err)
		}
		state, err := store.ProviderState(ctx, provider)
		if err != nil {
			t.Fatal(err)
		}
		if state.BlockedUntil != nil || state.ReasonCode != nil {
			t.Errorf("state after clear = %+v, want no pause", state)
		}
	})

	t.Run("concurrent updates preserve longest active pause", func(t *testing.T) {
		const attempts = 20
		for index := range attempts {
			provider := fmt.Sprintf("concurrent-%d", index)
			blockedUntil := now.Add(time.Minute)
			start := make(chan struct{})
			errs := make(chan error, 3)
			operations := []func() error{
				func() error {
					return store.BlockProvider(ctx, provider, blockedUntil, "rate_limited", now)
				},
				func() error {
					return store.BlockProvider(ctx, provider, now.Add(time.Second), "unavailable", now)
				},
				func() error {
					return store.ClearProvider(ctx, provider, now)
				},
			}
			var wg sync.WaitGroup
			for _, operation := range operations {
				wg.Add(1)
				go func(operation func() error) {
					defer wg.Done()
					<-start
					errs <- operation()
				}(operation)
			}
			close(start)
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatalf("concurrent update %d: %v", index, err)
				}
			}
			assertProviderPause(t, store, ctx, provider, blockedUntil, "rate_limited")
		}
	})
}

func assertProviderPause(t *testing.T, store *postgres.ProviderStore, ctx context.Context, provider string, blockedUntil time.Time, reason string) {
	t.Helper()
	state, err := store.ProviderState(ctx, provider)
	if err != nil {
		t.Fatal(err)
	}
	if state.BlockedUntil == nil || !state.BlockedUntil.Equal(blockedUntil) {
		t.Errorf("blocked until = %v, want %v", state.BlockedUntil, blockedUntil)
	}
	if state.ReasonCode == nil || *state.ReasonCode != reason {
		t.Errorf("reason code = %v, want %s", state.ReasonCode, reason)
	}
}

func TestProviderSharedPauseSurvivesConcurrentChatSuccess(t *testing.T) {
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
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('provider-race-owner') RETURNING id").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'provider-race-key', 'provider-race.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID,
		make([]byte, 32),
		time.Now().Add(time.Hour),
	).Scan(&uploadID); err != nil {
		t.Fatalf("insert upload: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'provider-race.wav', 'provider-race.wav') RETURNING id",
		userID,
		uploadID,
	).Scan(&meetingID); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'running', 'summarizing') RETURNING id",
		meetingID,
	).Scan(&jobID); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, 'transcript', 'ru', 'mock', 'mock')",
		meetingID,
	); err != nil {
		t.Fatalf("insert transcription: %v", err)
	}

	llm := &providerRaceLLM{answerStarted: make(chan struct{}), finishAnswer: make(chan struct{})}
	defer func() {
		select {
		case <-llm.finishAnswer:
		default:
			close(llm.finishAnswer)
		}
	}()
	providerStore := postgres.NewProviderStore(pool)
	gate := processing.NewProviderGate(providerStore, time.Now, processing.WithProviderLimit(ports.ProviderKimiCode, 2))
	jobStore := postgres.NewJobStore(pool)
	summarizer, err := processing.NewSummarizer(jobStore, llm, 100, 100,
		processing.WithSummarizerProviderGate(ports.ProviderKimiCode, gate),
	)
	if err != nil {
		t.Fatalf("NewSummarizer() error = %v", err)
	}
	pipeline := processing.NewPipeline(jobStore, pipelineAssemblyStub{}, mediaStub{}, speechmock.New(), llm, time.Second,
		processing.WithProviderGate(gate),
		processing.WithProviderNames(ports.ProviderWhisperCPP, ports.ProviderKimiCode),
		processing.WithJobSummarizer(summarizer),
		processing.WithExternalTimeout(time.Minute),
	)
	chatStore := memorychat.New()
	chatService, err := chat.NewService(chatStore, providerChatContext{}, llm, time.Minute,
		chat.WithProviderGate(ports.ProviderKimiCode, gate),
	)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	request, err := chatService.Submit(ctx, userID, meetingID, "question")
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- chatService.RunWorkers(workerCtx, 1, time.Millisecond)
	}()
	select {
	case <-llm.answerStarted:
	case <-ctx.Done():
		t.Fatal("chat call did not start")
	}

	result := pipeline.Process(ctx, domain.ProcessingJob{ID: jobID, MeetingID: meetingID, Stage: domain.StageSummarizing})
	if result.Status != domain.JobWaiting || result.NextAttemptAt == nil {
		t.Fatalf("summary result = %+v, want waiting with next attempt", result)
	}
	blocked, err := providerStore.ProviderState(ctx, ports.ProviderKimiCode)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.BlockedUntil == nil || !blocked.BlockedUntil.Equal(*result.NextAttemptAt) {
		t.Fatalf("blocked until = %v, want %v", blocked.BlockedUntil, *result.NextAttemptAt)
	}
	close(llm.finishAnswer)

	deadline := time.Now().Add(5 * time.Second)
	var completed domain.ChatRequest
	for {
		completed, err = chatStore.Get(ctx, userID, request.ID)
		if err != nil {
			t.Fatal(err)
		}
		if completed.Status == domain.ChatCompleted {
			break
		}
		if completed.Status == domain.ChatFailed || time.Now().After(deadline) {
			t.Fatalf("chat request did not complete: %+v", completed)
		}
		time.Sleep(time.Millisecond)
	}
	stopWorker()
	if err := <-workerDone; err != nil {
		t.Fatalf("RunWorkers() error = %v", err)
	}
	if completed.Answer != "saved answer" {
		t.Errorf("chat answer = %q, want saved answer", completed.Answer)
	}
	afterSuccess, err := providerStore.ProviderState(ctx, ports.ProviderKimiCode)
	if err != nil {
		t.Fatal(err)
	}
	if afterSuccess.BlockedUntil == nil || !afterSuccess.BlockedUntil.Equal(*blocked.BlockedUntil) {
		t.Errorf("blocked until after chat success = %v, want %v", afterSuccess.BlockedUntil, *blocked.BlockedUntil)
	}
	if afterSuccess.ReasonCode == nil || *afterSuccess.ReasonCode != string(ports.ProviderRateLimited) {
		t.Errorf("reason after chat success = %v, want rate_limited", afterSuccess.ReasonCode)
	}
	release, err := gate.Acquire(ctx, ports.ProviderKimiCode)
	if err == nil {
		release()
		t.Fatal("new Kimi call acquired a slot during shared pause")
	}
	var providerErr *ports.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != ports.ProviderRateLimited {
		t.Errorf("new Kimi call error = %v, want rate_limited", err)
	}
}

type providerRaceLLM struct {
	answerStarted chan struct{}
	finishAnswer  chan struct{}
}

func (l *providerRaceLLM) Answer(ctx context.Context, _, _ string) (string, error) {
	close(l.answerStarted)
	select {
	case <-l.finishAnswer:
		return "saved answer", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (l *providerRaceLLM) Summarize(context.Context, string) (ports.TextResult, error) {
	return ports.TextResult{}, &ports.ProviderError{
		Kind:       ports.ProviderRateLimited,
		Provider:   ports.ProviderKimiCode,
		RetryAfter: time.Minute,
	}
}

type providerChatContext struct{}

func (providerChatContext) BuildContext(context.Context, int64, int64, string) (string, error) {
	return "context", nil
}
