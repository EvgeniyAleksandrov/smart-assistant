package ports

import (
	"context"
	"fmt"
	"time"
)

type ProviderErrorKind string

const (
	ProviderKimiCode   = "kimi_code"
	ProviderWhisperCPP = "whispercpp"
)

const (
	ProviderPermanent      ProviderErrorKind = "permanent"
	ProviderTransient      ProviderErrorKind = "transient"
	ProviderRateLimited    ProviderErrorKind = "rate_limited"
	ProviderUnavailable    ProviderErrorKind = "unavailable"
	ProviderMisconfigured  ProviderErrorKind = "misconfigured"
	ProviderCanceled       ProviderErrorKind = "canceled"
	ProviderInvalidRequest ProviderErrorKind = "invalid_request"
)

type ProviderError struct {
	Kind       ProviderErrorKind
	Provider   string
	RetryAfter time.Duration
	Err        error
}

func (e *ProviderError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s provider error: %v", e.Provider, e.Err)
	}
	return fmt.Sprintf("%s provider error: %s", e.Provider, e.Kind)
}

func (e *ProviderError) Unwrap() error {
	return e.Err
}

type TextResult struct {
	Text     string
	Language string
	Provider string
	Model    string
}

type SpeechClient interface {
	Transcribe(context.Context, string) (TextResult, error)
}

type LLMClient interface {
	Summarize(context.Context, string) (TextResult, error)
	Answer(context.Context, string, string) (string, error)
}
