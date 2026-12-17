package providerfactory_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/providerfactory"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

func TestSpeechFactoryScenarios(t *testing.T) {
	tests := []struct {
		name      string
		scenario  string
		attempts  int
		kind      ports.ProviderErrorKind
		timeoutAt int
		recovered bool
	}{
		{name: "success", scenario: "success", attempts: 1, timeoutAt: -1, recovered: true},
		{name: "rate limit once", scenario: "rate_limit_once", attempts: 2, kind: ports.ProviderRateLimited, timeoutAt: -1, recovered: true},
		{name: "unavailable once", scenario: "unavailable_once", attempts: 2, kind: ports.ProviderUnavailable, timeoutAt: -1, recovered: true},
		{name: "permanent", scenario: "permanent", attempts: 1, kind: ports.ProviderPermanent, timeoutAt: -1},
		{name: "timeout once", scenario: "timeout_once", attempts: 2, timeoutAt: 0, recovered: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := providerfactory.NewSpeech(providerfactory.SpeechConfig{
				Provider: "mock", Model: "speech-model", Scenario: tt.scenario,
				ResultDelay: 20 * time.Millisecond, RetryAfter: 250 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewSpeech() error = %v", err)
			}
			for attempt := 0; attempt < tt.attempts; attempt++ {
				ctx := context.Background()
				if attempt == tt.timeoutAt {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
					defer cancel()
				}
				result, err := client.Transcribe(ctx, "audio.wav")
				if attempt < tt.attempts-1 || !tt.recovered {
					if tt.timeoutAt == attempt && !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("attempt %d error = %v, want deadline", attempt+1, err)
					}
					if tt.timeoutAt != attempt {
						var providerErr *ports.ProviderError
						if !errors.As(err, &providerErr) || providerErr.Kind != tt.kind || (tt.kind != ports.ProviderPermanent && providerErr.RetryAfter != 250*time.Millisecond) {
							t.Fatalf("attempt %d error = %#v, want %s with Retry-After", attempt+1, err, tt.kind)
						}
					}
					continue
				}
				if err != nil || result.Model != "speech-model" || result.Text == "" {
					t.Errorf("recovered result = %+v, %v", result, err)
				}
			}
		})
	}
}

func TestLLMFactoryScenarios(t *testing.T) {
	tests := []struct {
		name      string
		scenario  string
		attempts  int
		kind      ports.ProviderErrorKind
		timeoutAt int
		recovered bool
	}{
		{name: "success", scenario: "success", attempts: 1, timeoutAt: -1, recovered: true},
		{name: "unavailable once", scenario: "unavailable_once", attempts: 2, kind: ports.ProviderUnavailable, timeoutAt: -1, recovered: true},
		{name: "unavailable twice", scenario: "unavailable_twice", attempts: 3, kind: ports.ProviderUnavailable, timeoutAt: -1, recovered: true},
		{name: "rate limit once", scenario: "rate_limit_once", attempts: 2, kind: ports.ProviderRateLimited, timeoutAt: -1, recovered: true},
		{name: "permanent", scenario: "permanent", attempts: 1, kind: ports.ProviderPermanent, timeoutAt: -1},
		{name: "timeout once", scenario: "timeout_once", attempts: 2, timeoutAt: 0, recovered: true},
		{name: "timeout part", scenario: "timeout_part", attempts: 3, timeoutAt: 1, recovered: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := providerfactory.NewLLM(providerfactory.LLMConfig{
				Provider: "mock", Model: "llm-model", Scenario: tt.scenario,
				ResultDelay: 20 * time.Millisecond, RetryAfter: 250 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewLLM() error = %v", err)
			}
			for attempt := 0; attempt < tt.attempts; attempt++ {
				ctx := context.Background()
				if attempt == tt.timeoutAt {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
					defer cancel()
				}
				result, err := client.Summarize(ctx, "transcript")
				if tt.scenario == "timeout_part" && attempt == 0 {
					if err != nil || result.Text == "" {
						t.Fatalf("first part result = %+v, %v", result, err)
					}
					continue
				}
				if attempt < tt.attempts-1 || !tt.recovered {
					if tt.timeoutAt == attempt && !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("attempt %d error = %v, want deadline", attempt+1, err)
					}
					if tt.timeoutAt != attempt {
						var providerErr *ports.ProviderError
						if !errors.As(err, &providerErr) || providerErr.Kind != tt.kind || (tt.kind != ports.ProviderPermanent && providerErr.RetryAfter != 250*time.Millisecond) {
							t.Fatalf("attempt %d error = %#v, want %s with Retry-After", attempt+1, err, tt.kind)
						}
					}
					continue
				}
				if err != nil || result.Model != "llm-model" || result.Text == "" {
					t.Errorf("recovered result = %+v, %v", result, err)
				}
			}
		})
	}
}

func TestFactoriesRejectUnsupportedProviders(t *testing.T) {
	if _, err := providerfactory.NewSpeech(providerfactory.SpeechConfig{Provider: "remote"}); err == nil {
		t.Error("NewSpeech() accepted unsupported provider")
	}
	if _, err := providerfactory.NewLLM(providerfactory.LLMConfig{Provider: "remote"}); err == nil {
		t.Error("NewLLM() accepted unsupported provider")
	}
}

func TestLLMFactorySupportsAnswers(t *testing.T) {
	client, err := providerfactory.NewLLM(providerfactory.LLMConfig{Provider: "mock", Model: "llm-model"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Answer(context.Background(), "question", "context")
	if err != nil || answer == "" {
		t.Errorf("Answer() = %q, %v", answer, err)
	}
}

func TestMockMeetingMaterialsAreCoherent(t *testing.T) {
	speech, err := providerfactory.NewSpeech(providerfactory.SpeechConfig{Provider: "mock", Model: "speech-model"})
	if err != nil {
		t.Fatal(err)
	}
	llm, err := providerfactory.NewLLM(providerfactory.LLMConfig{Provider: "mock", Model: "llm-model"})
	if err != nil {
		t.Fatal(err)
	}
	transcript, err := speech.Transcribe(context.Background(), "meeting.wav")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := llm.Summarize(context.Background(), transcript.Text)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := llm.Answer(context.Background(), "Что решили?", transcript.Text)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"transcript": transcript.Text, "summary": summary.Text, "answer": answer} {
		for _, expected := range []string{"15 мая", "релизные заметки", "финальное тестирование"} {
			if !strings.Contains(text, expected) {
				t.Errorf("%s = %q, want %q", name, text, expected)
			}
		}
	}
}

func TestLLMFactoryKimiCode(t *testing.T) {
	client, err := providerfactory.NewLLM(providerfactory.LLMConfig{
		Provider: "kimi_code", BaseURL: "https://api.kimi.ai/coding/v1", APIKey: "test-key", Model: "k3.1-pro", OutputTokens: 100,
	})
	if err != nil || client == nil {
		t.Fatalf("NewLLM(kimi_code) = %v, %v", client, err)
	}
	if _, err := providerfactory.NewLLM(providerfactory.LLMConfig{
		Provider: "kimi_code", BaseURL: "https://api.kimi.ai/coding/v1", Model: "k3.1-pro",
	}); err == nil {
		t.Error("NewLLM() accepted Kimi Code without API key")
	}
}

func TestSpeechFactoryWhisperCPP(t *testing.T) {
	client, err := providerfactory.NewSpeech(providerfactory.SpeechConfig{
		Provider: "whispercpp", BaseURL: "http://127.0.0.1:8080", Model: "small", Language: "ru",
	})
	if err != nil || client == nil {
		t.Fatalf("NewSpeech(whispercpp) = %v, %v", client, err)
	}
	if _, err := providerfactory.NewSpeech(providerfactory.SpeechConfig{
		Provider: "whispercpp", BaseURL: "https://example.com", Model: "small", Language: "ru",
	}); err == nil {
		t.Error("NewSpeech() accepted public whisper.cpp endpoint")
	}
}
