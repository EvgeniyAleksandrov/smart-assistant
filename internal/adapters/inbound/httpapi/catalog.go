package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/go-chi/chi/v5"
)

type CatalogService interface {
	List(context.Context, int64, int) ([]domain.MeetingListItem, error)
	Get(context.Context, int64, int64) (domain.MeetingDetails, error)
	Status(context.Context, int64, int64) (domain.ProcessingJob, error)
	Transcription(context.Context, int64, int64) (domain.Transcription, error)
	Summary(context.Context, int64, int64) (domain.Summary, error)
}

type SearchService interface {
	Search(context.Context, int64, string, int) ([]domain.SearchResult, error)
}

func MountCatalog(router chi.Router, service CatalogService, authenticator Authenticator, searchServices ...SearchService) {
	var search SearchService
	if len(searchServices) > 0 {
		search = searchServices[0]
	}
	router.With(ActorMiddleware(authenticator)).Get("/v1/meetings", listMeetings(service, search))
	router.With(ActorMiddleware(authenticator)).Get("/v1/meetings/{id}", getMeeting(service))
	router.With(ActorMiddleware(authenticator)).Get("/v1/meetings/{id}/status", getMeetingStatus(service))
	router.With(ActorMiddleware(authenticator)).Get("/v1/meetings/{id}/transcript", getMeetingTranscript(service))
	router.With(ActorMiddleware(authenticator)).Get("/v1/meetings/{id}/summary", getMeetingSummary(service))
}

type meetingListItem struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Status    string    `json:"status"`
	Stage     string    `json:"stage"`
	Summary   *string   `json:"summary,omitempty"`
}

func listMeetings(service CatalogService, search SearchService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if query := r.URL.Query().Get("q"); query != "" {
			if search == nil {
				writeError(w, http.StatusInternalServerError, "search is unavailable")
				return
			}
			results, err := search.Search(r.Context(), actorID, query, limit)
			if err != nil {
				writeCatalogError(w, err)
				return
			}
			response := make([]struct {
				MeetingID int64     `json:"meeting_id"`
				CreatedAt time.Time `json:"created_at"`
				Status    string    `json:"status"`
				Snippet   string    `json:"snippet"`
				Rank      float64   `json:"rank"`
			}, 0, len(results))
			for _, result := range results {
				response = append(response, struct {
					MeetingID int64     `json:"meeting_id"`
					CreatedAt time.Time `json:"created_at"`
					Status    string    `json:"status"`
					Snippet   string    `json:"snippet"`
					Rank      float64   `json:"rank"`
				}{MeetingID: result.MeetingID, CreatedAt: result.CreatedAt, Status: string(result.Status), Snippet: result.Snippet, Rank: result.Rank})
			}
			writeJSON(w, http.StatusOK, response)
			return
		}
		items, err := service.List(r.Context(), actorID, limit)
		if err != nil {
			writeCatalogError(w, err)
			return
		}
		response := make([]meetingListItem, 0, len(items))
		for _, item := range items {
			response = append(response, meetingListItem{
				ID: item.Meeting.ID, Name: item.Meeting.Name, CreatedAt: item.Meeting.CreatedAt,
				Status: string(item.Status), Stage: string(item.Stage), Summary: item.Summary,
			})
		}
		writeJSON(w, http.StatusOK, response)
	}
}

func getMeeting(service CatalogService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		details, err := service.Get(r.Context(), actorID, meetingID(r))
		if err != nil {
			writeCatalogError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			ID               int64     `json:"id"`
			Name             string    `json:"name"`
			CreatedAt        time.Time `json:"created_at"`
			Status           string    `json:"status"`
			Stage            string    `json:"stage"`
			HasTranscription bool      `json:"has_transcription"`
			HasSummary       bool      `json:"has_summary"`
		}{
			ID: details.Meeting.ID, Name: details.Meeting.Name, CreatedAt: details.Meeting.CreatedAt,
			Status: string(details.Job.Status), Stage: string(details.Job.Stage),
			HasTranscription: details.Transcription != nil, HasSummary: details.Summary != nil,
		})
	}
}

func getMeetingStatus(service CatalogService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		job, err := service.Status(r.Context(), actorID, meetingID(r))
		if err != nil {
			writeCatalogError(w, err)
			return
		}
		reason := job.Reason
		if job.Status != domain.JobFailed {
			reason = nil
		}
		writeJSON(w, http.StatusOK, struct {
			MeetingID     int64      `json:"meeting_id"`
			Status        string     `json:"status"`
			Stage         string     `json:"stage"`
			Attempt       int        `json:"attempt"`
			ReasonCode    *string    `json:"reason_code,omitempty"`
			Reason        *string    `json:"reason,omitempty"`
			NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
			CreatedAt     time.Time  `json:"created_at"`
			UpdatedAt     time.Time  `json:"updated_at"`
		}{
			MeetingID: job.MeetingID, Status: string(job.Status), Stage: string(job.Stage), Attempt: job.Attempt,
			ReasonCode: job.ReasonCode, Reason: reason, NextAttemptAt: job.NextAttemptAt, CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
		})
	}
}

func getMeetingTranscript(service CatalogService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		transcription, err := service.Transcription(r.Context(), actorID, meetingID(r))
		if err != nil {
			writeCatalogError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Text     string `json:"text"`
			Language string `json:"language"`
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}{Text: transcription.Text, Language: transcription.Language, Provider: transcription.Provider, Model: transcription.Model})
	}
}

func getMeetingSummary(service CatalogService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		summary, err := service.Summary(r.Context(), actorID, meetingID(r))
		if err != nil {
			writeCatalogError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Text     string `json:"text"`
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}{Text: summary.Text, Provider: summary.Provider, Model: summary.Model})
	}
}

func meetingID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	return id
}

func writeCatalogError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrMeetingNotFound):
		writeError(w, http.StatusNotFound, "meeting not found")
	case errors.Is(err, domain.ErrMaterialNotReady):
		writeError(w, http.StatusConflict, "meeting material is not ready")
	case errors.Is(err, domain.ErrInvalidSearch):
		writeError(w, http.StatusBadRequest, "search query must not be empty")
	default:
		writeError(w, http.StatusInternalServerError, "meeting request failed")
	}
}
