package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestAsyncChatClientContract(t *testing.T) {
	const requestID = domain.ChatRequestID("6d72aa5b-02d4-4b48-8f7e-70ce0f08f910")
	var mu sync.Mutex
	status := domain.ChatQueued
	reads := 0
	acks := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/meetings/11/questions":
			var body struct {
				Question string `json:"question"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Question != "question" {
				t.Errorf("submit body = %+v, %v", body, err)
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"request_id": requestID, "status": domain.ChatQueued})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/chat-requests/"+string(requestID):
			if acks > 0 {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "chat request not found"})
				return
			}
			reads++
			response := map[string]any{"request_id": requestID, "status": status}
			if status == domain.ChatCompleted {
				response["answer"] = "safe answer"
			}
			_ = json.NewEncoder(w).Encode(response)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/chat-requests/"+string(requestID)+"/ack":
			acks++
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.SubmitQuestion(context.Background(), "token", 11, "question")
	if err != nil || created.ID != requestID || created.Status != domain.ChatQueued {
		t.Fatalf("SubmitQuestion() = %+v, %v", created, err)
	}
	waiting, err := client.ChatResult(context.Background(), "token", requestID)
	if err != nil || waiting.Status != domain.ChatQueued {
		t.Fatalf("ChatResult() = %+v, %v", waiting, err)
	}
	status = domain.ChatCompleted
	for range 2 {
		result, err := client.ChatResult(context.Background(), "token", requestID)
		if err != nil || result.Status != domain.ChatCompleted || result.Answer != "safe answer" {
			t.Errorf("repeated ChatResult() = %+v, %v", result, err)
		}
	}
	if err := client.AckChatResult(context.Background(), "token", requestID); err != nil {
		t.Fatalf("AckChatResult() error = %v", err)
	}
	if _, err := client.ChatResult(context.Background(), "token", requestID); err == nil {
		t.Fatal("ChatResult() after ack succeeded")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
			t.Errorf("ChatResult() after ack error = %v", err)
		}
	}
	if reads != 3 || acks != 1 {
		t.Errorf("reads = %d, acks = %d, want 3 and 1", reads, acks)
	}
}
