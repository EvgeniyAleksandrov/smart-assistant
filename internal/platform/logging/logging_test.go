package logging_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestMiddlewareAddsRequestAndScopedFields(t *testing.T) {
	core, entries := observer.New(zap.InfoLevel)
	logger := zap.New(core)
	handler := logging.Middleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := logging.WithFields(r.Context(), zap.Int64("meeting_id", 42))
		logging.FromContext(ctx).Info("scoped")
		w.WriteHeader(http.StatusCreated)
	}))

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/meetings", nil))
	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("request ID header is empty")
	}
	if entries.Len() != 2 {
		t.Fatalf("log entries = %d, want 2", entries.Len())
	}
	logs := entries.All()
	requestID := logs[0].ContextMap()["request_id"]
	if requestID == "" || requestID != logs[1].ContextMap()["request_id"] {
		t.Errorf("request IDs do not match: %#v and %#v", requestID, logs[1].ContextMap()["request_id"])
	}
	if logs[0].ContextMap()["meeting_id"] != int64(42) {
		t.Errorf("scoped fields = %#v", logs[0].ContextMap())
	}
	if logs[1].ContextMap()["status"] != int64(http.StatusCreated) {
		t.Errorf("request fields = %#v", logs[1].ContextMap())
	}
}

func TestLoggerSurvivesWithoutCancel(t *testing.T) {
	core, entries := observer.New(zap.InfoLevel)
	ctx, cancel := context.WithCancel(context.Background())
	ctx = logging.WithLogger(ctx, zap.New(core))
	cancel()

	logging.FromContext(context.WithoutCancel(ctx)).Info("background")
	if entries.Len() != 1 {
		t.Fatalf("log entries = %d, want 1", entries.Len())
	}
}
