package chat_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/memorychat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/chat"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/google/uuid"
)

func TestSubmitValidatesMeetingWithoutCallingLLM(t *testing.T) {
	materials := &fakeMaterials{details: domain.MeetingDetails{
		Meeting: domain.Meeting{ID: 11, OwnerID: 7},
		Summary: &domain.Summary{Text: "summary"},
	}, fragments: []string{"fragment"}}
	llm := llmmock.New()
	builder, err := meetings.NewChatService(materials, materials, llm, 1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	store := memorychat.New()
	service, err := chat.NewService(store, builder, llm, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	request, err := service.Submit(context.Background(), 7, 11, "  question  ")
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if _, err := uuid.Parse(string(request.ID)); err != nil || request.Status != domain.ChatQueued || request.Question != "question" {
		t.Errorf("Submit() = %+v, UUID error = %v", request, err)
	}
	if llm.Calls() != 0 {
		t.Errorf("LLM calls after submit = %d, want 0", llm.Calls())
	}
	got, err := service.Result(context.Background(), 7, request.ID)
	if err != nil || got.ID != request.ID {
		t.Errorf("Result() = %+v, %v", got, err)
	}

	materials.err = domain.ErrMeetingNotFound
	if _, err := service.Submit(context.Background(), 8, 11, "question"); !errors.Is(err, domain.ErrMeetingNotFound) {
		t.Errorf("foreign Submit() error = %v", err)
	}
	materials.err = nil
	materials.details.Summary = nil
	if _, err := service.Submit(context.Background(), 7, 11, "question"); !errors.Is(err, domain.ErrMaterialNotReady) {
		t.Errorf("not ready Submit() error = %v", err)
	}
	if _, err := service.Submit(context.Background(), 7, 11, " "); !errors.Is(err, domain.ErrInvalidQuestion) {
		t.Errorf("empty Submit() error = %v", err)
	}
	if llm.Calls() != 0 {
		t.Errorf("LLM called for rejected submissions: %d", llm.Calls())
	}
}

type fakeMaterials struct {
	details   domain.MeetingDetails
	fragments []string
	err       error
}

func (f *fakeMaterials) MeetingDetails(context.Context, int64, int64) (domain.MeetingDetails, error) {
	return f.details, f.err
}

func (f *fakeMaterials) SearchMeetingFragments(context.Context, int64, int64, string, int) ([]string, error) {
	return f.fragments, f.err
}
