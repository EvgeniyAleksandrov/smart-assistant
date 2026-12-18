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
	"sync"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/localaudio"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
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
	t.Cleanup(func() {
		if err := storage.Close(); err != nil {
			t.Errorf("close audio storage: %v", err)
		}
	})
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
	racingStore := &partLookupBarrier{UploadStore: store, done: make(chan struct{})}
	racingService := meetings.NewUploadService(racingStore, storage, 1024, 4, time.Hour, meetings.WithUploadClock(func() time.Time { return now }))
	outcomes := raceUploadParts(ctx, racingService, ownerID, created.ID, [2]uploadPartAttempt{
		{content: firstContent, checksum: firstChecksum},
		{content: firstContent, checksum: firstChecksum},
	})
	for _, outcome := range outcomes {
		if outcome.err != nil {
			t.Fatalf("concurrent PutPart() error = %v", outcome.err)
		}
	}
	if outcomes[0].part.Path != outcomes[1].part.Path {
		t.Errorf("concurrent part paths = %q and %q, want one confirmed path", outcomes[0].part.Path, outcomes[1].part.Path)
	}
	part := outcomes[0].part
	state, err := service.UploadState(ctx, ownerID, created.ID)
	if err != nil {
		t.Fatalf("UploadState() error = %v", err)
	}
	if len(state.ConfirmedParts) != 1 || state.ConfirmedParts[0] != 1 {
		t.Fatalf("confirmed parts after race = %v, want [1]", state.ConfirmedParts)
	}
	repeatedPart, err := service.PutPart(ctx, ownerID, created.ID, 1, firstChecksum, failingReader{})
	if err != nil {
		t.Fatalf("repeated PutPart() error = %v", err)
	}
	if repeatedPart.Path != part.Path {
		t.Errorf("repeated part path = %q, want %q", repeatedPart.Path, part.Path)
	}
	otherChecksum := checksumBytes([]byte("wxyz"))
	duplicate := part
	duplicate.Path = filepath.Join(storageRoot, "duplicate.part")
	resolved, inserted, err := store.SavePart(ctx, ownerID, duplicate)
	if err != nil {
		t.Fatalf("SavePart() duplicate error = %v", err)
	}
	if inserted {
		t.Error("SavePart() inserted a duplicate part")
	}
	if resolved.Path != part.Path {
		t.Errorf("SavePart() duplicate path = %q, want confirmed path %q", resolved.Path, part.Path)
	}
	duplicate.ChecksumSHA256 = otherChecksum
	if _, _, err := store.SavePart(ctx, ownerID, duplicate); !errors.Is(err, domain.ErrUploadConflict) {
		t.Errorf("SavePart() conflict error = %v, want ErrUploadConflict", err)
	}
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
	assertSinglePartArtifact(t, part.Path)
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
	cleanupService := meetings.NewUploadService(store, &cleanupFailureStorage{AudioStorage: storage}, 1024, 4, time.Hour, meetings.WithUploadClock(func() time.Time { return now }))
	if err := cleanupService.ProcessAssembly(ctx, reclaimed, completed); err != nil {
		t.Fatalf("ProcessAssembly() returned cleanup error = %v", err)
	}
	if err := pool.QueryRow(ctx, "SELECT stage FROM processing_jobs WHERE id = $1", completed.Job.ID).Scan(&stage); err != nil {
		t.Fatalf("query processing stage: %v", err)
	}
	if stage != domain.StageNormalizing {
		t.Errorf("assembly stage = %s, want normalizing", stage)
	}
	var originalPath string
	if err := pool.QueryRow(ctx, "SELECT path FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", completed.Meeting.ID).Scan(&originalPath); err != nil {
		t.Fatalf("query original after cleanup failure: %v", err)
	}
	originalContent, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatalf("read original after cleanup failure: %v", err)
	}
	if !bytes.Equal(originalContent, []byte("abcdefghij")) {
		t.Errorf("original content = %q, want full uploaded content", originalContent)
	}
	if _, err := os.Stat(filepath.Dir(part.Path)); err != nil {
		t.Errorf("source parts missing after cleanup failure: %v", err)
	}
	retryClaim, err := dispatcher.Claim(ctx, "assembly-retry-worker")
	if err != nil {
		t.Fatalf("claim assembly cleanup retry: %v", err)
	}
	if err := service.ProcessAssembly(ctx, retryClaim, completed); err != nil {
		t.Fatalf("repeated ProcessAssembly() error = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(part.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assembled upload parts directory was not deleted: %v", err)
	}
	referencedPaths, err := store.ReferencedPaths(ctx)
	if err != nil {
		t.Fatalf("ReferencedPaths() error = %v", err)
	}
	for _, want := range []string{part.Path, originalPath} {
		if !containsPath(referencedPaths, want) {
			t.Errorf("referenced paths do not contain %q", want)
		}
	}
	completedUploadIDs, err := store.CompletedUploadIDs(ctx)
	if err != nil {
		t.Fatalf("CompletedUploadIDs() error = %v", err)
	}
	if len(completedUploadIDs) != 1 || completedUploadIDs[0] != created.ID {
		t.Errorf("completed upload IDs = %v, want [%d]", completedUploadIDs, created.ID)
	}
	var confirmedPath string
	var confirmedSize int64
	var confirmedChecksum []byte
	if err := pool.QueryRow(ctx, "SELECT path, size, checksum_sha256 FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", completed.Meeting.ID).Scan(&confirmedPath, &confirmedSize, &confirmedChecksum); err != nil {
		t.Fatalf("query confirmed original: %v", err)
	}
	duplicateClaim, err := dispatcher.Claim(ctx, "assembly-duplicate-worker")
	if err != nil {
		t.Fatalf("claim duplicate assembly: %v", err)
	}
	confirmedArtifact, inserted, err := store.RecordAssembly(ctx, duplicateClaim, completed, ports.AudioArtifact{Path: confirmedPath + "-duplicate", Size: confirmedSize, SHA256: confirmedChecksum})
	if err != nil {
		t.Fatalf("duplicate RecordAssembly() error = %v", err)
	}
	if inserted || confirmedArtifact.Path != confirmedPath {
		t.Errorf("duplicate assembly = %+v inserted=%t, want existing path %q", confirmedArtifact, inserted, confirmedPath)
	}
	conflictClaim, err := dispatcher.Claim(ctx, "assembly-conflict-worker")
	if err != nil {
		t.Fatalf("claim conflicting assembly: %v", err)
	}
	if _, _, err := store.RecordAssembly(ctx, conflictClaim, completed, ports.AudioArtifact{Path: confirmedPath + "-conflict", Size: confirmedSize, SHA256: otherChecksum}); !errors.Is(err, domain.ErrUploadConflict) {
		t.Fatalf("conflicting RecordAssembly() error = %v, want ErrUploadConflict", err)
	}
	var preservedPath string
	if err := pool.QueryRow(ctx, "SELECT path FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", completed.Meeting.ID).Scan(&preservedPath); err != nil {
		t.Fatalf("query preserved original: %v", err)
	}
	if preservedPath != confirmedPath {
		t.Errorf("conflict replaced original path = %q, want %q", preservedPath, confirmedPath)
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
	var assembledSize int64
	var assembledChecksum []byte
	if err := pool.QueryRow(ctx, "SELECT size, checksum_sha256 FROM audio_assets WHERE meeting_id = $1 AND kind = 'original'", completed.Meeting.ID).Scan(&assembledSize, &assembledChecksum); err != nil {
		t.Fatalf("query assembled asset: %v", err)
	}
	if assembledSize != created.FileSize {
		t.Errorf("assembled size = %d, want %d", assembledSize, created.FileSize)
	}
	if !bytes.Equal(assembledChecksum, wholeChecksum) {
		t.Errorf("assembled checksum = %x, want %x", assembledChecksum, wholeChecksum)
	}

	conflictUpload, err := service.CreateUpload(ctx, ownerID, meetings.CreateUploadRequest{
		IdempotencyKey: "concurrent-conflict-key",
		FileName:       "concurrent-conflict.wav",
		FileSize:       4,
		ChecksumSHA256: checksumBytes([]byte("abcd")),
	})
	if err != nil {
		t.Fatalf("create conflict upload: %v", err)
	}
	conflictStore := &partLookupBarrier{UploadStore: store, done: make(chan struct{})}
	conflictService := meetings.NewUploadService(conflictStore, storage, 1024, 4, time.Hour, meetings.WithUploadClock(func() time.Time { return now }))
	conflictOutcomes := raceUploadParts(ctx, conflictService, ownerID, conflictUpload.ID, [2]uploadPartAttempt{
		{content: []byte("abcd"), checksum: checksumBytes([]byte("abcd"))},
		{content: []byte("wxyz"), checksum: checksumBytes([]byte("wxyz"))},
	})
	var conflictPart domain.UploadPart
	conflicts := 0
	for _, outcome := range conflictOutcomes {
		if outcome.err == nil {
			conflictPart = outcome.part
			continue
		}
		if !errors.Is(outcome.err, domain.ErrUploadConflict) {
			t.Fatalf("conflicting PutPart() error = %v", outcome.err)
		}
		conflicts++
	}
	if conflicts != 1 || conflictPart.Path == "" {
		t.Fatalf("conflict outcomes = %+v, want one success and one conflict", conflictOutcomes)
	}
	confirmedConflictPart, err := store.PartByNumber(ctx, ownerID, conflictUpload.ID, 1)
	if err != nil {
		t.Fatalf("find conflict winner: %v", err)
	}
	if conflictPart.Path != confirmedConflictPart.Path {
		t.Errorf("conflict response path = %q, want stored path %q", conflictPart.Path, confirmedConflictPart.Path)
	}
	conflictContent, err := os.ReadFile(confirmedConflictPart.Path)
	if err != nil {
		t.Fatalf("read conflict winner: %v", err)
	}
	if !bytes.Equal(checksumBytes(conflictContent), confirmedConflictPart.ChecksumSHA256) {
		t.Errorf("conflict winner content does not match confirmed checksum")
	}
	assertSinglePartArtifact(t, confirmedConflictPart.Path)

	mismatchUpload, err := service.CreateUpload(ctx, ownerID, meetings.CreateUploadRequest{
		IdempotencyKey: "concurrent-mismatch-key",
		FileName:       "concurrent-mismatch.wav",
		FileSize:       4,
		ChecksumSHA256: checksumBytes([]byte("abcd")),
	})
	if err != nil {
		t.Fatalf("create mismatch upload: %v", err)
	}
	mismatchStore := &partLookupBarrier{UploadStore: store, done: make(chan struct{})}
	mismatchService := meetings.NewUploadService(mismatchStore, storage, 1024, 4, time.Hour, meetings.WithUploadClock(func() time.Time { return now }))
	mismatchOutcomes := raceUploadParts(ctx, mismatchService, ownerID, mismatchUpload.ID, [2]uploadPartAttempt{
		{content: []byte("abcd"), checksum: checksumBytes([]byte("abcd"))},
		{content: []byte("abcd"), checksum: checksumBytes([]byte("wxyz"))},
	})
	var mismatchPart domain.UploadPart
	mismatches := 0
	for _, outcome := range mismatchOutcomes {
		if outcome.err == nil {
			mismatchPart = outcome.part
			continue
		}
		if !errors.Is(outcome.err, domain.ErrChecksumMismatch) {
			t.Fatalf("mismatch PutPart() error = %v", outcome.err)
		}
		mismatches++
	}
	if mismatches != 1 || mismatchPart.Path == "" {
		t.Fatalf("mismatch outcomes = %+v, want one success and one checksum mismatch", mismatchOutcomes)
	}
	mismatchContent, err := os.ReadFile(mismatchPart.Path)
	if err != nil {
		t.Fatalf("read confirmed part after mismatch: %v", err)
	}
	if !bytes.Equal(mismatchContent, []byte("abcd")) {
		t.Errorf("confirmed part after mismatch = %q, want abcd", mismatchContent)
	}
	assertSinglePartArtifact(t, mismatchPart.Path)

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

type cleanupFailureStorage struct {
	ports.AudioStorage
}

func (s *cleanupFailureStorage) DeleteParts(context.Context, int64) error {
	return errors.New("injected parts cleanup failure")
}

type partLookupBarrier struct {
	*postgres.UploadStore
	done  chan struct{}
	mu    sync.Mutex
	calls int
}

func (s *partLookupBarrier) PartByNumber(ctx context.Context, ownerID, uploadID int64, partNumber int) (domain.UploadPart, error) {
	part, err := s.UploadStore.PartByNumber(ctx, ownerID, uploadID, partNumber)
	if !errors.Is(err, domain.ErrUploadNotFound) {
		return part, err
	}
	s.mu.Lock()
	s.calls++
	if s.calls == 2 {
		close(s.done)
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return domain.UploadPart{}, ctx.Err()
	case <-s.done:
	}
	return part, err
}

type uploadPartAttempt struct {
	content  []byte
	checksum []byte
}

type uploadPartOutcome struct {
	part domain.UploadPart
	err  error
}

func raceUploadParts(ctx context.Context, service *meetings.UploadService, ownerID, uploadID int64, attempts [2]uploadPartAttempt) [2]uploadPartOutcome {
	var outcomes [2]uploadPartOutcome
	var wg sync.WaitGroup
	for i, attempt := range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			part, err := service.PutPart(ctx, ownerID, uploadID, 1, attempt.checksum, bytes.NewReader(attempt.content))
			outcomes[i] = uploadPartOutcome{part: part, err: err}
		}()
	}
	wg.Wait()
	return outcomes
}

func assertSinglePartArtifact(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("part directory contains %d files, want one confirmed artifact", len(entries))
	}
}

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}

func checksumBytes(content []byte) []byte {
	checksum := sha256.Sum256(content)
	return checksum[:]
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("part body was read during idempotent repeat")
}
