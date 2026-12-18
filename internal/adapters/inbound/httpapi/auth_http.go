package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/go-playground/validator/v10"
)

type AuthService interface {
	Authenticator
	Register(context.Context, string, string) (auth.Result, error)
	Login(context.Context, string, string) (auth.Result, error)
	Logout(context.Context, string) error
}

func NewRouter(service AuthService) *chi.Mux {
	router := chi.NewRouter()
	router.Route("/v1/auth", func(r chi.Router) {
		r.Post("/register", authRegister(service))
		r.Post("/login", authLogin(service))
		r.With(ActorMiddleware(service)).Post("/logout", authLogout(service))
	})
	return router
}

type credentialsRequest struct {
	Login    string `json:"login" validate:"required,min=3,max=64"`
	Password string `json:"password" validate:"required,min=8,max=128"`
}

type authResponse struct {
	UserID    int64     `json:"user_id"`
	Login     string    `json:"login"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func authRegister(service AuthService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request credentialsRequest
		if !decodeAndValidate(w, r, &request) {
			return
		}
		result, err := service.Register(r.Context(), request.Login, request.Password)
		if err != nil {
			switch {
			case errors.Is(err, domain.ErrLoginTaken):
				writeError(w, http.StatusConflict, "login is already taken")
			default:
				writeError(w, http.StatusBadRequest, "registration failed")
			}
			return
		}
		writeJSON(w, http.StatusCreated, newAuthResponse(result))
	}
}

func authLogin(service AuthService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request credentialsRequest
		if !decodeAndValidate(w, r, &request) {
			return
		}
		result, err := service.Login(r.Context(), request.Login, request.Password)
		if err != nil {
			if errors.Is(err, domain.ErrInvalidCredentials) {
				writeError(w, http.StatusUnauthorized, domain.ErrInvalidCredentials.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "login failed")
			return
		}
		writeJSON(w, http.StatusOK, newAuthResponse(result))
	}
}

func authLogout(service AuthService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, _ := bearerToken(r.Header.Get("Authorization"))
		if err := service.Logout(r.Context(), token); err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func newAuthResponse(result auth.Result) authResponse {
	return authResponse{
		UserID:    result.User.ID,
		Login:     result.User.Login,
		Token:     result.Token,
		ExpiresAt: result.ExpiresAt,
	}
}

func decodeAndValidate(w http.ResponseWriter, r *http.Request, destination any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request must contain one JSON object")
		return false
	}
	if err := validator.New(validator.WithRequiredStructEnabled()).Struct(destination); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request fields")
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
