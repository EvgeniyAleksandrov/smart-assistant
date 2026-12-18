package meetings

import (
	"context"
	"fmt"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type SearchStore interface {
	SearchFTS(context.Context, int64, string, int) ([]domain.SearchResult, error)
	SearchSubstring(context.Context, int64, string, string, int) ([]domain.SearchResult, error)
	SearchMeetingFragments(context.Context, int64, int64, string, int) ([]string, error)
}

type SearchService struct {
	store SearchStore
}

func NewSearchService(store SearchStore) *SearchService {
	return &SearchService{store: store}
}

func (s *SearchService) Search(ctx context.Context, ownerID int64, query string, limit int) ([]domain.SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, domain.ErrInvalidSearch
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	results, err := s.store.SearchFTS(ctx, ownerID, query, limit)
	if err != nil {
		logging.FromContext(ctx).Error("meeting storage failed",
			zap.String("component", "meetings"),
			zap.String("operation", "search_full_text"),
			zap.Int64("owner_id", ownerID),
			zap.String("reason_code", "storage_failed"),
		)
		return nil, fmt.Errorf("full-text search: %w", err)
	}
	if len(results) > 0 {
		return results, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(query))
	results, err = s.store.SearchSubstring(ctx, ownerID, query, escaped, limit)
	if err != nil {
		logging.FromContext(ctx).Error("meeting storage failed",
			zap.String("component", "meetings"),
			zap.String("operation", "search_substring"),
			zap.Int64("owner_id", ownerID),
			zap.String("reason_code", "storage_failed"),
		)
		return nil, fmt.Errorf("substring search: %w", err)
	}
	return results, nil
}
