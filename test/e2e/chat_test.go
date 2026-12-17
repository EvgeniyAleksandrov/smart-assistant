//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/credentialfile"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestAsyncChatLifecycleRecoveryAndServerRestart(t *testing.T) {
	h := newHarnessWithEnv(t, "MOCK_RESULT_DELAY=1s")
	registerE2EUser(t, h)
	meetingID := seedReadyChatMeeting(t, h)
	created := submitE2EChat(t, h, meetingID)
	if created.Status != domain.ChatQueued {
		t.Errorf("submit status = %s, want queued", created.Status)
	}
	initial := getE2EChat(t, h, created.RequestID)
	if initial.Status != domain.ChatQueued && initial.Status != domain.ChatRunning && initial.Status != domain.ChatWaiting {
		t.Fatalf("initial polling status = %s, want waiting state", initial.Status)
	}
	completed := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatCompleted)
	if completed.Answer == "" {
		t.Error("completed answer is empty")
	}
	if repeated := getE2EChat(t, h, created.RequestID); repeated.Answer != completed.Answer {
		t.Errorf("repeated answer = %q, want %q", repeated.Answer, completed.Answer)
	}
	ackE2EChat(t, h, created.RequestID)
	expectE2EChatNotFound(t, h, created.RequestID)

	command, logs := h.startCLI("chat", meetingID, "Что решили?")
	deadline := time.Now().Add(5 * time.Second)
	var requestID string
	for time.Now().Before(deadline) {
		match := regexp.MustCompile(`request_id: ([0-9a-f-]+)`).FindStringSubmatch(logs.String())
		if len(match) == 2 {
			requestID = match[1]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if requestID == "" {
		_ = command.Process.Kill()
		t.Fatalf("CLI did not print request UUID: %s", logs.String())
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatalf("interrupt CLI: %v", err)
	}
	_ = command.Wait()
	resumed, err := h.runCLI("", "chat", "result", requestID)
	if err != nil || strings.TrimSpace(resumed) == "" {
		t.Fatalf("resume chat result: %v: %s", err, resumed)
	}
	deleted, err := h.runCLI("", "chat", "result", requestID)
	if err != nil || !strings.Contains(deleted, "was deleted") {
		t.Errorf("result after CLI ack: %v: %s", err, deleted)
	}

	beforeRestart := submitE2EChat(t, h, meetingID)
	h.stopServer()
	h.startServer()
	expectE2EChatNotFound(t, h, beforeRestart.RequestID)
	h.stopServer()
}

func TestAsyncChatFailedResultAck(t *testing.T) {
	h := newHarnessWithEnv(t, "LLM_SCENARIO=permanent")
	registerE2EUser(t, h)
	meetingID := seedReadyChatMeeting(t, h)
	created := submitE2EChat(t, h, meetingID)
	failed := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatFailed)
	if failed.ReasonCode == nil || *failed.ReasonCode != "permanent" || failed.Reason == nil || *failed.Reason != "question answering failed" {
		t.Errorf("failed result = %+v", failed)
	}
	ackE2EChat(t, h, created.RequestID)
	expectE2EChatNotFound(t, h, created.RequestID)
	h.stopServer()
}

func TestAsyncChatTimeoutRetriesAutomatically(t *testing.T) {
	h := newHarnessWithEnv(t,
		"LLM_SCENARIO=timeout_once",
		"MOCK_RESULT_DELAY=1s",
		"EXTERNAL_TIMEOUT=100ms",
		"RETRY_INITIAL_DELAY=100ms",
		"RETRY_MAX_DELAY=200ms",
	)
	registerE2EUser(t, h)
	meetingID := seedReadyChatMeeting(t, h)
	created := submitE2EChat(t, h, meetingID)
	waiting := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatWaiting)
	if waiting.ReasonCode == nil || *waiting.ReasonCode != "provider_timeout" || waiting.NextAttemptAt == nil {
		t.Errorf("timeout waiting result = %+v", waiting)
	}
	completed := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatCompleted)
	if completed.Attempt != 2 || completed.Answer == "" {
		t.Errorf("result after timeout retry = %+v", completed)
	}
	ackE2EChat(t, h, created.RequestID)
	expectE2EChatNotFound(t, h, created.RequestID)
	h.stopServer()
}

type e2eChatResponse struct {
	RequestID     domain.ChatRequestID `json:"request_id"`
	Status        domain.ChatStatus    `json:"status"`
	Answer        string               `json:"answer"`
	ReasonCode    *string              `json:"reason_code"`
	Reason        *string              `json:"reason"`
	Attempt       int                  `json:"attempt"`
	NextAttemptAt *time.Time           `json:"next_attempt_at"`
}

func submitE2EChat(t *testing.T, h *harness, meetingID string) e2eChatResponse {
	t.Helper()
	response := doE2EChatRequest(t, h, http.MethodPost, "/v1/meetings/"+meetingID+"/questions", `{"question":"Что решили?"}`, http.StatusAccepted)
	return decodeE2EChatResponse(t, response)
}

func getE2EChat(t *testing.T, h *harness, id domain.ChatRequestID) e2eChatResponse {
	t.Helper()
	response := doE2EChatRequest(t, h, http.MethodGet, "/v1/chat-requests/"+string(id), "", http.StatusOK)
	return decodeE2EChatResponse(t, response)
}

func ackE2EChat(t *testing.T, h *harness, id domain.ChatRequestID) {
	t.Helper()
	_ = doE2EChatRequest(t, h, http.MethodPost, "/v1/chat-requests/"+string(id)+"/ack", "", http.StatusNoContent)
}

func expectE2EChatNotFound(t *testing.T, h *harness, id domain.ChatRequestID) {
	t.Helper()
	_ = doE2EChatRequest(t, h, http.MethodGet, "/v1/chat-requests/"+string(id), "", http.StatusNotFound)
}

func waitForE2EChatStatus(t *testing.T, h *harness, id domain.ChatRequestID, status domain.ChatStatus) e2eChatResponse {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last e2eChatResponse
	for time.Now().Before(deadline) {
		last = getE2EChat(t, h, id)
		if last.Status == status {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("chat request %s did not reach %s; last result: %+v; logs: %s", id, status, last, h.logs.String())
	return e2eChatResponse{}
}

func doE2EChatRequest(t *testing.T, h *harness, method, path, body string, wantStatus int) []byte {
	t.Helper()
	credentials, err := credentialfile.NewStore(h.credentialsPath).Load()
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	request, err := http.NewRequest(method, h.serverURL+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+credentials.Token)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	var payload bytes.Buffer
	if _, err := payload.ReadFrom(response.Body); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != wantStatus {
		t.Fatalf("%s %s status = %d, want %d: %s", method, path, response.StatusCode, wantStatus, payload.String())
	}
	return payload.Bytes()
}

func decodeE2EChatResponse(t *testing.T, payload []byte) e2eChatResponse {
	t.Helper()
	var response e2eChatResponse
	if err := json.Unmarshal(payload, &response); err != nil {
		t.Fatalf("decode chat response: %v: %s", err, payload)
	}
	if response.RequestID == "" {
		t.Fatalf("chat UUID is missing: %s", payload)
	}
	return response
}

func seedReadyChatMeeting(t *testing.T, h *harness) string {
	t.Helper()
	ctx := context.Background()
	db, err := pgx.Connect(ctx, h.dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	defer db.Close(ctx)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var userID int64
	if err := tx.QueryRow(ctx, "SELECT id FROM users WHERE login = 'alice'").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	var uploadID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
		VALUES ($1, 'chat-ready-key', 'chat-ready.wav', 4, 4, 1, $2, 'completed', $3) RETURNING id`,
		userID, make([]byte, 32), time.Now().Add(time.Hour),
	).Scan(&uploadID); err != nil {
		t.Fatal(err)
	}
	var meetingID int64
	if err := tx.QueryRow(ctx,
		"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'chat-ready.wav', 'chat-ready.wav') RETURNING id",
		userID, uploadID,
	).Scan(&meetingID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'completed', 'completed')", meetingID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx,
		"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, 'Участники решили завершить проект в пятницу.', 'ru', 'mock', 'mock')",
		meetingID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx,
		"INSERT INTO summaries (meeting_id, text, provider, model) VALUES ($1, 'Проект завершают в пятницу.', 'mock', 'mock')",
		meetingID,
	); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(meetingID, 10)
}

func TestAsyncChatMisconfiguredFailsImmediately(t *testing.T) {
	h := newHarnessWithEnv(t, "LLM_SCENARIO=misconfigured")
	registerE2EUser(t, h)
	meetingID := seedReadyChatMeeting(t, h)
	created := submitE2EChat(t, h, meetingID)
	failed := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatFailed)
	if failed.Attempt != 1 || failed.NextAttemptAt != nil || failed.ReasonCode == nil || *failed.ReasonCode != "misconfigured" || failed.Reason == nil || *failed.Reason != "question answering failed" {
		t.Errorf("misconfigured result = %+v", failed)
	}
	h.stopServer()
}

func TestPipelineAndChatShareProviderPause(t *testing.T) {
	h := newHarnessWithEnv(t,
		"LLM_SCENARIO=rate_limit_once",
		"PROVIDER_RETRY_AFTER=1s",
		"RETRY_INITIAL_DELAY=20ms",
		"RETRY_MAX_DELAY=50ms",
	)
	registerE2EUser(t, h)
	meetingID := uploadE2EFile(t, h, newE2EAudio(t))
	waitForMeetingStatus(t, h, meetingID, "waiting/summarizing", "rate_limited")
	chatMeetingID := seedReadyChatMeeting(t, h)
	created := submitE2EChat(t, h, chatMeetingID)
	waiting := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatWaiting)
	if waiting.ReasonCode == nil || *waiting.ReasonCode != "rate_limited" || waiting.NextAttemptAt == nil {
		t.Fatalf("chat did not share pipeline provider pause: %+v", waiting)
	}
	waitForMeetingStatus(t, h, meetingID, "completed/completed", "")
	completed := waitForE2EChatStatus(t, h, created.RequestID, domain.ChatCompleted)
	if completed.Answer == "" {
		t.Error("chat did not recover after shared provider pause")
	}
	h.stopServer()
}
