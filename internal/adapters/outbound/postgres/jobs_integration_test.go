//go:build integration

package postgres_test

import (
	"context"
	"errors"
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

func TestDispatcherClaimHeartbeatAndReclaim(t *testing.T) {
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
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 4, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	var userID, uploadID, meetingID, jobID int64
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('worker-owner') RETURNING id").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'job-key', 'job.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID,
		make([]byte, 32),
		time.Now().Add(time.Hour),
	).Scan(&uploadID); err != nil {
		t.Fatalf("insert upload: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'job.wav', 'job.wav') RETURNING id",
		userID,
		uploadID,
	).Scan(&meetingID); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}
	if err := pool.QueryRow(ctx,
		"INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'queued', 'assembling') RETURNING id",
		meetingID,
	).Scan(&jobID); err != nil {
		t.Fatalf("insert job: %v", err)
	}

	var transientFailures int
	if err := pool.QueryRow(ctx, "SELECT transient_failures FROM processing_jobs WHERE id = $1", jobID).Scan(&transientFailures); err != nil {
		t.Fatalf("query default consecutive failures: %v", err)
	}
	if transientFailures != 0 {
		t.Errorf("default consecutive failures = %d, want 0", transientFailures)
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET transient_failures = -1 WHERE id = $1", jobID); err == nil {
		t.Error("negative consecutive failures was accepted")
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET transient_failures = 2 WHERE id = $1", jobID); err != nil {
		t.Fatalf("seed consecutive failures: %v", err)
	}

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { return now }
	store := postgres.NewJobStore(pool)
	first := processing.NewDispatcher(store, time.Minute, processing.WithClock(clock))
	second := processing.NewDispatcher(store, time.Minute, processing.WithClock(clock))
	type claimResult struct {
		worker string
		job    domain.ProcessingJob
		err    error
	}
	start := make(chan struct{})
	results := make(chan claimResult, 2)
	for _, worker := range []string{"worker-1", "worker-2"} {
		go func() {
			<-start
			job, err := first.Claim(ctx, worker)
			results <- claimResult{worker: worker, job: job, err: err}
		}()
	}
	close(start)
	var claimed claimResult
	var unavailable int
	for range 2 {
		result := <-results
		if result.err == nil {
			claimed = result
			continue
		}
		if !errors.Is(result.err, domain.ErrJobUnavailable) {
			t.Fatalf("Claim() error = %v", result.err)
		}
		unavailable++
	}
	if claimed.job.ID != jobID || unavailable != 1 {
		t.Fatalf("concurrent claims: claimed=%+v unavailable=%d", claimed, unavailable)
	}
	if claimed.job.ClaimID == nil || *claimed.job.ClaimID == "" {
		t.Fatalf("claim ID = %v, want generated UUID", claimed.job.ClaimID)
	}
	firstClaimID := *claimed.job.ClaimID
	if claimed.job.TransientFailures != 2 {
		t.Errorf("claim changed consecutive failures to %d, want 2", claimed.job.TransientFailures)
	}

	initialExpiry := now.Add(time.Minute)
	now = now.Add(30 * time.Second)
	renewed, err := first.Heartbeat(ctx, claimed.job)
	if err != nil {
		t.Fatalf("Heartbeat() error = %v", err)
	}
	if !renewed.LeaseExpiresAt.After(initialExpiry) {
		t.Errorf("lease was not extended: initial=%s renewed=%s", initialExpiry, renewed.LeaseExpiresAt)
	}
	now = initialExpiry
	if _, err := second.Claim(ctx, "other-worker"); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("Claim() before renewed expiry error = %v, want ErrJobUnavailable", err)
	}
	now = renewed.LeaseExpiresAt.Add(time.Second)
	reclaimed, err := second.Claim(ctx, claimed.worker)
	if err != nil {
		t.Fatalf("reclaim Claim() error = %v", err)
	}
	if reclaimed.ID != jobID || reclaimed.Attempt != 2 || reclaimed.LockedBy == nil || *reclaimed.LockedBy != claimed.worker {
		t.Errorf("reclaimed job = %+v", reclaimed)
	}
	if reclaimed.ClaimID == nil || *reclaimed.ClaimID == firstClaimID {
		t.Errorf("reclaimed claim ID = %v, want different from %q", reclaimed.ClaimID, firstClaimID)
	}
	if reclaimed.TransientFailures != 2 {
		t.Errorf("reclaim changed consecutive failures to %d, want 2", reclaimed.TransientFailures)
	}
	secondClaimID := *reclaimed.ClaimID
	currentLease := *reclaimed.LeaseExpiresAt
	if _, err := first.Heartbeat(ctx, claimed.job); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale Heartbeat() error = %v, want ErrJobUnavailable", err)
	}
	staleReason := "stale"
	if err := first.Release(ctx, claimed.job, domain.JobWaiting, claimed.job.Stage, nil, &staleReason, nil); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale Release() error = %v, want ErrJobUnavailable", err)
	}
	if err := first.Finish(ctx, claimed.job, domain.JobCompleted, domain.StageCompleted, nil, nil); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale Finish() error = %v, want ErrJobUnavailable", err)
	}
	if err := store.SaveNormalized(ctx, claimed.job, ports.AudioArtifact{Path: "/audio/stale-normalized.wav", Size: 4}, ports.MediaInfo{}); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale SaveNormalized() error = %v, want ErrJobUnavailable", err)
	}
	var normalizedCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM audio_assets WHERE meeting_id = $1 AND kind = 'normalized'", meetingID).Scan(&normalizedCount); err != nil {
		t.Fatalf("query stale normalized asset: %v", err)
	}
	if normalizedCount != 0 {
		t.Errorf("stale normalized assets = %d, want 0", normalizedCount)
	}
	var staleStatus domain.JobStatus
	var storedClaimID string
	var storedLease time.Time
	if err := pool.QueryRow(ctx,
		"SELECT status, claim_id::text, lease_expires_at FROM processing_jobs WHERE id = $1",
		jobID,
	).Scan(&staleStatus, &storedClaimID, &storedLease); err != nil {
		t.Fatalf("query current claim after stale operations: %v", err)
	}
	if staleStatus != domain.JobRunning || storedClaimID != secondClaimID || !storedLease.Equal(currentLease) {
		t.Errorf("stale operations changed current claim: status=%s claim_id=%q lease=%s", staleStatus, storedClaimID, storedLease)
	}
	nextAttempt := now.Add(time.Hour)
	reason := "transient"
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET reason = 'stale terminal reason' WHERE id = $1", jobID); err != nil {
		t.Fatalf("seed stale waiting reason: %v", err)
	}
	if err := second.Release(ctx, reclaimed, domain.JobWaiting, reclaimed.Stage, &nextAttempt, &reason, nil); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	var status domain.JobStatus
	var claimID, lockedBy *string
	var storedReason *string
	if err := pool.QueryRow(ctx, "SELECT status, claim_id, locked_by, transient_failures, reason FROM processing_jobs WHERE id = $1", jobID).Scan(&status, &claimID, &lockedBy, &transientFailures, &storedReason); err != nil {
		t.Fatalf("query released job: %v", err)
	}
	if status != domain.JobWaiting || claimID != nil || lockedBy != nil {
		t.Errorf("waiting job retains lease: status=%s claim_id=%v locked_by=%v", status, claimID, lockedBy)
	}
	if storedReason != nil {
		t.Errorf("waiting reason = %q, want NULL", *storedReason)
	}
	if transientFailures != 3 {
		t.Errorf("consecutive failures after temporary wait = %d, want 3", transientFailures)
	}

	now = nextAttempt
	reclaimed, err = second.Claim(ctx, "other-worker")
	if err != nil {
		t.Fatalf("claim after retry delay: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET reason = 'stale terminal reason' WHERE id = $1", jobID); err != nil {
		t.Fatalf("seed stale queued reason: %v", err)
	}
	if err := second.Release(ctx, reclaimed, domain.JobQueued, reclaimed.Stage, nil, nil, nil); err != nil {
		t.Fatalf("release to same-stage queue: %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT transient_failures, reason FROM processing_jobs WHERE id = $1", jobID).Scan(&transientFailures, &storedReason); err != nil {
		t.Fatalf("query same-stage queued job: %v", err)
	}
	if storedReason != nil {
		t.Errorf("queued reason = %q, want NULL", *storedReason)
	}
	if transientFailures != 3 {
		t.Errorf("same-stage queued transition changed failures to %d, want 3", transientFailures)
	}
	reclaimed, err = second.Claim(ctx, "other-worker")
	if err != nil {
		t.Fatalf("claim queued job: %v", err)
	}
	if err := store.SaveNormalized(ctx, reclaimed, ports.AudioArtifact{Path: "/audio/normalized.wav", Size: 4}, ports.MediaInfo{}); err != nil {
		t.Fatalf("SaveNormalized() error = %v", err)
	}
	if err := second.Release(ctx, reclaimed, domain.JobQueued, domain.StageTranscribing, nil, nil, nil); err != nil {
		t.Fatalf("release normalized job: %v", err)
	}
	var stage domain.JobStage
	if err := pool.QueryRow(ctx, "SELECT status, stage, locked_by, transient_failures FROM processing_jobs WHERE id = $1", jobID).Scan(&status, &stage, &lockedBy, &transientFailures); err != nil {
		t.Fatalf("query normalized job: %v", err)
	}
	if status != domain.JobQueued || stage != domain.StageTranscribing || lockedBy != nil || transientFailures != 0 {
		t.Errorf("normalized transition = %s/%s locked_by=%v failures=%d", status, stage, lockedBy, transientFailures)
	}
	reclaimed, err = second.Claim(ctx, "other-worker")
	if err != nil {
		t.Fatalf("claim normalized job: %v", err)
	}
	var normalizedPath string
	if err := pool.QueryRow(ctx, "SELECT path FROM audio_assets WHERE meeting_id = $1 AND kind = 'normalized'", meetingID).Scan(&normalizedPath); err != nil {
		t.Fatalf("query normalized checkpoint after reclaim: %v", err)
	}
	if normalizedPath != "/audio/normalized.wav" {
		t.Errorf("normalized checkpoint path = %q", normalizedPath)
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET transient_failures = 2 WHERE id = $1", jobID); err != nil {
		t.Fatalf("seed failures before transcription: %v", err)
	}
	if err := store.SaveTranscription(ctx, reclaimed, domain.Transcription{MeetingID: meetingID, Text: "text"}); err != nil {
		t.Fatalf("SaveTranscription() error = %v", err)
	}
	if err := second.Release(ctx, reclaimed, domain.JobQueued, domain.StageSummarizing, nil, nil, nil); err != nil {
		t.Fatalf("release transcribed job: %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT transient_failures FROM processing_jobs WHERE id = $1", jobID).Scan(&transientFailures); err != nil {
		t.Fatalf("query transcribed job: %v", err)
	}
	if transientFailures != 0 {
		t.Errorf("successful transcription did not reset failures: %d", transientFailures)
	}
	reclaimed, err = second.Claim(ctx, "other-worker")
	if err != nil {
		t.Fatalf("claim transcribed job: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET transient_failures = 2, reason_code = 'stale', reason = 'stale reason' WHERE id = $1", jobID); err != nil {
		t.Fatalf("seed failures before summary: %v", err)
	}
	if err := store.SaveSummary(ctx, reclaimed, domain.Summary{MeetingID: meetingID, Text: "summary"}); err != nil {
		t.Fatalf("SaveSummary() error = %v", err)
	}
	if err := store.SaveSummary(ctx, claimed.job, domain.Summary{MeetingID: meetingID, Text: "stale summary"}); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale SaveSummary() error = %v, want ErrJobUnavailable", err)
	}
	var storedSummary string
	if err := pool.QueryRow(ctx, "SELECT text FROM summaries WHERE meeting_id = $1", meetingID).Scan(&storedSummary); err != nil {
		t.Fatalf("query summary after stale save: %v", err)
	}
	if storedSummary != "summary" {
		t.Errorf("stale summary overwrote current result: %q", storedSummary)
	}
	if err := pool.QueryRow(ctx, "SELECT status, stage, locked_by FROM processing_jobs WHERE id = $1", jobID).Scan(&status, &stage, &lockedBy); err != nil {
		t.Fatalf("query saved summary job: %v", err)
	}
	if status != domain.JobRunning || stage != domain.StageSummarizing || lockedBy == nil {
		t.Errorf("SaveSummary changed job transition: %s/%s locked_by=%v", status, stage, lockedBy)
	}
	if err := second.Finish(ctx, reclaimed, domain.JobCompleted, domain.StageCompleted, nil, nil); err != nil {
		t.Fatalf("finish completed job: %v", err)
	}
	var storedReasonCode *string
	var storedNextAttempt, lockedAt, leaseExpiresAt, heartbeatAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT status, stage, reason_code, reason, next_attempt_at, claim_id, locked_by, locked_at, lease_expires_at, heartbeat_at, transient_failures
		FROM processing_jobs WHERE id = $1`,
		jobID,
	).Scan(&status, &stage, &storedReasonCode, &storedReason, &storedNextAttempt, &claimID, &lockedBy, &lockedAt, &leaseExpiresAt, &heartbeatAt, &transientFailures); err != nil {
		t.Fatalf("query completed job: %v", err)
	}
	if status != domain.JobCompleted || stage != domain.StageCompleted || storedReasonCode != nil || storedReason != nil || storedNextAttempt != nil {
		t.Errorf("completed diagnostics = %s/%s reason_code=%v reason=%v next=%v", status, stage, storedReasonCode, storedReason, storedNextAttempt)
	}
	if claimID != nil || lockedBy != nil || lockedAt != nil || leaseExpiresAt != nil || heartbeatAt != nil || transientFailures != 0 {
		t.Errorf("completed cleanup = claim_id=%v locked_by=%v locked_at=%v lease=%v heartbeat=%v failures=%d", claimID, lockedBy, lockedAt, leaseExpiresAt, heartbeatAt, transientFailures)
	}
	if err := store.SaveSummary(ctx, claimed.job, domain.Summary{MeetingID: meetingID, Text: "stale completed summary"}); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale SaveSummary() after completion error = %v, want ErrJobUnavailable", err)
	}
	if err := pool.QueryRow(ctx, "SELECT text FROM summaries WHERE meeting_id = $1", meetingID).Scan(&storedSummary); err != nil {
		t.Fatalf("query completed summary after stale save: %v", err)
	}
	if storedSummary != "summary" {
		t.Errorf("stale summary overwrote completed result: %q", storedSummary)
	}

	var failedClaimID string
	if err := pool.QueryRow(ctx,
		`UPDATE processing_jobs
		SET status = 'running', claim_id = gen_random_uuid(), locked_by = 'other-worker', lease_expires_at = now() + interval '1 minute'
		WHERE id = $1 RETURNING claim_id::text`,
		jobID,
	).Scan(&failedClaimID); err != nil {
		t.Fatalf("prepare failed-job candidate: %v", err)
	}
	failedJob := domain.ProcessingJob{ID: jobID, ClaimID: &failedClaimID}
	failureCode := "permanent"
	failureReason := "speech recognition failed"
	if err := second.Finish(ctx, failedJob, domain.JobFailed, domain.StageFailed, &failureCode, &failureReason); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT status, reason_code, reason FROM processing_jobs WHERE id = $1", jobID).Scan(&status, &reason, &storedReason); err != nil {
		t.Fatalf("query failed job: %v", err)
	}
	if status != domain.JobFailed || reason != failureCode || storedReason == nil || *storedReason != failureReason {
		t.Errorf("failed diagnostics: status=%s reason_code=%q reason=%v", status, reason, storedReason)
	}

	gate := processing.NewProviderGate(postgres.NewProviderStore(pool), clock)
	blockedUntil := now.Add(time.Hour)
	if err := gate.Block(ctx, ports.ProviderWhisperCPP, blockedUntil, "rate_limited"); err != nil {
		t.Fatalf("Block() error = %v", err)
	}
	speech := speechmock.New()
	if err := gate.Check(ctx, ports.ProviderWhisperCPP); err == nil {
		_, _ = speech.Transcribe(ctx, "audio.wav")
		t.Error("blocked provider was allowed")
	}
	if speech.Calls() != 0 {
		t.Errorf("blocked Speech calls = %d, want 0", speech.Calls())
	}
	if err := gate.Check(ctx, ports.ProviderKimiCode); err != nil {
		t.Errorf("independent LLM was blocked: %v", err)
	} else {
		llm := llmmock.New()
		if _, err := llm.Summarize(ctx, "transcript"); err != nil {
			t.Errorf("independent LLM failed: %v", err)
		}
		if llm.Calls() != 1 {
			t.Errorf("independent LLM calls = %d, want 1", llm.Calls())
		}
	}
	now = blockedUntil
	if err := gate.Check(ctx, ports.ProviderWhisperCPP); err != nil {
		t.Errorf("provider remains blocked at blocked_until: %v", err)
	}
}
