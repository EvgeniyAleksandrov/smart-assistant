package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestCatalogNotReadyAndResourceHiding(t *testing.T) {
	authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
	service := &fakeCatalogService{err: domain.ErrMeetingNotFound}
	router := NewRouter(authService)
	MountCatalog(router, service, authService)
	foreign := performRequest(router, http.MethodGet, "/v1/meetings/1/status", "", "valid-token")
	missing := performRequest(router, http.MethodGet, "/v1/meetings/999/status", "", "valid-token")
	if foreign.Code != http.StatusNotFound || missing.Code != http.StatusNotFound || foreign.Body.String() != missing.Body.String() {
		t.Errorf("resource hiding responses differ: %d %q and %d %q", foreign.Code, foreign.Body.String(), missing.Code, missing.Body.String())
	}

	service.err = nil
	service.details = domain.MeetingDetails{Meeting: domain.Meeting{ID: 1, OwnerID: 7}, Job: domain.ProcessingJob{MeetingID: 1, Status: domain.JobRunning, Stage: domain.StageTranscribing}}
	for _, path := range []string{"/v1/meetings/1/transcript", "/v1/meetings/1/summary"} {
		response := performRequest(router, http.MethodGet, path, "", "valid-token")
		if response.Code != http.StatusConflict {
			t.Errorf("%s status = %d, body = %s, want 409", path, response.Code, response.Body.String())
		}
	}
}

func TestCatalogList(t *testing.T) {
	authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
	summary := "summary"
	service := &fakeCatalogService{items: []domain.MeetingListItem{{Meeting: domain.Meeting{ID: 1, OwnerID: 7, Name: "meeting"}, Status: domain.JobCompleted, Stage: domain.StageCompleted, Summary: &summary}}}
	router := NewRouter(authService)
	MountCatalog(router, service, authService)
	response := performRequest(router, http.MethodGet, "/v1/meetings", "", "valid-token")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if body := response.Body.String(); body == "[{}]" || len(body) == 0 {
		t.Errorf("empty list response: %s", body)
	}
}

func TestCatalogStatusDiagnostics(t *testing.T) {
	reasonCode := "permanent"
	reason := "speech recognition failed"
	tests := []struct {
		name       string
		status     domain.JobStatus
		wantReason bool
	}{
		{name: "failed", status: domain.JobFailed, wantReason: true},
		{name: "waiting", status: domain.JobWaiting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
			service := &fakeCatalogService{details: domain.MeetingDetails{Job: domain.ProcessingJob{
				MeetingID: 1, Status: tt.status, ReasonCode: &reasonCode, Reason: &reason,
			}}}
			router := NewRouter(authService)
			MountCatalog(router, service, authService)
			response := performRequest(router, http.MethodGet, "/v1/meetings/1/status", "", "valid-token")
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode status: %v", err)
			}
			gotReason, exists := payload["reason"]
			if exists != tt.wantReason {
				t.Errorf("reason presence = %v, want %v; body=%s", exists, tt.wantReason, response.Body.String())
			}
			if tt.wantReason && gotReason != reason {
				t.Errorf("reason = %v, want %q", gotReason, reason)
			}
			if payload["reason_code"] != reasonCode {
				t.Errorf("reason_code = %v, want %q", payload["reason_code"], reasonCode)
			}
		})
	}
}

type fakeCatalogService struct {
	items   []domain.MeetingListItem
	details domain.MeetingDetails
	err     error
}

func (s *fakeCatalogService) List(context.Context, int64, int) ([]domain.MeetingListItem, error) {
	return s.items, s.err
}

func (s *fakeCatalogService) Get(context.Context, int64, int64) (domain.MeetingDetails, error) {
	return s.details, s.err
}

func (s *fakeCatalogService) Status(context.Context, int64, int64) (domain.ProcessingJob, error) {
	return s.details.Job, s.err
}

func (s *fakeCatalogService) Transcription(context.Context, int64, int64) (domain.Transcription, error) {
	if s.details.Transcription == nil && s.err == nil {
		return domain.Transcription{}, domain.ErrMaterialNotReady
	}
	return *s.details.Transcription, s.err
}

func (s *fakeCatalogService) Summary(context.Context, int64, int64) (domain.Summary, error) {
	if s.details.Summary == nil && s.err == nil {
		return domain.Summary{}, domain.ErrMaterialNotReady
	}
	return *s.details.Summary, s.err
}
