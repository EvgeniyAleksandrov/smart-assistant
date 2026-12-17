package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestActorMiddleware(t *testing.T) {
	authenticator := authenticatorFunc(func(_ context.Context, token string) (domain.Session, error) {
		if token != "valid-token" {
			return domain.Session{}, errors.New("invalid token")
		}
		return domain.Session{UserID: 42}, nil
	})
	handler := ActorMiddleware(authenticator)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actorID, ok := ActorID(r.Context())
		if !ok || actorID != 42 {
			t.Errorf("ActorID() = %d, %t", actorID, ok)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	t.Run("valid bearer token", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/v1/meetings", nil)
		request.Header.Set("Authorization", "Bearer valid-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Errorf("status = %d, want %d", response.Code, http.StatusNoContent)
		}
	})
	for _, header := range []string{"", "Bearer", "Bearer invalid-token", "Basic valid-token", "Bearer two tokens"} {
		t.Run("reject "+header, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/v1/meetings", nil)
			request.Header.Set("Authorization", header)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want %d", response.Code, http.StatusUnauthorized)
			}
		})
	}
}

type authenticatorFunc func(context.Context, string) (domain.Session, error)

func (f authenticatorFunc) Authenticate(ctx context.Context, token string) (domain.Session, error) {
	return f(ctx, token)
}
