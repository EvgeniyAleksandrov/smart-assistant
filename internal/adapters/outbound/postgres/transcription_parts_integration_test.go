//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestTranscriptionPartsResumeAndAtomicCompletion(t *testing.T) {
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
		t.Fatal(err)
	}
	if err := postgres.Migrate(dsn); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 4, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var jobID, meetingID int64
	var claimID string
	if err := pool.QueryRow(ctx, `
		WITH owner AS (INSERT INTO users (login) VALUES ('parts-owner') RETURNING id),
		upload AS (
			INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
			SELECT id, 'parts-key', 'meeting.wav', 4, 4, 1, decode(repeat('00', 32), 'hex'), 'completed', now() + interval '1 hour'
			FROM owner RETURNING id
		), meeting AS (
			INSERT INTO meetings (owner_id, upload_id, name, original_file_name)
			SELECT owner.id, upload.id, 'meeting.wav', 'meeting.wav' FROM owner, upload RETURNING id
		), job AS (
			INSERT INTO processing_jobs (meeting_id, status, stage, transient_failures, provider_wait_failures, claim_id, locked_by, locked_at, lease_expires_at, heartbeat_at)
			SELECT id, 'running', 'transcribing', 3, 2, gen_random_uuid(), 'worker', now(), now() + interval '1 hour', now() FROM meeting RETURNING id, meeting_id, claim_id::text
		) SELECT id, meeting_id, claim_id FROM job`,
	).Scan(&jobID, &meetingID, &claimID); err != nil {
		t.Fatal(err)
	}
	store := postgres.NewJobStore(pool)
	claimed := domain.ProcessingJob{ID: jobID, MeetingID: meetingID, ClaimID: &claimID}
	parts := []domain.TranscriptionPart{
		{JobID: jobID, PartNumber: 2, StartSeconds: 60, EndSeconds: 120, Path: "/tmp/part-2.wav"},
		{JobID: jobID, PartNumber: 1, StartSeconds: 0, EndSeconds: 60, Path: "/tmp/part-1.wav"},
		{JobID: jobID, PartNumber: 3, StartSeconds: 120, EndSeconds: 180, Path: "/tmp/part-3.wav"},
	}
	stale := claimed
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET lease_expires_at = now() - interval '1 second' WHERE id = $1", jobID); err != nil {
		t.Fatalf("expire transcription lease: %v", err)
	}
	dispatcher := processing.NewDispatcher(store, time.Minute)
	current, err := dispatcher.Claim(ctx, "worker")
	if err != nil {
		t.Fatalf("reclaim transcription job: %v", err)
	}
	claimed = current
	if err := store.RegisterTranscriptionParts(ctx, stale, parts); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale RegisterTranscriptionParts() error = %v, want ErrJobUnavailable", err)
	}
	staleText := "stale"
	stalePart := parts[0]
	stalePart.Text = &staleText
	stalePart.Language = "ru"
	stalePart.Provider = "stale"
	stalePart.Model = "stale"
	if err := store.SaveTranscriptionPart(ctx, stale, stalePart); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale SaveTranscriptionPart() error = %v, want ErrJobUnavailable", err)
	}
	if err := store.CompleteTranscription(ctx, stale); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale CompleteTranscription() error = %v, want ErrJobUnavailable", err)
	}
	if err := store.SaveTranscription(ctx, stale, domain.Transcription{MeetingID: meetingID, Text: staleText}); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Errorf("stale SaveTranscription() error = %v, want ErrJobUnavailable", err)
	}
	var stalePartCount, staleTranscriptionCount, transientFailures, providerWaitFailures int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM transcription_parts WHERE job_id = $1", jobID).Scan(&stalePartCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM transcriptions WHERE meeting_id = $1", meetingID).Scan(&staleTranscriptionCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT transient_failures, provider_wait_failures FROM processing_jobs WHERE id = $1", jobID).Scan(&transientFailures, &providerWaitFailures); err != nil {
		t.Fatal(err)
	}
	if stalePartCount != 0 || staleTranscriptionCount != 0 || transientFailures != 3 || providerWaitFailures != 2 {
		t.Errorf("stale transcription writes: parts=%d texts=%d failures=%d/%d", stalePartCount, staleTranscriptionCount, transientFailures, providerWaitFailures)
	}
	if err := store.RegisterTranscriptionParts(ctx, claimed, parts); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteTranscription(ctx, claimed); err == nil {
		t.Fatal("CompleteTranscription() succeeded with pending parts")
	}
	var transcriptionCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM transcriptions WHERE meeting_id = $1", meetingID).Scan(&transcriptionCount); err != nil {
		t.Fatal(err)
	}
	if transcriptionCount != 0 {
		t.Fatal("partial transcription became visible")
	}
	loaded, err := store.TranscriptionParts(ctx, jobID)
	if err != nil || len(loaded) != 3 || loaded[0].PartNumber != 1 || loaded[0].Text != nil {
		t.Fatalf("registered parts = %+v, %v", loaded, err)
	}
	texts := []string{"first", "", "third"}
	for index := range loaded {
		loaded[index].Text = &texts[index]
		loaded[index].Language = "ru"
		loaded[index].Provider = "whispercpp"
		loaded[index].Model = "small"
		if err := store.SaveTranscriptionPart(ctx, claimed, loaded[index]); err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			if err := store.SaveTranscriptionPart(ctx, claimed, loaded[index]); err != nil {
				t.Fatalf("idempotent part save: %v", err)
			}
		}
	}
	if err := pool.QueryRow(ctx, "SELECT transient_failures, provider_wait_failures FROM processing_jobs WHERE id = $1", jobID).Scan(&transientFailures, &providerWaitFailures); err != nil {
		t.Fatal(err)
	}
	if transientFailures != 0 || providerWaitFailures != 0 {
		t.Errorf("retry counters = %d/%d, want reset", transientFailures, providerWaitFailures)
	}
	if err := store.CompleteTranscription(ctx, claimed); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteTranscription(ctx, claimed); err != nil {
		t.Fatalf("repeated completion: %v", err)
	}
	var text, language, provider, model string
	if err := pool.QueryRow(ctx, "SELECT text, language, provider, model FROM transcriptions WHERE meeting_id = $1", meetingID).Scan(&text, &language, &provider, &model); err != nil {
		t.Fatal(err)
	}
	if text != "first\n\nthird" || language != "ru" || provider != "whispercpp" || model != "small" {
		t.Errorf("completed transcription = %q/%s/%s/%s", text, language, provider, model)
	}
	var status domain.JobStatus
	var stage domain.JobStage
	var lockedBy *string
	if err := pool.QueryRow(ctx, "SELECT status, stage, locked_by FROM processing_jobs WHERE id = $1", jobID).Scan(&status, &stage, &lockedBy); err != nil {
		t.Fatal(err)
	}
	if status != domain.JobRunning || stage != domain.StageTranscribing || lockedBy == nil || *lockedBy != "worker" {
		t.Errorf("CompleteTranscription changed job transition: %s/%s locked_by=%v", status, stage, lockedBy)
	}
	if err := store.Release(ctx, claimed, domain.JobQueued, domain.StageSummarizing, nil, nil, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	var lockedAt, leaseExpiresAt, heartbeatAt *time.Time
	if err := pool.QueryRow(ctx,
		"SELECT status, stage, locked_by, locked_at, lease_expires_at, heartbeat_at FROM processing_jobs WHERE id = $1",
		jobID,
	).Scan(&status, &stage, &lockedBy, &lockedAt, &leaseExpiresAt, &heartbeatAt); err != nil {
		t.Fatal(err)
	}
	if status != domain.JobQueued || stage != domain.StageSummarizing || lockedBy != nil || lockedAt != nil || leaseExpiresAt != nil || heartbeatAt != nil {
		t.Errorf("released transcription = %s/%s locked_by=%v locked_at=%v lease=%v heartbeat=%v", status, stage, lockedBy, lockedAt, leaseExpiresAt, heartbeatAt)
	}
	var partCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM transcription_parts WHERE job_id = $1", jobID).Scan(&partCount); err != nil {
		t.Fatal(err)
	}
	if partCount != 3 {
		t.Errorf("part rows = %d, want 3", partCount)
	}
}
