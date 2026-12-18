package meetings

import (
	"context"
	"errors"
	"testing"
	"unicode/utf8"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestChatContextBudgetAndOwnership(t *testing.T) {
	store := &fakeChatStore{details: domain.MeetingDetails{
		Meeting: domain.Meeting{ID: 11, OwnerID: 7},
		Summary: &domain.Summary{Text: "Краткая выжимка встречи"},
	}, fragments: []string{"Первый релевантный фрагмент", "Второй релевантный фрагмент"}}
	llm := llmmock.New()
	service, err := NewChatService(store, store, llm, 64, 2)
	if err != nil {
		t.Fatalf("NewChatService() error = %v", err)
	}
	contextText, err := service.BuildContext(context.Background(), 7, 11, "Что решили?")
	if err != nil {
		t.Fatalf("BuildContext() error = %v", err)
	}
	if len(contextText) > 64 || !utf8.ValidString(contextText) {
		t.Errorf("context exceeds budget or is invalid UTF-8: len=%d text=%q", len(contextText), contextText)
	}
	if store.ownerID != 7 || store.meetingID != 11 {
		t.Errorf("queried wrong meeting: owner=%d meeting=%d", store.ownerID, store.meetingID)
	}
	if _, err := service.Ask(context.Background(), 7, 11, "Что решили?"); err != nil {
		t.Fatalf("Ask() error = %v", err)
	}
	if llm.Calls() != 1 {
		t.Errorf("LLM calls = %d, want 1", llm.Calls())
	}

	store.err = domain.ErrMeetingNotFound
	if _, err := service.Ask(context.Background(), 7, 999, "Что решили?"); !errors.Is(err, domain.ErrMeetingNotFound) {
		t.Errorf("foreign Ask() error = %v, want ErrMeetingNotFound", err)
	}
	if llm.Calls() != 1 {
		t.Error("LLM called for foreign meeting")
	}
}

type fakeChatStore struct {
	details   domain.MeetingDetails
	fragments []string
	err       error
	ownerID   int64
	meetingID int64
}

func (s *fakeChatStore) MeetingDetails(_ context.Context, ownerID, meetingID int64) (domain.MeetingDetails, error) {
	s.ownerID = ownerID
	s.meetingID = meetingID
	return s.details, s.err
}

func (s *fakeChatStore) SearchMeetingFragments(_ context.Context, ownerID, meetingID int64, _ string, _ int) ([]string, error) {
	s.ownerID = ownerID
	s.meetingID = meetingID
	return s.fragments, s.err
}
