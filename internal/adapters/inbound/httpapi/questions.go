package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/go-chi/chi/v5"
)

type ChatService interface {
	Submit(context.Context, int64, int64, string) (domain.ChatRequest, error)
	Result(context.Context, int64, domain.ChatRequestID) (domain.ChatRequest, error)
	Ack(context.Context, int64, domain.ChatRequestID) error
}

func MountChat(router chi.Router, service ChatService, authenticator Authenticator) {
	router.With(ActorMiddleware(authenticator)).Post("/v1/meetings/{id}/questions", submitChatRequest(service))
	router.With(ActorMiddleware(authenticator)).Get("/v1/chat-requests/{id}", getChatRequest(service))
	router.With(ActorMiddleware(authenticator)).Post("/v1/chat-requests/{id}/ack", ackChatRequest(service))
}

type chatResponse struct {
	RequestID     domain.ChatRequestID `json:"request_id"`
	Status        domain.ChatStatus    `json:"status"`
	Answer        string               `json:"answer,omitempty"`
	ReasonCode    *string              `json:"reason_code,omitempty"`
	Reason        *string              `json:"reason,omitempty"`
	Attempt       int                  `json:"attempt"`
	NextAttemptAt *time.Time           `json:"next_attempt_at,omitempty"`
	CreatedAt     time.Time            `json:"created_at"`
	UpdatedAt     time.Time            `json:"updated_at"`
	ResultReadyAt *time.Time           `json:"result_ready_at,omitempty"`
	ExpiresAt     *time.Time           `json:"expires_at,omitempty"`
}

func submitChatRequest(service ChatService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		var request struct {
			Question string `json:"question" validate:"required,min=1,max=4000"`
		}
		if !decodeAndValidate(w, r, &request) {
			return
		}
		created, err := service.Submit(r.Context(), actorID, meetingID(r), request.Question)
		if err != nil {
			switch {
			case errors.Is(err, domain.ErrMeetingNotFound):
				writeError(w, http.StatusNotFound, "meeting not found")
			case errors.Is(err, domain.ErrMaterialNotReady):
				writeError(w, http.StatusConflict, "meeting material is not ready")
			case errors.Is(err, domain.ErrInvalidQuestion):
				writeError(w, http.StatusBadRequest, "question must not be empty")
			default:
				writeError(w, http.StatusServiceUnavailable, "question answering is temporarily unavailable")
			}
			return
		}
		writeJSON(w, http.StatusAccepted, newChatResponse(created))
	}
}

func getChatRequest(service ChatService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		request, err := service.Result(r.Context(), actorID, chatRequestID(r))
		if err != nil {
			writeChatError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, newChatResponse(request))
	}
}

func ackChatRequest(service ChatService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		if err := service.Ack(r.Context(), actorID, chatRequestID(r)); err != nil {
			writeChatError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeChatError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrChatRequestNotFound):
		writeError(w, http.StatusNotFound, "chat request not found")
	case errors.Is(err, domain.ErrChatResultNotReady):
		writeError(w, http.StatusConflict, "chat result is not ready")
	default:
		writeError(w, http.StatusInternalServerError, "chat request failed")
	}
}

func newChatResponse(request domain.ChatRequest) chatResponse {
	return chatResponse{
		RequestID: request.ID, Status: request.Status, Answer: request.Answer,
		ReasonCode: request.ReasonCode, Reason: request.Reason, Attempt: request.Attempt,
		NextAttemptAt: request.NextAttemptAt, CreatedAt: request.CreatedAt, UpdatedAt: request.UpdatedAt,
		ResultReadyAt: request.ResultReadyAt, ExpiresAt: request.ExpiresAt,
	}
}

func chatRequestID(r *http.Request) domain.ChatRequestID {
	return domain.ChatRequestID(chi.URLParam(r, "id"))
}
