//go:build e2e

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPermanentAudioFailureReason(t *testing.T) {
	h := newHarness(t)
	registerE2EUser(t, h)
	path := filepath.Join(t.TempDir(), "broken.wav")
	if err := os.WriteFile(path, []byte("not audio"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	meetingID := uploadE2EFile(t, h, path)
	waitForMeetingStatus(t, h, meetingID, "failed/failed", "audio is invalid or unsupported")
	h.stopServer()
}

func TestSpeechRateLimitRecoversAutomatically(t *testing.T) {
	h := newHarnessWithEnv(t, "SPEECH_SCENARIO=rate_limit_once", "PROVIDER_RETRY_AFTER=2s")
	registerE2EUser(t, h)
	meetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, meetingID, "waiting/transcribing", "rate_limited")
	completed := waitForMeetingStatus(t, h, meetingID, "completed/completed", "")
	if strings.Contains(completed, "reason=rate_limited") {
		t.Errorf("completed status retains waiting reason: %s", completed)
	}
	if strings.Contains(h.logs.String(), "transition_save_failed") {
		t.Errorf("successful retry logged a transition failure: %s", h.logs.String())
	}
	h.stopServer()
}

func TestLongLLMOutageRecoversAtSameStage(t *testing.T) {
	h := newHarnessWithEnv(t, "LLM_SCENARIO=unavailable_twice", "PROVIDER_RETRY_AFTER=300ms")
	registerE2EUser(t, h)
	meetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, meetingID, "waiting/summarizing", "unavailable")
	waitForMeetingStatus(t, h, meetingID, "completed/completed", "")
	h.stopServer()
}

func TestSpeechTimeoutRecoversAutomatically(t *testing.T) {
	h := newHarnessWithEnv(t,
		"SPEECH_SCENARIO=timeout_once",
		"MOCK_RESULT_DELAY=2s",
		"EXTERNAL_TIMEOUT=500ms",
		"RETRY_INITIAL_DELAY=200ms",
		"RETRY_MAX_DELAY=500ms",
		"SAVE_TIMEOUT=1s",
	)
	registerE2EUser(t, h)
	meetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, meetingID, "waiting/transcribing", "provider_timeout")
	waitForMeetingStatus(t, h, meetingID, "completed/completed", "")
	h.stopServer()
}

func TestLLMTimeoutRecoversAutomatically(t *testing.T) {
	h := newHarnessWithEnv(t,
		"LLM_SCENARIO=timeout_once",
		"MOCK_RESULT_DELAY=2s",
		"EXTERNAL_TIMEOUT=500ms",
		"RETRY_INITIAL_DELAY=200ms",
		"RETRY_MAX_DELAY=500ms",
		"SAVE_TIMEOUT=1s",
	)
	registerE2EUser(t, h)
	meetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, meetingID, "waiting/summarizing", "provider_timeout")
	waitForMeetingStatus(t, h, meetingID, "completed/completed", "")
	h.stopServer()
}

func TestSummarizationTimeoutResumesSavedParts(t *testing.T) {
	h := newHarnessWithEnv(t,
		"LLM_SCENARIO=timeout_part",
		"MOCK_RESULT_DELAY=2s",
		"EXTERNAL_TIMEOUT=500ms",
		"RETRY_INITIAL_DELAY=200ms",
		"RETRY_MAX_DELAY=500ms",
		"SAVE_TIMEOUT=1s",
		"SUMMARY_CHUNK_BYTES=1024",
		"SUMMARY_REDUCE_BYTES=2048",
	)
	registerE2EUser(t, h)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, h.dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	defer db.Close(ctx)
	meetingID, jobID := seedSummarizationJob(t, ctx, db)
	publicMeetingID := strconv.FormatInt(meetingID, 10)
	waitForMeetingStatus(t, h, publicMeetingID, "waiting/summarizing", "provider_timeout")

	var initialParts int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM summary_parts WHERE job_id = $1 AND round = 0", jobID).Scan(&initialParts); err != nil {
		t.Fatalf("query initial summary parts: %v", err)
	}
	if initialParts != 1 {
		t.Fatalf("summary parts at timeout = %d, want 1", initialParts)
	}
	var firstPartCreatedAt, transcriptionCreatedAt time.Time
	if err := db.QueryRow(ctx, "SELECT created_at FROM summary_parts WHERE job_id = $1 AND round = 0 AND part_number = 1", jobID).Scan(&firstPartCreatedAt); err != nil {
		t.Fatalf("query first summary part: %v", err)
	}
	if err := db.QueryRow(ctx, "SELECT created_at FROM transcriptions WHERE meeting_id = $1", meetingID).Scan(&transcriptionCreatedAt); err != nil {
		t.Fatalf("query transcription timestamp: %v", err)
	}

	waitForMeetingStatus(t, h, publicMeetingID, "completed/completed", "")
	var finalMapParts, totalParts int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM summary_parts WHERE job_id = $1 AND round = 0", jobID).Scan(&finalMapParts); err != nil {
		t.Fatalf("query final map parts: %v", err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM summary_parts WHERE job_id = $1", jobID).Scan(&totalParts); err != nil {
		t.Fatalf("query total summary parts: %v", err)
	}
	if finalMapParts != 4 || totalParts != 5 {
		t.Errorf("resumed summary parts: map=%d total=%d, want 4 and 5", finalMapParts, totalParts)
	}
	var finalFirstPartCreatedAt, finalTranscriptionCreatedAt time.Time
	if err := db.QueryRow(ctx, "SELECT created_at FROM summary_parts WHERE job_id = $1 AND round = 0 AND part_number = 1", jobID).Scan(&finalFirstPartCreatedAt); err != nil {
		t.Fatalf("query resumed first summary part: %v", err)
	}
	if err := db.QueryRow(ctx, "SELECT created_at FROM transcriptions WHERE meeting_id = $1", meetingID).Scan(&finalTranscriptionCreatedAt); err != nil {
		t.Fatalf("query resumed transcription timestamp: %v", err)
	}
	if !finalFirstPartCreatedAt.Equal(firstPartCreatedAt) || !finalTranscriptionCreatedAt.Equal(transcriptionCreatedAt) {
		t.Errorf("ready results changed after resume: part %s/%s transcription %s/%s", firstPartCreatedAt, finalFirstPartCreatedAt, transcriptionCreatedAt, finalTranscriptionCreatedAt)
	}
	h.stopServer()
}

func TestGracefulShutdownAndForcedReclaimResumeProcessing(t *testing.T) {
	h := newHarnessWithEnv(t, "MOCK_RESULT_DELAY=3s", "PROCESSING_LEASE=1s")
	registerE2EUser(t, h)
	gracefulMeetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, gracefulMeetingID, "running/transcribing", "")
	h.stopServer()
	h.startServer()
	waitForMeetingStatus(t, h, gracefulMeetingID, "completed/completed", "")

	reclaimedMeetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, reclaimedMeetingID, "running/transcribing", "")
	h.killServer()
	h.startServer()
	waitForMeetingStatus(t, h, reclaimedMeetingID, "completed/completed", "")
	h.stopServer()
}

func seedSummarizationJob(t *testing.T, ctx context.Context, db *pgx.Conn) (int64, int64) {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin summarization seed: %v", err)
	}
	defer tx.Rollback(ctx)
	var userID int64
	if err := tx.QueryRow(ctx, "SELECT id FROM users WHERE login = 'alice'").Scan(&userID); err != nil {
		t.Fatalf("query seed user: %v", err)
	}
	var uploadID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'summary-timeout-key', 'summary-timeout.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID,
		make([]byte, 32),
		time.Now().Add(time.Hour),
	).Scan(&uploadID); err != nil {
		t.Fatalf("insert seed upload: %v", err)
	}
	var meetingID int64
	if err := tx.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'summary-timeout.wav', 'summary-timeout.wav') RETURNING id",
		userID,
		uploadID,
	).Scan(&meetingID); err != nil {
		t.Fatalf("insert seed meeting: %v", err)
	}
	var jobID int64
	if err := tx.QueryRow(ctx,
		"INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'queued', 'summarizing') RETURNING id",
		meetingID,
	).Scan(&jobID); err != nil {
		t.Fatalf("insert seed job: %v", err)
	}
	if _, err := tx.Exec(ctx,
		"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, $2, 'ru', 'mock', 'mock')",
		meetingID,
		strings.Repeat("a", 4000),
	); err != nil {
		t.Fatalf("insert seed transcription: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit summarization seed: %v", err)
	}
	return meetingID, jobID
}

func registerE2EUser(t *testing.T, h *harness) {
	t.Helper()
	if output, err := h.runCLI("correct-horse", "auth", "register", "alice"); err != nil {
		t.Fatalf("register: %v: %s", err, output)
	}
}

func newE2EAudio(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "meeting.wav")
	runCommand(t, "", nil, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.1",
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", path,
	)
	return path
}

func uploadE2EFile(t *testing.T, h *harness, path string) string {
	t.Helper()
	output, err := h.runCLI("", "load", path)
	if err != nil {
		t.Fatalf("load: %v: %s", err, output)
	}
	match := regexp.MustCompile(`Created meeting ([0-9]+)`).FindStringSubmatch(output)
	if len(match) != 2 {
		t.Fatalf("meeting ID missing: %s", output)
	}
	return match[1]
}

func waitForMeetingStatus(t *testing.T, h *harness, meetingID, wantStatus, wantReason string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	lastOutput := ""
	for time.Now().Before(deadline) {
		output, err := h.runCLI("", "status", meetingID)
		if err != nil {
			t.Fatalf("status %s: %v: %s", meetingID, err, output)
		}
		lastOutput = output
		if strings.Contains(output, wantStatus) && (wantReason == "" || strings.Contains(output, wantReason)) {
			return output
		}
		if wantStatus != "failed/failed" && strings.Contains(output, "failed/failed") {
			t.Fatalf("meeting failed while waiting for %s: %s; logs: %s", wantStatus, output, h.logs.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("meeting %s did not reach %s (%s); last status: %s; logs: %s", meetingID, wantStatus, wantReason, lastOutput, h.logs.String())
	return ""
}

func TestSpeechRetryBudgetsAndMisconfigured(t *testing.T) {
	tests := []struct {
		name        string
		scenario    string
		wantCode    string
		wantAttempt int
	}{
		{name: "transient budget", scenario: "transient_always", wantCode: "transient_retries_exhausted", wantAttempt: 5},
		{name: "provider wait budget", scenario: "unavailable_always", wantCode: "provider_retries_exhausted", wantAttempt: 20},
		{name: "misconfigured", scenario: "misconfigured", wantCode: "misconfigured", wantAttempt: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWithEnv(t,
				"SPEECH_SCENARIO="+tt.scenario,
				"PROVIDER_RETRY_AFTER=1ms",
				"RETRY_INITIAL_DELAY=1ms",
				"RETRY_MAX_DELAY=2ms",
			)
			registerE2EUser(t, h)
			meetingID := uploadE2EFile(t, h, newE2EAudio(t))
			waitForMeetingStatus(t, h, meetingID, "failed/failed", "speech recognition failed")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := pgx.Connect(ctx, h.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close(ctx)
			var attempt int
			var reasonCode string
			var nextAttemptAt *time.Time
			if err := db.QueryRow(ctx,
				"SELECT attempt, reason_code, next_attempt_at FROM processing_jobs WHERE meeting_id = $1",
				meetingID,
			).Scan(&attempt, &reasonCode, &nextAttemptAt); err != nil {
				t.Fatal(err)
			}
			if attempt < tt.wantAttempt+2 || reasonCode != tt.wantCode || nextAttemptAt != nil {
				t.Errorf("terminal job = attempt %d, reason %s, next %v", attempt, reasonCode, nextAttemptAt)
			}
			h.stopServer()
		})
	}
}
