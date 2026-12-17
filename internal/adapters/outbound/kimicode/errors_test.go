package kimicode_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/kimicode"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/processing"
)

func TestClientHTTPErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryAfter string
		kind       ports.ProviderErrorKind
	}{
		{name: "bad request", status: 400, kind: ports.ProviderInvalidRequest},
		{name: "unprocessable", status: 422, kind: ports.ProviderInvalidRequest},
		{name: "unauthorized", status: 401, kind: ports.ProviderMisconfigured},
		{name: "forbidden", status: 403, kind: ports.ProviderMisconfigured},
		{name: "rate limited", status: 429, retryAfter: "2", kind: ports.ProviderRateLimited},
		{name: "server error", status: 500, kind: ports.ProviderUnavailable},
		{name: "unavailable", status: 503, kind: ports.ProviderUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			client := newErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, `{"error":{"message":"secret private response"}}`)
			}), &calls)
			_, err := client.Summarize(context.Background(), "private transcript")
			var providerErr *ports.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != tt.kind {
				t.Fatalf("error = %#v, want %s", err, tt.kind)
			}
			if tt.retryAfter != "" && providerErr.RetryAfter != 2*time.Second {
				t.Errorf("Retry-After = %s, want 2s", providerErr.RetryAfter)
			}
			if calls.Load() != 1 {
				t.Errorf("HTTP calls = %d, want no SDK retries", calls.Load())
			}
			assertSafeKimiError(t, err)
		})
	}
}

func TestClientMalformedAndEmptyResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "malformed JSON", body: `{"choices":`},
		{name: "missing choices", body: `{"id":"id","object":"chat.completion","created":1,"model":"k3.1-pro","choices":[]}`},
		{name: "empty text", body: `{"id":"id","object":"chat.completion","created":1,"model":"k3.1-pro","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":""}}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, tt.body)
			}), nil)
			_, err := client.Summarize(context.Background(), "transcript")
			var providerErr *ports.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != ports.ProviderPermanent {
				t.Errorf("error = %#v, want permanent", err)
			}
			assertSafeKimiError(t, err)
		})
	}
}

func TestClientLimitsErrorBody(t *testing.T) {
	client := newErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, strings.Repeat("x", 128<<10))
	}), nil)
	_, err := client.Summarize(context.Background(), "transcript")
	var providerErr *ports.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != ports.ProviderRateLimited || providerErr.RetryAfter != 3*time.Second {
		t.Fatalf("limited response error = %#v", err)
	}
}

func TestClientTimeoutAndCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		name := "timeout"
		if canceled {
			name = "cancellation"
		}
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			client := newErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}), nil)
			ctx, cancel := context.WithCancel(context.Background())
			if !canceled {
				var timeoutCancel context.CancelFunc
				ctx, timeoutCancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer timeoutCancel()
			}
			go func() {
				<-started
				if canceled {
					cancel()
				}
			}()
			defer cancel()
			_, err := client.Summarize(ctx, "transcript")
			close(release)
			want := context.DeadlineExceeded
			if canceled {
				want = context.Canceled
			}
			if !errors.Is(err, want) {
				t.Errorf("error = %v, want %v", err, want)
			}
		})
	}
}

func TestClientTransportError(t *testing.T) {
	client, err := kimicode.New(kimicode.Config{
		BaseURL: "http://provider.invalid/v1", APIKey: "test-key", Model: "k3.1-pro",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: "Post", URL: "http://provider.invalid/v1/chat/completions", Err: errors.New("temporary connection failure")}
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Summarize(context.Background(), "transcript")
	var providerErr *ports.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != ports.ProviderTransient {
		t.Errorf("transport error = %#v, want transient", err)
	}
}

func newErrorClient(t *testing.T, handler http.Handler, calls *atomic.Int32) *kimicode.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := kimicode.New(kimicode.Config{
		BaseURL: server.URL + "/v1", APIKey: "test-key", Model: "k3.1-pro", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func assertSafeKimiError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	policy := processing.ClassifyError(err, processing.StageSummarization)
	for _, output := range []string{err.Error(), policy.Reason} {
		if strings.Contains(output, "secret") || strings.Contains(output, "private response") || strings.Contains(output, "private transcript") {
			t.Errorf("error exposes provider materials: %q", output)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
