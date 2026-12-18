package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/inbound/httpapi"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/ffmpeg"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/localaudio"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/providerfactory"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/config"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/httpserver"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger, err := logging.New(cfg.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}
	defer logger.Sync()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logging.WithLogger(ctx, logger)
	if err := postgres.Migrate(cfg.DatabaseDSN); err != nil {
		return err
	}
	pool, err := postgres.NewPool(ctx, cfg.DatabaseDSN, postgres.PoolConfig{
		MaxConns:        cfg.DatabaseMaxConns,
		MinConns:        cfg.DatabaseMinConns,
		MaxConnLifetime: cfg.DatabaseMaxConnLifetime,
	})
	if err != nil {
		return err
	}
	defer pool.Close()

	passwords, err := auth.NewArgon2id(auth.Argon2Params{
		MemoryKiB:   cfg.Argon2MemoryKiB,
		Iterations:  cfg.Argon2Iterations,
		Parallelism: cfg.Argon2Parallelism,
		SaltLength:  cfg.Argon2SaltLength,
		KeyLength:   cfg.Argon2KeyLength,
	})
	if err != nil {
		return fmt.Errorf("configure password hashing: %w", err)
	}
	authService := auth.NewService(postgres.NewAuthStore(pool), passwords, auth.RandomTokenGenerator{}, cfg.SessionTTL)
	router := httpapi.NewRouter(authService)
	router.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	audioStorage, err := localaudio.NewStorage(cfg.StorageDir)
	if err != nil {
		return err
	}
	defer func() {
		if err := audioStorage.Close(); err != nil {
			logger.Error("close audio storage", zap.Error(err))
		}
	}()
	uploadService := meetings.NewUploadService(
		postgres.NewUploadStore(pool),
		audioStorage,
		cfg.MaxFileSizeBytes,
		cfg.UploadPartSizeBytes,
		cfg.UploadTTL,
	)
	httpapi.MountUploads(router, uploadService, authService)
	httpapi.MountCatalog(router, meetings.NewCatalogService(postgres.NewCatalogStore(pool)), authService, meetings.NewSearchService(postgres.NewSearchStore(pool)))
	mediaProcessor, err := ffmpeg.NewProcessor(cfg.FFmpegBinary, cfg.FFprobeBinary, 4*time.Hour, cfg.ExternalTimeout)
	if err != nil {
		return err
	}
	speechResultDelay := cfg.MockResultDelay
	if cfg.LLMScenario == "timeout_once" || cfg.LLMScenario == "timeout_part" {
		speechResultDelay = 0
	}
	speech, err := providerfactory.NewSpeech(providerfactory.SpeechConfig{
		Provider:    cfg.SpeechProvider,
		BaseURL:     cfg.WhisperCPPURL,
		Model:       cfg.SpeechModel,
		Language:    cfg.WhisperCPPLanguage,
		Scenario:    cfg.SpeechScenario,
		ResultDelay: speechResultDelay,
		RetryAfter:  cfg.ProviderRetryAfter,
	})
	if err != nil {
		return fmt.Errorf("configure speech provider: %w", err)
	}
	llmResultDelay := cfg.MockResultDelay
	if cfg.SpeechScenario == "timeout_once" {
		llmResultDelay = 0
	}
	llm, err := providerfactory.NewLLM(providerfactory.LLMConfig{
		Provider:     cfg.LLMProvider,
		BaseURL:      cfg.KimiBaseURL,
		APIKey:       cfg.KimiAPIKey,
		Model:        cfg.LLMModel,
		OutputTokens: cfg.KimiOutputTokens,
		Scenario:     cfg.LLMScenario,
		ResultDelay:  llmResultDelay,
		RetryAfter:   cfg.ProviderRetryAfter,
	})
	if err != nil {
		return fmt.Errorf("configure LLM provider: %w", err)
	}
	chatContext, err := meetings.NewChatService(postgres.NewCatalogStore(pool), postgres.NewSearchStore(pool), llm, cfg.ChatContextBytes, cfg.ChatFragmentLimit)
	if err != nil {
		return err
	}
	jobStore := postgres.NewJobStore(pool)
	retryer, err := processing.NewRetryer(cfg.RetryInitialDelay, cfg.RetryMaxDelay, 0)
	if err != nil {
		return fmt.Errorf("configure retry calculator: %w", err)
	}
	providerGate := processing.NewProviderGate(
		postgres.NewProviderStore(pool),
		time.Now,
		processing.WithProviderConcurrency(cfg.ProviderConcurrency),
		processing.WithProviderLimit(ports.ProviderKimiCode, cfg.KimiConcurrency),
		processing.WithProviderLimit(ports.ProviderWhisperCPP, cfg.WhisperCPPConcurrency),
	)
	summarizer, err := processing.NewSummarizer(
		jobStore,
		llm,
		cfg.SummaryChunkBytes,
		cfg.SummaryReduceBytes,
		processing.WithSummarizerExternalTimeout(cfg.ExternalTimeout),
		processing.WithSummarizerSaveTimeout(cfg.SaveTimeout),
		processing.WithSummarizerProviderGate(cfg.LLMProvider, providerGate),
	)
	if err != nil {
		return err
	}
	dispatcher := processing.NewDispatcher(jobStore, cfg.ProcessingLease)
	chatService, err := chat.NewService(
		memorychat.New(),
		chatContext,
		llm,
		cfg.ExternalTimeout,
		chat.WithRetryer(retryer),
		chat.WithProviderGate(cfg.LLMProvider, providerGate),
	)
	if err != nil {
		return err
	}
	httpapi.MountChat(router, chatService, authService)
	pipeline := processing.NewPipeline(
		jobStore,
		uploadService,
		mediaProcessor,
		speech,
		llm,
		cfg.RetryInitialDelay,
		processing.WithProviderGate(providerGate),
		processing.WithProviderNames(cfg.SpeechProvider, cfg.LLMProvider),
		processing.WithTranscriptionSplitter(mediaProcessor),
		processing.WithJobSummarizer(summarizer),
		processing.WithRetryCalculator(retryer),
		processing.WithExternalTimeout(cfg.ExternalTimeout),
		processing.WithSaveTimeout(cfg.SaveTimeout),
	)
	workerPool, err := processing.NewWorkerPool(dispatcher, pipeline, cfg.WorkerCount, cfg.DispatcherPollInterval, cfg.HeartbeatInterval)
	if err != nil {
		return err
	}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		workerPool.Run(ctx)
	}()
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		uploadService.RunCleanup(ctx, cfg.UploadCleanupInterval)
	}()
	chatWorkerDone := make(chan struct{})
	go func() {
		defer close(chatWorkerDone)
		if err := chatService.RunWorkers(ctx, cfg.WorkerCount, cfg.DispatcherPollInterval); err != nil {
			logger.Error("chat workers stopped", zap.Error(err))
		}
	}()
	chatCleanupDone := make(chan struct{})
	go func() {
		defer close(chatCleanupDone)
		if err := chatService.RunCleanup(ctx, chat.ChatResultTTL/2); err != nil {
			logger.Error("chat cleanup stopped", zap.Error(err))
		}
	}()
	defer func() {
		stop()
		<-workerDone
		<-cleanupDone
		<-chatWorkerDone
		<-chatCleanupDone
	}()
	server := httpserver.New(
		cfg.HTTPAddress,
		logging.Middleware(logger)(router),
		cfg.HTTPReadHeaderTimeout,
		cfg.HTTPShutdownTimeout,
		logger,
	)
	return server.Run(ctx)
}
