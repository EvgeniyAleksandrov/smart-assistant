package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestAuthEndpoints(t *testing.T) {
	result := auth.Result{
		User:      domain.User{ID: 7, Login: "alice"},
		Token:     "returned-session-token",
		ExpiresAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	service := &fakeAuthService{result: result}
	router := NewRouter(service)

	t.Run("register created", func(t *testing.T) {
		response := performRequest(router, http.MethodPost, "/v1/auth/register", `{"login":"alice","password":"correct-horse"}`, "")
		if response.Code != http.StatusCreated {
			t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
		}
		body := response.Body.String()
		if !strings.Contains(body, `"token":"returned-session-token"`) || strings.Contains(body, "correct-horse") || strings.Contains(body, "password_hash") {
			t.Errorf("unsafe or incomplete register response: %s", body)
		}
	})

	t.Run("login OK", func(t *testing.T) {
		response := performRequest(router, http.MethodPost, "/v1/auth/login", `{"login":"alice","password":"correct-horse"}`, "")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
		}
	})

	for _, body := range []string{
		`{"login":"alice","password":"correct-horse","admin":true}`,
		`{"login":"alice","password":"short"}`,
		`{"login":"alice","password":"correct-horse"}{}`,
	} {
		t.Run("strict DTO", func(t *testing.T) {
			response := performRequest(router, http.MethodPost, "/v1/auth/register", body, "")
			if response.Code != http.StatusBadRequest {
				t.Errorf("status = %d for %s, want 400", response.Code, body)
			}
		})
	}

	t.Run("invalid credentials have identical response", func(t *testing.T) {
		service.err = domain.ErrInvalidCredentials
		unknownLogin := performRequest(router, http.MethodPost, "/v1/auth/login", `{"login":"nobody","password":"correct-horse"}`, "")
		wrongPassword := performRequest(router, http.MethodPost, "/v1/auth/login", `{"login":"alice","password":"wrong-password"}`, "")
		service.err = nil
		if unknownLogin.Code != http.StatusUnauthorized || wrongPassword.Code != http.StatusUnauthorized {
			t.Fatalf("statuses = %d and %d, want 401", unknownLogin.Code, wrongPassword.Code)
		}
		if unknownLogin.Body.String() != wrongPassword.Body.String() {
			t.Errorf("responses differ: %q and %q", unknownLogin.Body.String(), wrongPassword.Body.String())
		}
		if strings.Contains(unknownLogin.Body.String(), "correct-horse") || strings.Contains(wrongPassword.Body.String(), "wrong-password") {
			t.Error("response contains submitted password")
		}
	})

	t.Run("internal error is redacted", func(t *testing.T) {
		service.err = errors.New("postgres://user:secret@database/internal")
		response := performRequest(router, http.MethodPost, "/v1/auth/login", `{"login":"alice","password":"correct-horse"}`, "")
		service.err = nil
		if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "secret") {
			t.Errorf("status = %d, body = %s", response.Code, response.Body.String())
		}
	})

	t.Run("logout requires and uses current token", func(t *testing.T) {
		unauthorized := performRequest(router, http.MethodPost, "/v1/auth/logout", "", "")
		if unauthorized.Code != http.StatusUnauthorized {
			t.Errorf("unauthorized status = %d", unauthorized.Code)
		}
		response := performRequest(router, http.MethodPost, "/v1/auth/logout", "", "valid-token")
		if response.Code != http.StatusNoContent {
			t.Errorf("logout status = %d, body = %s", response.Code, response.Body.String())
		}
		if service.logoutToken != "valid-token" {
			t.Errorf("logout token = %q", service.logoutToken)
		}
	})
}

func performRequest(handler http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type fakeAuthService struct {
	result      auth.Result
	err         error
	logoutToken string
}

func (s *fakeAuthService) Register(context.Context, string, string) (auth.Result, error) {
	return s.result, s.err
}

func (s *fakeAuthService) Login(context.Context, string, string) (auth.Result, error) {
	return s.result, s.err
}

func (s *fakeAuthService) Logout(_ context.Context, token string) error {
	s.logoutToken = token
	return s.err
}

func (s *fakeAuthService) Authenticate(_ context.Context, token string) (domain.Session, error) {
	if token != "valid-token" {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	return domain.Session{UserID: s.result.User.ID}, nil
}
