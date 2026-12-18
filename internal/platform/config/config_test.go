package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/config"
)

func TestLoadDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.HTTPAddress != ":8080" {
		t.Errorf("HTTPAddress = %q, want :8080", cfg.HTTPAddress)
	}
	if cfg.UploadPartSizeBytes != config.DefaultPartSize {
		t.Errorf("UploadPartSizeBytes = %d, want %d", cfg.UploadPartSizeBytes, config.DefaultPartSize)
	}
	if cfg.KimiConcurrency != 2 || cfg.WhisperCPPConcurrency != 1 {
		t.Errorf("provider concurrency = %d/%d, want 2/1", cfg.KimiConcurrency, cfg.WhisperCPPConcurrency)
	}
}

func TestEnvironmentExamples(t *testing.T) {
	tests := []struct {
		name           string
		speechProvider string
		llmProvider    string
	}{
		{name: "mock.env.example", speechProvider: "mock", llmProvider: "mock"},
		{name: "whispercpp.env.example", speechProvider: "whispercpp", llmProvider: "mock"},
		{name: "kimi-code.env.example", speechProvider: "whispercpp", llmProvider: "kimi_code"},
		{name: "e2e.env.example", speechProvider: "mock", llmProvider: "mock"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			contents, err := os.ReadFile(filepath.Join("..", "..", "..", "configs", tt.name))
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			for _, line := range strings.Split(string(contents), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				key, value, ok := strings.Cut(line, "=")
				if !ok {
					t.Fatalf("invalid environment example line %q", line)
				}
				t.Setenv(key, value)
			}
			cfg, err := config.Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.HTTPAddress != ":8080" || cfg.WhisperCPPURL != "http://127.0.0.1:8081" {
				t.Errorf("example addresses = %q and %q", cfg.HTTPAddress, cfg.WhisperCPPURL)
			}
			if cfg.SpeechProvider != tt.speechProvider || cfg.LLMProvider != tt.llmProvider {
				t.Errorf("example providers = %q/%q", cfg.SpeechProvider, cfg.LLMProvider)
			}
		})
	}
}

func TestLoadRequiredFields(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{name: "database DSN", key: "DATABASE_DSN"},
		{name: "storage directory", key: "STORAGE_DIR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tt.key, "")
			if _, err := config.Load(); err == nil {
				t.Fatalf("Load() with empty %s succeeded", tt.key)
			}
		})
	}
}

func TestLoadRanges(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "file too small", key: "MAX_FILE_SIZE_BYTES", value: "1"},
		{name: "file too large", key: "MAX_FILE_SIZE_BYTES", value: "2147483649"},
		{name: "part too small", key: "UPLOAD_PART_SIZE_BYTES", value: "0"},
		{name: "too many parts", key: "UPLOAD_PART_SIZE_BYTES", value: "1048576"},
		{name: "no workers", key: "WORKER_COUNT", value: "0"},
		{name: "no provider slots", key: "PROVIDER_CONCURRENCY", value: "0"},
		{name: "no Kimi slots", key: "KIMI_CONCURRENCY", value: "0"},
		{name: "no whisper slots", key: "WHISPERCPP_CONCURRENCY", value: "0"},
		{name: "invalid pool", key: "DATABASE_MIN_CONNS", value: "11"},
		{name: "invalid retry range", key: "RETRY_MAX_DELAY", value: "1ms"},
		{name: "invalid timeout", key: "EXTERNAL_TIMEOUT", value: "0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tt.key, tt.value)
			if _, err := config.Load(); err == nil {
				t.Fatalf("Load() with %s=%s succeeded", tt.key, tt.value)
			}
		})
	}
}

func TestConfigRedaction(t *testing.T) {
	setRequiredEnv(t)
	const password = "very-secret-password"
	const apiKey = "very-secret-kimi-key"
	t.Setenv("DATABASE_DSN", "postgres://user:"+password+"@localhost/db")
	t.Setenv("KIMI_API_KEY", apiKey)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	for _, output := range []string{cfg.String(), fmt.Sprint(cfg)} {
		if strings.Contains(output, password) || strings.Contains(output, apiKey) {
			t.Errorf("configuration output contains secret: %s", output)
		}
		if !strings.Contains(output, "[redacted]") {
			t.Errorf("configuration output does not contain redaction marker: %s", output)
		}
	}
	if cfg.DatabaseDSN == cfg.Redacted().DatabaseDSN {
		t.Error("Redacted() did not replace database DSN")
	}
	if !strings.Contains(cfg.DatabaseDSN, password) {
		t.Error("Redacted() modified original configuration")
	}
}

func TestValidateRetryBoundary(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("RETRY_INITIAL_DELAY", "2s")
	t.Setenv("RETRY_MAX_DELAY", "2s")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RetryInitialDelay != 2*time.Second || cfg.RetryMaxDelay != 2*time.Second {
		t.Errorf("unexpected retry delays: %s, %s", cfg.RetryInitialDelay, cfg.RetryMaxDelay)
	}
}

func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_DSN", "postgres://user:password@localhost/db")
	t.Setenv("STORAGE_DIR", t.TempDir())
}

func TestLoadKimiCode(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("LLM_PROVIDER", "kimi_code")
	t.Setenv("KIMI_API_KEY", "test-key")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.KimiBaseURL != "https://api.kimi.ai/coding/v1" || cfg.LLMModel != "k3.1-pro" || cfg.KimiOutputTokens != 4096 || cfg.KimiConcurrency != 2 {
		t.Errorf("Kimi defaults = %+v", cfg)
	}
}

func TestLoadRejectsIncompleteKimiCode(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "missing API key", key: "KIMI_API_KEY", value: ""},
		{name: "invalid endpoint", key: "KIMI_BASE_URL", value: "not-a-url"},
		{name: "invalid output limit", key: "KIMI_OUTPUT_TOKENS", value: "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("LLM_PROVIDER", "kimi_code")
			t.Setenv("KIMI_API_KEY", "test-key")
			t.Setenv(tt.key, tt.value)
			if _, err := config.Load(); err == nil {
				t.Fatalf("Load() with %s=%q succeeded", tt.key, tt.value)
			}
		})
	}
}

func TestLoadWhisperCPP(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SPEECH_PROVIDER", "whispercpp")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.WhisperCPPURL != "http://127.0.0.1:8080" || cfg.SpeechModel != "small" || cfg.WhisperCPPLanguage != "ru" || cfg.WhisperCPPConcurrency != 1 {
		t.Errorf("whisper.cpp defaults = %+v", cfg)
	}
}

func TestLoadRejectsInvalidWhisperCPP(t *testing.T) {
	for _, value := range []string{"not-a-url", "https://example.com"} {
		t.Run(value, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("SPEECH_PROVIDER", "whispercpp")
			t.Setenv("WHISPERCPP_URL", value)
			if _, err := config.Load(); err == nil {
				t.Fatalf("Load() accepted WHISPERCPP_URL=%q", value)
			}
		})
	}
}
