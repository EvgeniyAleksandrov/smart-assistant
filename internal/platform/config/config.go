package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/go-playground/validator/v10"
)

const (
	MaxFileSizeBytes   int64 = 2 << 30
	DefaultPartSize    int64 = 16 << 20
	MaxUploadPartCount int64 = 128
	redactedSecret           = "[redacted]"
)

type Config struct {
	DatabaseDSN             string        `env:"DATABASE_DSN,required" validate:"required"`
	StorageDir              string        `env:"STORAGE_DIR,required" validate:"required"`
	MigrationsDir           string        `env:"MIGRATIONS_DIR" envDefault:"migrations" validate:"required"`
	HTTPAddress             string        `env:"HTTP_ADDRESS" envDefault:":8080" validate:"required"`
	LogLevel                string        `env:"LOG_LEVEL" envDefault:"info" validate:"oneof=debug info warn error"`
	MaxFileSizeBytes        int64         `env:"MAX_FILE_SIZE_BYTES" envDefault:"2147483648" validate:"min=209715200,max=2147483648"`
	UploadPartSizeBytes     int64         `env:"UPLOAD_PART_SIZE_BYTES" envDefault:"16777216" validate:"min=1048576,max=16777216"`
	UploadTTL               time.Duration `env:"UPLOAD_TTL" envDefault:"24h" validate:"gt=0"`
	UploadCleanupInterval   time.Duration `env:"UPLOAD_CLEANUP_INTERVAL" envDefault:"1h" validate:"gt=0"`
	SessionTTL              time.Duration `env:"SESSION_TTL" envDefault:"720h" validate:"gt=0"`
	Argon2MemoryKiB         uint32        `env:"ARGON2_MEMORY_KIB" envDefault:"65536" validate:"min=8"`
	Argon2Iterations        uint32        `env:"ARGON2_ITERATIONS" envDefault:"3" validate:"min=1"`
	Argon2Parallelism       uint8         `env:"ARGON2_PARALLELISM" envDefault:"2" validate:"min=1,max=32"`
	Argon2SaltLength        int           `env:"ARGON2_SALT_LENGTH" envDefault:"16" validate:"min=16"`
	Argon2KeyLength         int           `env:"ARGON2_KEY_LENGTH" envDefault:"32" validate:"min=16"`
	WorkerCount             int           `env:"WORKER_COUNT" envDefault:"4" validate:"min=1,max=128"`
	ProcessingLease         time.Duration `env:"PROCESSING_LEASE" envDefault:"1m" validate:"gt=0"`
	DispatcherPollInterval  time.Duration `env:"DISPATCHER_POLL_INTERVAL" envDefault:"500ms" validate:"gt=0"`
	HeartbeatInterval       time.Duration `env:"HEARTBEAT_INTERVAL" envDefault:"15s" validate:"gt=0"`
	ProviderConcurrency     int           `env:"PROVIDER_CONCURRENCY" envDefault:"2" validate:"min=1,max=64"`
	KimiConcurrency         int           `env:"KIMI_CONCURRENCY" envDefault:"2" validate:"min=1,max=64"`
	WhisperCPPConcurrency   int           `env:"WHISPERCPP_CONCURRENCY" envDefault:"1" validate:"min=1,max=64"`
	HTTPReadHeaderTimeout   time.Duration `env:"HTTP_READ_HEADER_TIMEOUT" envDefault:"5s" validate:"gt=0"`
	HTTPShutdownTimeout     time.Duration `env:"HTTP_SHUTDOWN_TIMEOUT" envDefault:"15s" validate:"gt=0"`
	ExternalTimeout         time.Duration `env:"EXTERNAL_TIMEOUT" envDefault:"2m" validate:"gt=0"`
	SaveTimeout             time.Duration `env:"SAVE_TIMEOUT" envDefault:"5s" validate:"gt=0"`
	RetryInitialDelay       time.Duration `env:"RETRY_INITIAL_DELAY" envDefault:"1s" validate:"gt=0"`
	RetryMaxDelay           time.Duration `env:"RETRY_MAX_DELAY" envDefault:"5m" validate:"gt=0"`
	DatabaseMaxConns        int32         `env:"DATABASE_MAX_CONNS" envDefault:"10" validate:"min=1,max=1000"`
	DatabaseMinConns        int32         `env:"DATABASE_MIN_CONNS" envDefault:"1" validate:"min=0,max=1000"`
	DatabaseMaxConnLifetime time.Duration `env:"DATABASE_MAX_CONN_LIFETIME" envDefault:"30m" validate:"gt=0"`
	FFmpegBinary            string        `env:"FFMPEG_BINARY" envDefault:"ffmpeg" validate:"required"`
	FFprobeBinary           string        `env:"FFPROBE_BINARY" envDefault:"ffprobe" validate:"required"`
	SummaryChunkBytes       int           `env:"SUMMARY_CHUNK_BYTES" envDefault:"16000" validate:"min=1024"`
	SummaryReduceBytes      int           `env:"SUMMARY_REDUCE_BYTES" envDefault:"32000" validate:"min=1024"`
	ChatContextBytes        int           `env:"CHAT_CONTEXT_BYTES" envDefault:"12000" validate:"min=1024"`
	ChatFragmentLimit       int           `env:"CHAT_FRAGMENT_LIMIT" envDefault:"5" validate:"min=1,max=20"`
	SpeechProvider          string        `env:"SPEECH_PROVIDER" envDefault:"mock" validate:"oneof=mock whispercpp"`
	WhisperCPPURL           string        `env:"WHISPERCPP_URL" envDefault:"http://127.0.0.1:8080"`
	WhisperCPPLanguage      string        `env:"WHISPERCPP_LANGUAGE" envDefault:"ru"`
	LLMProvider             string        `env:"LLM_PROVIDER" envDefault:"mock" validate:"oneof=mock kimi_code"`
	KimiBaseURL             string        `env:"KIMI_BASE_URL" envDefault:"https://api.kimi.ai/coding/v1"`
	KimiAPIKey              string        `env:"KIMI_API_KEY"`
	KimiOutputTokens        int64         `env:"KIMI_OUTPUT_TOKENS" envDefault:"4096" validate:"min=1,max=131072"`
	SpeechModel             string        `env:"SPEECH_MODEL"`
	SpeechScenario          string        `env:"SPEECH_SCENARIO" envDefault:"success" validate:"oneof=success rate_limit_once unavailable_once permanent transient_always unavailable_always misconfigured timeout_once"`
	LLMScenario             string        `env:"LLM_SCENARIO" envDefault:"success" validate:"oneof=success unavailable_once unavailable_twice rate_limit_once permanent transient_always unavailable_always misconfigured timeout_once timeout_part"`
	ProviderRetryAfter      time.Duration `env:"PROVIDER_RETRY_AFTER" envDefault:"1s" validate:"gt=0"`
	MockResultDelay         time.Duration `env:"MOCK_RESULT_DELAY" envDefault:"0s" validate:"gte=0"`
	LLMModel                string        `env:"LLM_MODEL"`
}

func Load() (Config, error) {
	cfg, err := env.ParseAs[Config]()
	if err != nil {
		return Config{}, fmt.Errorf("parse environment: %w", err)
	}
	if cfg.SpeechModel == "" {
		cfg.SpeechModel = "mock-speech-v1"
		if cfg.SpeechProvider == "whispercpp" {
			cfg.SpeechModel = "small"
		}
	}
	if cfg.LLMModel == "" {
		cfg.LLMModel = "mock-llm-v1"
		if cfg.LLMProvider == "kimi_code" {
			cfg.LLMModel = "k3.1-pro"
		}
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if err := validator.New(validator.WithRequiredStructEnabled()).Struct(c); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}
	if c.RetryMaxDelay < c.RetryInitialDelay {
		return fmt.Errorf("validate config: RETRY_MAX_DELAY must be at least RETRY_INITIAL_DELAY")
	}
	if c.DatabaseMinConns > c.DatabaseMaxConns {
		return fmt.Errorf("validate config: DATABASE_MIN_CONNS must not exceed DATABASE_MAX_CONNS")
	}
	if c.SpeechModel == "" {
		return fmt.Errorf("validate config: SPEECH_MODEL is required")
	}
	if c.SpeechProvider == "whispercpp" {
		endpoint, err := url.ParseRequestURI(c.WhisperCPPURL)
		if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
			return fmt.Errorf("validate config: WHISPERCPP_URL must be an absolute HTTP(S) URL")
		}
		host := endpoint.Hostname()
		address, addressErr := netip.ParseAddr(host)
		if !strings.EqualFold(host, "localhost") && strings.Contains(host, ".") && (addressErr != nil || (!address.IsLoopback() && !address.IsPrivate())) {
			return fmt.Errorf("validate config: WHISPERCPP_URL must be localhost or private")
		}
		if c.WhisperCPPLanguage == "" {
			return fmt.Errorf("validate config: WHISPERCPP_LANGUAGE is required")
		}
	}
	if c.LLMModel == "" {
		return fmt.Errorf("validate config: LLM_MODEL is required")
	}
	if c.LLMProvider == "kimi_code" {
		if strings.TrimSpace(c.KimiAPIKey) == "" {
			return fmt.Errorf("validate config: KIMI_API_KEY is required for kimi_code")
		}
		endpoint, err := url.ParseRequestURI(c.KimiBaseURL)
		if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
			return fmt.Errorf("validate config: KIMI_BASE_URL must be an absolute HTTP(S) URL")
		}
	}
	partCount := (c.MaxFileSizeBytes + c.UploadPartSizeBytes - 1) / c.UploadPartSizeBytes
	if partCount > MaxUploadPartCount {
		return fmt.Errorf("validate config: file and part sizes require %d parts, maximum is %d", partCount, MaxUploadPartCount)
	}
	return nil
}

func (c Config) Redacted() Config {
	c.DatabaseDSN = redactedSecret
	c.KimiAPIKey = redactedSecret
	return c
}

func (c Config) String() string {
	type plainConfig Config
	return fmt.Sprintf("%+v", plainConfig(c.Redacted()))
}
