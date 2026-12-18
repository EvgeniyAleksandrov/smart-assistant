package kimicode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/openai/openai-go"
)

func classifyError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var apiErr *openai.Error
	if errors.As(err, &apiErr) {
		var header http.Header
		if apiErr.Response != nil {
			header = apiErr.Response.Header
		}
		return statusError(apiErr.StatusCode, header)
	}
	var bodyErr *errorBodyLimitError
	if errors.As(err, &bodyErr) {
		return statusError(bodyErr.statusCode, bodyErr.header)
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return &ports.ProviderError{Kind: ports.ProviderPermanent, Provider: ports.ProviderKimiCode}
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return &ports.ProviderError{Kind: ports.ProviderTransient, Provider: ports.ProviderKimiCode}
	}
	return &ports.ProviderError{Kind: ports.ProviderPermanent, Provider: ports.ProviderKimiCode}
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
		Provider:   ports.ProviderKimiCode,
		RetryAfter: retryAfter(header),
	}
}

func retryAfter(header http.Header) time.Duration {
	if header == nil {
		return 0
	}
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
