package meetings

import (
	"context"
	"errors"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type CatalogStore interface {
	ListMeetings(context.Context, int64, int) ([]domain.MeetingListItem, error)
	MeetingDetails(context.Context, int64, int64) (domain.MeetingDetails, error)
}

type CatalogService struct {
	store CatalogStore
}

func NewCatalogService(store CatalogStore) *CatalogService {
	return &CatalogService{store: store}
}

func (s *CatalogService) List(ctx context.Context, ownerID int64, limit int) ([]domain.MeetingListItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	items, err := s.store.ListMeetings(ctx, ownerID, limit)
	if err != nil {
		logging.FromContext(ctx).Error("meeting storage failed",
			zap.String("component", "meetings"),
			zap.String("operation", "list_meetings"),
			zap.Int64("owner_id", ownerID),
			zap.String("reason_code", "storage_failed"),
		)
		return nil, fmt.Errorf("list meetings: %w", err)
	}
	owned := make([]domain.MeetingListItem, 0, len(items))
	for _, item := range items {
		if item.Meeting.OwnerID == ownerID {
			owned = append(owned, item)
		}
	}
	return owned, nil
}

func (s *CatalogService) Get(ctx context.Context, ownerID, meetingID int64) (domain.MeetingDetails, error) {
	details, err := s.store.MeetingDetails(ctx, ownerID, meetingID)
	if err != nil {
		if !errors.Is(err, domain.ErrMeetingNotFound) {
			logging.FromContext(ctx).Error("meeting storage failed",
				zap.String("component", "meetings"),
				zap.String("operation", "get_meeting"),
				zap.Int64("owner_id", ownerID),
				zap.Int64("meeting_id", meetingID),
				zap.String("reason_code", "storage_failed"),
			)
		}
		return domain.MeetingDetails{}, fmt.Errorf("get meeting: %w", err)
	}
	if details.Meeting.OwnerID != ownerID {
		return domain.MeetingDetails{}, domain.ErrMeetingNotFound
	}
	return details, nil
}

func (s *CatalogService) Status(ctx context.Context, ownerID, meetingID int64) (domain.ProcessingJob, error) {
	details, err := s.Get(ctx, ownerID, meetingID)
	if err != nil {
		return domain.ProcessingJob{}, err
	}
	return details.Job, nil
}

func (s *CatalogService) Transcription(ctx context.Context, ownerID, meetingID int64) (domain.Transcription, error) {
	details, err := s.Get(ctx, ownerID, meetingID)
	if err != nil {
		return domain.Transcription{}, err
	}
	if details.Transcription == nil {
		return domain.Transcription{}, domain.ErrMaterialNotReady
	}
	return *details.Transcription, nil
}

func (s *CatalogService) Summary(ctx context.Context, ownerID, meetingID int64) (domain.Summary, error) {
	details, err := s.Get(ctx, ownerID, meetingID)
	if err != nil {
		return domain.Summary{}, err
	}
	if details.Summary == nil {
		return domain.Summary{}, domain.ErrMaterialNotReady
	}
	return *details.Summary, nil
}
