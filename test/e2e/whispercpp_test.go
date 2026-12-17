//go:build e2e && whispercpp

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWhisperCPPPartFailureResume(t *testing.T) {
	serviceURL := os.Getenv("WHISPERCPP_E2E_URL")
	if serviceURL == "" {
		t.Skip("set WHISPERCPP_E2E_URL to run the real whisper.cpp E2E")
	}
	target, err := url.Parse(serviceURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, "injected mid-transcription failure")
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	h := newHarnessWithEnv(t,
		"SPEECH_PROVIDER=whispercpp",
		"WHISPERCPP_URL="+gateway.URL,
		"SPEECH_MODEL=small",
		"WHISPERCPP_LANGUAGE=ru",
		"EXTERNAL_TIMEOUT=10m",
		"RETRY_INITIAL_DELAY=1s",
		"RETRY_MAX_DELAY=1s",
	)
	registerE2EUser(t, h)
	audioPath := filepath.Join(t.TempDir(), "long-meeting.wav")
	runCommand(t, "", nil, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono:d=295",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-filter_complex", "[0:a][1:a]concat=n=2:v=0:a=1[out]", "-map", "[out]",
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", audioPath,
	)
	meetingID := uploadE2EFile(t, h, audioPath)
	waitForWhisperStatus(t, h, meetingID, "waiting/transcribing", "unavailable")
	partial, err := h.runCLI("", "get", meetingID)
	if err == nil || !strings.Contains(strings.ToLower(partial), "not ready") {
		t.Fatalf("partial transcription response = %q, %v", partial, err)
	}
	waitForWhisperStatus(t, h, meetingID, "completed/completed", "")
	if calls.Load() != 3 {
		t.Errorf("inference calls = %d, want 3 without repeating the ready part", calls.Load())
	}
	transcript, err := h.runCLI("", "get", meetingID)
	if err != nil || strings.TrimSpace(transcript) == "" {
		t.Errorf("full transcript = %q, %v", transcript, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := pgx.Connect(ctx, h.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	rows, err := db.Query(ctx,
		"SELECT path, text IS NOT NULL FROM transcription_parts WHERE job_id = (SELECT id FROM processing_jobs WHERE meeting_id = $1) ORDER BY part_number",
		meetingID,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	partCount := 0
	for rows.Next() {
		partCount++
		var path string
		var completed bool
		if err := rows.Scan(&path, &completed); err != nil {
			t.Fatal(err)
		}
		if !completed {
			t.Errorf("part %d is incomplete", partCount)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("temporary WAV remains: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if partCount != 2 {
		t.Errorf("transcription parts = %d, want 2", partCount)
	}
	h.stopServer()
}

func waitForWhisperStatus(t *testing.T, h *harness, meetingID, wantStatus, wantReason string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Minute)
	lastOutput := ""
	for time.Now().Before(deadline) {
		output, err := h.runCLI("", "status", meetingID)
		if err != nil {
			t.Fatalf("status %s: %v: %s", meetingID, err, output)
		}
		lastOutput = output
		if strings.Contains(output, wantStatus) && (wantReason == "" || strings.Contains(output, wantReason)) {
			return
		}
		if wantStatus != "failed/failed" && strings.Contains(output, "failed/failed") {
			t.Fatalf("meeting failed while waiting for %s: %s; logs: %s", wantStatus, output, h.logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("meeting %s did not reach %s (%s); last status: %s; logs: %s", meetingID, wantStatus, wantReason, lastOutput, h.logs.String())
}
