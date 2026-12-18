package meetings

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type MeetingReader interface {
	MeetingDetails(context.Context, int64, int64) (domain.MeetingDetails, error)
}

type FragmentSearcher interface {
	SearchMeetingFragments(context.Context, int64, int64, string, int) ([]string, error)
}

type ChatService struct {
	catalog       MeetingReader
	search        FragmentSearcher
	llm           ports.LLMClient
	contextBytes  int
	fragmentLimit int
}

func NewChatService(catalog MeetingReader, search FragmentSearcher, llm ports.LLMClient, contextBytes, fragmentLimit int) (*ChatService, error) {
	if contextBytes <= 0 || fragmentLimit <= 0 {
		return nil, fmt.Errorf("chat context budget and fragment limit must be positive")
	}
	return &ChatService{catalog: catalog, search: search, llm: llm, contextBytes: contextBytes, fragmentLimit: fragmentLimit}, nil
}

func (s *ChatService) BuildContext(ctx context.Context, ownerID, meetingID int64, question string) (string, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return "", domain.ErrInvalidQuestion
	}
	details, err := s.catalog.MeetingDetails(ctx, ownerID, meetingID)
	if err != nil {
		return "", fmt.Errorf("get meeting for question: %w", err)
	}
	if details.Meeting.OwnerID != ownerID {
		return "", domain.ErrMeetingNotFound
	}
	if details.Summary == nil {
		return "", domain.ErrMaterialNotReady
	}
	fragments, err := s.search.SearchMeetingFragments(ctx, ownerID, meetingID, question, s.fragmentLimit)
	if err != nil {
		return "", fmt.Errorf("find question context: %w", err)
	}
	var builder strings.Builder
	builder.WriteString("Summary:\n")
	builder.WriteString(details.Summary.Text)
	if len(fragments) > 0 {
		builder.WriteString("\n\nRelevant fragments:\n")
		for index, fragment := range fragments {
			if index > 0 {
				builder.WriteString("\n\n")
			}
			builder.WriteString(fragment)
		}
	}
	return fitUTF8(builder.String(), s.contextBytes), nil
}

func (s *ChatService) Ask(ctx context.Context, ownerID, meetingID int64, question string) (string, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return "", domain.ErrInvalidQuestion
	}
	contextText, err := s.BuildContext(ctx, ownerID, meetingID, question)
	if err != nil {
		return "", err
	}
	answer, err := s.llm.Answer(ctx, question, contextText)
	if err != nil {
		return "", fmt.Errorf("answer question: %w", err)
	}
	return answer, nil
}

func fitUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}
