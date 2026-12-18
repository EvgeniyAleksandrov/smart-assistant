//go:build e2e

package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHarnessOverridesInheritedProviders(t *testing.T) {
	t.Setenv("SPEECH_PROVIDER", "whispercpp")
	t.Setenv("WHISPERCPP_URL", "http://127.0.0.1:1")
	t.Setenv("SPEECH_SCENARIO", "permanent")
	t.Setenv("LLM_PROVIDER", "kimi_code")
	t.Setenv("KIMI_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("KIMI_API_KEY", "inherited-test-key")
	t.Setenv("LLM_SCENARIO", "permanent")

	h := newHarness(t)
	registerE2EUser(t, h)
	meetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, meetingID, "completed/completed", "")
	if output, err := h.runCLI("", "summary", meetingID); err != nil || strings.TrimSpace(output) == "" {
		t.Fatalf("mock summary: %v: %s", err, output)
	}
	if output, err := h.runCLI("", "chat", meetingID, "Что решили?"); err != nil || strings.TrimSpace(output) == "" {
		t.Fatalf("mock chat: %v: %s", err, output)
	}
	h.stopServer()
}

func TestRegisterChunkedResumeAndMeetingMaterials(t *testing.T) {
	h := newHarness(t)
	output, err := h.runCLI("correct-horse", "auth", "register", "alice")
	if err != nil {
		t.Fatalf("register: %v: %s", err, output)
	}
	if strings.Contains(output, "correct-horse") || strings.Contains(output, "token") {
		t.Fatalf("register output contains secrets: %s", output)
	}
	audioPath := filepath.Join(t.TempDir(), "meeting.wav")
	runCommand(t, "", nil, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=140",
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", audioPath,
	)

	upload, uploadLogs := h.startCLI("load", audioPath)
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(uploadLogs.String(), "Uploaded part 1/3") {
		if time.Now().After(deadline) {
			_ = upload.Process.Kill()
			t.Fatalf("first part was not uploaded: %s", uploadLogs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := upload.Process.Kill(); err != nil {
		t.Fatalf("interrupt upload: %v", err)
	}
	_ = upload.Wait()

	resumed, err := h.runCLI("", "upload", "resume")
	if err != nil {
		t.Fatalf("resume: %v: %s; first logs: %s", err, resumed, uploadLogs.String())
	}
	if strings.Contains(resumed, "Uploaded part 1/3") {
		t.Errorf("confirmed first part was sent again: %s", resumed)
	}
	match := regexp.MustCompile(`Created meeting ([0-9]+)`).FindStringSubmatch(resumed)
	if len(match) != 2 {
		t.Fatalf("meeting ID missing from resume output: %s", resumed)
	}
	meetingID := match[1]
	if _, err := os.Stat(h.uploadStatePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("upload state remains after complete: %v", err)
	}

	deadline = time.Now().Add(30 * time.Second)
	for {
		status, err := h.runCLI("", "status", meetingID)
		if err != nil {
			t.Fatalf("status: %v: %s", err, status)
		}
		if strings.Contains(status, "completed/completed") {
			break
		}
		if strings.Contains(status, "failed/") || time.Now().After(deadline) {
			t.Fatalf("processing did not complete: %s; server logs: %s", status, h.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	transcript, err := h.runCLI("", "get", meetingID)
	if err != nil || !strings.Contains(transcript, "демонстрационной встрече") || !strings.Contains(transcript, "15 мая") {
		t.Errorf("transcript: %v: %s", err, transcript)
	}
	summary, err := h.runCLI("", "summary", meetingID)
	if err != nil || !strings.Contains(summary, "Краткая выжимка") || !strings.Contains(summary, "15 мая") {
		t.Errorf("summary: %v: %s", err, summary)
	}
	found, err := h.runCLI("", "find", "релиз")
	if err != nil || !strings.Contains(found, meetingID) {
		t.Errorf("find: %v: %s", err, found)
	}
	answer, err := h.runCLI("", "chat", meetingID, "Что решили?")
	if err != nil || !strings.Contains(answer, "выпустить новую версию 15 мая") {
		t.Errorf("chat: %v: %s", err, answer)
	}
	if strings.Contains(h.logs.String(), "transition_save_failed") {
		t.Errorf("successful lifecycle logged a transition failure: %s", h.logs.String())
	}
	h.stopServer()
}
