package whispercpp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/whispercpp"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

func TestClientHTTPErrorMapping(t *testing.T) {
	tests := []struct {
		status int
		kind   ports.ProviderErrorKind
	}{
		{status: 400, kind: ports.ProviderInvalidRequest},
		{status: 422, kind: ports.ProviderInvalidRequest},
		{status: 401, kind: ports.ProviderMisconfigured},
		{status: 403, kind: ports.ProviderMisconfigured},
		{status: 429, kind: ports.ProviderRateLimited},
		{status: 500, kind: ports.ProviderUnavailable},
		{status: 503, kind: ports.ProviderUnavailable},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			var calls atomic.Int32
			client := newWhisperErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, "secret private response")
			}))
			_, err := client.Transcribe(context.Background(), whisperTestFile(t, 16))
			var providerErr *ports.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != tt.kind || providerErr.RetryAfter != 2*time.Second {
				t.Fatalf("error = %#v, want %s with Retry-After", err, tt.kind)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private response") {
				t.Errorf("error exposes response: %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("HTTP calls = %d, want no adapter retries", calls.Load())
			}
		})
	}
}

func TestClientRejectsMalformedAndLargeResponses(t *testing.T) {
	for _, large := range []bool{false, true} {
		name := "malformed"
		if large {
			name = "large"
		}
		t.Run(name, func(t *testing.T) {
			client := newWhisperErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if large {
					_, _ = fmt.Fprintf(w, `{"text":%q}`, strings.Repeat("x", 4<<20))
					return
				}
				_, _ = fmt.Fprint(w, `{"text":`)
			}))
			_, err := client.Transcribe(context.Background(), whisperTestFile(t, 16))
			var providerErr *ports.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != ports.ProviderPermanent {
				t.Errorf("error = %#v, want permanent", err)
			}
		})
	}
}

func TestClientCancellationDuringUpload(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		name := "timeout"
		if canceled {
			name = "cancellation"
		}
		t.Run(name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			client := newWhisperErrorClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reader, err := r.MultipartReader()
				if err != nil {
					return
				}
				for {
					part, err := reader.NextPart()
					if err != nil {
						return
					}
					if part.FormName() != "file" {
						continue
					}
					buffer := make([]byte, 1024)
					if _, err := part.Read(buffer); err != nil && err != io.EOF {
						return
					}
					close(started)
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
			}))
			ctx, cancel := context.WithCancel(context.Background())
			if !canceled {
				var timeoutCancel context.CancelFunc
				ctx, timeoutCancel = context.WithTimeout(ctx, 30*time.Millisecond)
				defer timeoutCancel()
			}
			go func() {
				<-started
				if canceled {
					cancel()
				}
			}()
			defer cancel()
			_, err := client.Transcribe(ctx, whisperTestFile(t, 8<<20))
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

func newWhisperErrorClient(t *testing.T, handler http.Handler) *whispercpp.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := whispercpp.New(whispercpp.Config{
		BaseURL: server.URL, Model: "small", Language: "ru", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func whisperTestFile(t *testing.T, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "part.wav")
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClientTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	client, err := whispercpp.New(whispercpp.Config{
		BaseURL: server.URL, Model: "small", Language: "ru", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	_, err = client.Transcribe(context.Background(), whisperTestFile(t, 16))
	var providerErr *ports.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != ports.ProviderTransient {
		t.Errorf("transport error = %#v, want transient", err)
	}
}
