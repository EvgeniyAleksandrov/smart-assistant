package kimicode_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/kimicode"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

func TestClientSummarizeAndAnswer(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("Authorization header is missing")
		}
		var body struct {
			Model     string `json:"model"`
			MaxTokens int64  `json:"max_tokens"`
			Messages  []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Thinking        json.RawMessage `json:"thinking"`
			ReasoningEffort json.RawMessage `json:"reasoning_effort"`
			Stream          json.RawMessage `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.Model != "k3.1-pro" || body.MaxTokens != 123 {
			t.Errorf("model/output = %s/%d", body.Model, body.MaxTokens)
		}
		if len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[1].Role != "user" {
			t.Fatalf("messages = %+v", body.Messages)
		}
		if body.Thinking != nil || body.ReasoningEffort != nil || body.Stream != nil {
			t.Errorf("request changed thinking or streaming defaults: %+v", body)
		}
		content := "Итоговая выжимка"
		if strings.Contains(body.Messages[1].Content, "Вопрос:") {
			if !strings.Contains(body.Messages[1].Content, "Что решили?") || !strings.Contains(body.Messages[1].Content, "контекст встречи") {
				t.Errorf("answer prompt = %q", body.Messages[1].Content)
			}
			content = "Ответ по контексту"
		} else if !strings.Contains(body.Messages[0].Content, "свободную краткую выжимку") || body.Messages[1].Content != "Полная транскрипция" {
			t.Errorf("summary prompts = %+v", body.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "completion-id", "object": "chat.completion", "created": 1, "model": "k3.1-pro",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": content, "reasoning_content": "private reasoning"},
			}},
		})
	}))
	defer server.Close()
	client, err := kimicode.New(kimicode.Config{
		BaseURL: server.URL + "/v1", APIKey: "test-key", Model: "k3.1-pro", OutputTokens: 123, HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := client.Summarize(context.Background(), "Полная транскрипция")
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if summary.Text != "Итоговая выжимка" || summary.Provider != ports.ProviderKimiCode || summary.Model != "k3.1-pro" || strings.Contains(summary.Text, "reasoning") {
		t.Errorf("summary = %+v", summary)
	}
	answer, err := client.Answer(context.Background(), "Что решили?", "контекст встречи")
	if err != nil {
		t.Fatalf("Answer() error = %v", err)
	}
	if answer != "Ответ по контексту" || strings.Contains(answer, "reasoning") {
		t.Errorf("answer = %q", answer)
	}
	if calls.Load() != 2 {
		t.Errorf("HTTP calls = %d, want 2", calls.Load())
	}
}
