//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/localaudio"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestUploadCreationAndIdempotentParts(t *testing.T) {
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
	var ownerID, otherOwnerID int64
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('owner') RETURNING id").Scan(&ownerID); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('other') RETURNING id").Scan(&otherOwnerID); err != nil {
		t.Fatalf("create other owner: %v", err)
	}
	storageRoot := t.TempDir()
	storage, err := localaudio.NewStorage(storageRoot)
	if err != nil {
		t.Fatalf("NewStorage() error = %v", err)
	}
	store := postgres.NewUploadStore(pool)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	service := meetings.NewUploadService(store, storage, 1024, 4, time.Hour, meetings.WithUploadClock(func() time.Time { return now }))
	wholeChecksum := checksumBytes([]byte("abcdefghij"))
	request := meetings.CreateUploadRequest{
		IdempotencyKey: "upload-key",
		FileName:       "meeting.wav",
		FileSize:       10,
		ChecksumSHA256: wholeChecksum,
	}
	created, err := service.CreateUpload(ctx, ownerID, request)
	if err != nil {
		t.Fatalf("CreateUpload() error = %v", err)
	}
	if created.PartCount != 3 || created.Status != domain.UploadOpen {
		t.Errorf("created upload = %+v", created)
	}
	repeated, err := service.CreateUpload(ctx, ownerID, request)
	if err != nil {
		t.Fatalf("repeated CreateUpload() error = %v", err)
	}
	if repeated.ID != created.ID {
		t.Errorf("repeated upload ID = %d, want %d", repeated.ID, created.ID)
	}
	conflictingRequest := request
	conflictingRequest.FileName = "different.wav"
	if _, err := service.CreateUpload(ctx, ownerID, conflictingRequest); !errors.Is(err, domain.ErrUploadConflict) {
		t.Errorf("conflicting CreateUpload() error = %v, want ErrUploadConflict", err)
	}

	firstContent := []byte("abcd")
	firstChecksum := checksumBytes(firstContent)
	part, err := service.PutPart(ctx, ownerID, created.ID, 1, firstChecksum, bytes.NewReader(firstContent))
	if err != nil {
		t.Fatalf("PutPart() error = %v", err)
	}
	repeatedPart, err := service.PutPart(ctx, ownerID, created.ID, 1, firstChecksum, failingReader{})
	if err != nil {
		t.Fatalf("repeated PutPart() error = %v", err)
	}
	if repeatedPart.Path != part.Path {
		t.Errorf("repeated part path = %q, want %q", repeatedPart.Path, part.Path)
	}
	otherChecksum := checksumBytes([]byte("wxyz"))
	if _, err := service.PutPart(ctx, ownerID, created.ID, 1, otherChecksum, bytes.NewReader([]byte("wxyz"))); !errors.Is(err, domain.ErrUploadConflict) {
		t.Errorf("changed PutPart() error = %v, want ErrUploadConflict", err)
	}
	stored, err := os.ReadFile(part.Path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(stored, firstContent) {
		t.Errorf("confirmed part changed to %q", stored)
	}
	if _, err := service.PutPart(ctx, otherOwnerID, created.ID, 2, checksumBytes([]byte("efgh")), bytes.NewReader([]byte("efgh"))); !errors.Is(err, domain.ErrUploadNotFound) {
		t.Errorf("foreign PutPart() error = %v, want ErrUploadNotFound", err)
	}
	if _, err := service.PutPart(ctx, ownerID, created.ID, 2, otherChecksum, bytes.NewReader([]byte("efgh"))); !errors.Is(err, domain.ErrChecksumMismatch) {
		t.Errorf("checksum mismatch error = %v, want ErrChecksumMismatch", err)
	}
	var partCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM upload_parts WHERE upload_id = $1", created.ID).Scan(&partCount); err != nil {
		t.Fatalf("count parts: %v", err)
	}
	if partCount != 1 {
		t.Errorf("stored part count = %d, want 1", partCount)
	}

	if _, err := service.CompleteUpload(ctx, ownerID, created.ID, "complete-key"); !errors.Is(err, domain.ErrUploadIncomplete) {
		t.Fatalf("incomplete CompleteUpload() error = %v, want ErrUploadIncomplete", err)
	}
	for _, part := range []struct {
		number  int
		content string
	}{{number: 2, content: "efgh"}, {number: 3, content: "ij"}} {
		if _, err := service.PutPart(ctx, ownerID, created.ID, part.number, checksumBytes([]byte(part.content)), strings.NewReader(part.content)); err != nil {
			t.Fatalf("PutPart(%d) error = %v", part.number, err)
		}
	}
	completed, err := service.CompleteUpload(ctx, ownerID, created.ID, "complete-key")
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	dispatcher := processing.NewDispatcher(postgres.NewJobStore(pool), time.Minute)
	claimed, err := dispatcher.Claim(ctx, "assembly-worker")
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	if claimed.ID != completed.Job.ID {
		t.Fatalf("claimed job ID = %d, want %d", claimed.ID, completed.Job.ID)
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET lease_expires_at = now() - interval '1 second' WHERE id = $1", claimed.ID); err != nil {
		t.Fatalf("expire assembly lease: %v", err)
	}
	reclaimed, err := dispatcher.Claim(ctx, "assembly-worker")
	if err != nil {
		t.Fatalf("reclaim Claim() error = %v", err)
	}
	if err := service.ProcessAssembly(ctx, claimed, completed); !errors.Is(err, domain.ErrJobUnavailable) {
		t.Fatalf("stale ProcessAssembly() error = %v, want ErrJobUnavailable", err)
	}
	var assetCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", completed.Meeting.ID).Scan(&assetCount); err != nil {
		t.Fatalf("query stale assembly asset: %v", err)
	}
	var stage domain.JobStage
	if err := pool.QueryRow(ctx, "SELECT stage FROM processing_jobs WHERE id = $1", completed.Job.ID).Scan(&stage); err != nil {
		t.Fatalf("query stale assembly stage: %v", err)
	}
	if stage != domain.StageAssembling || assetCount != 0 {
		t.Errorf("stale assembly committed state: stage=%s assets=%d", stage, assetCount)
	}
	if err := service.ProcessAssembly(ctx, reclaimed, completed); err != nil {
		t.Fatalf("ProcessAssembly() error = %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT stage FROM processing_jobs WHERE id = $1", completed.Job.ID).Scan(&stage); err != nil {
		t.Fatalf("query processing stage: %v", err)
	}
	if stage != domain.StageNormalizing {
		t.Errorf("assembly stage = %s, want normalizing", stage)
	}
	if _, err := os.Stat(part.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assembled upload parts were not deleted: %v", err)
	}
	repeatedComplete, err := service.CompleteUpload(ctx, ownerID, created.ID, "complete-key")
	if err != nil {
		t.Fatalf("repeated CompleteUpload() error = %v", err)
	}
	if repeatedComplete.Meeting.ID != completed.Meeting.ID || repeatedComplete.Job.ID != completed.Job.ID {
		t.Errorf("repeated completion returned new resources: %+v and %+v", completed, repeatedComplete)
	}
	if _, err := service.CompleteUpload(ctx, ownerID, created.ID, "different-key"); !errors.Is(err, domain.ErrUploadConflict) {
		t.Errorf("different completion key error = %v, want ErrUploadConflict", err)
	}
	var meetingCount, jobCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM meetings WHERE upload_id = $1", created.ID).Scan(&meetingCount); err != nil {
		t.Fatalf("count meetings: %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM processing_jobs WHERE meeting_id = $1", completed.Meeting.ID).Scan(&jobCount); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if meetingCount != 1 || jobCount != 1 {
		t.Errorf("completion created duplicates: meetings=%d jobs=%d", meetingCount, jobCount)
	}
	var assembledChecksum []byte
	if err := pool.QueryRow(ctx, "SELECT checksum_sha256 FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", completed.Meeting.ID).Scan(&assembledChecksum); err != nil {
		t.Fatalf("query assembled asset: %v", err)
	}
	if !bytes.Equal(assembledChecksum, wholeChecksum) {
		t.Errorf("assembled checksum = %x, want %x", assembledChecksum, wholeChecksum)
	}

	expiring, err := service.CreateUpload(ctx, ownerID, meetings.CreateUploadRequest{
		IdempotencyKey: "expiring-key",
		FileName:       "expiring.wav",
		FileSize:       4,
		ChecksumSHA256: checksumBytes([]byte("abcd")),
	})
	if err != nil {
		t.Fatalf("create expiring upload: %v", err)
	}
	if _, err := service.PutPart(ctx, ownerID, expiring.ID, 1, checksumBytes([]byte("abcd")), strings.NewReader("abcd")); err != nil {
		t.Fatalf("put part before expiry: %v", err)
	}
	now = now.Add(2 * time.Hour)
	if _, err := service.PutPart(ctx, ownerID, expiring.ID, 1, checksumBytes([]byte("abcd")), strings.NewReader("abcd")); !errors.Is(err, domain.ErrUploadExpired) {
		t.Errorf("PutPart() after expiry error = %v, want ErrUploadExpired", err)
	}
	if err := service.CleanupExpiredUploads(ctx); err != nil {
		t.Fatalf("CleanupExpiredUploads() error = %v", err)
	}
	var expiredStatus domain.UploadStatus
	if err := pool.QueryRow(ctx, "SELECT status FROM upload_sessions WHERE id = $1", expiring.ID).Scan(&expiredStatus); err != nil {
		t.Fatalf("query expired upload: %v", err)
	}
	if expiredStatus != domain.UploadExpired {
		t.Errorf("expired upload status = %s", expiredStatus)
	}
	if _, err := os.Stat(filepath.Join(storageRoot, "uploads", strconv.FormatInt(expiring.ID, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expired upload files remain: %v", err)
	}
}

func checksumBytes(content []byte) []byte {
	checksum := sha256.Sum256(content)
	return checksum[:]
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("part body was read during idempotent repeat")
}
