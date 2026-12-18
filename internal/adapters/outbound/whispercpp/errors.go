package whispercpp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

func classifyError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return &ports.ProviderError{Kind: ports.ProviderTransient, Provider: ports.ProviderWhisperCPP}
	}
	return &ports.ProviderError{Kind: ports.ProviderPermanent, Provider: ports.ProviderWhisperCPP}
}

func statusError(statusCode int, header http.Header) error {
	kind := ports.ProviderPermanent
	switch {
	case statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity:
		kind = ports.ProviderInvalidRequest
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		kind = ports.ProviderMisconfigured
	case statusCode == http.StatusTooManyRequests:
		kind = ports.ProviderRateLimited
	case statusCode >= 500:
		kind = ports.ProviderUnavailable
	}
	return &ports.ProviderError{
		Kind:       kind,
		Provider:   ports.ProviderWhisperCPP,
		RetryAfter: retryAfter(header),
	}
}

func retryAfter(header http.Header) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		if delay := time.Until(at); delay > 0 {
			return delay
		}
	}
	return 0
}
