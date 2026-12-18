package meetings

import (
	"context"
	"fmt"
	"sort"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type UploadState struct {
	Session        domain.UploadSession
	ConfirmedParts []int
}

func (s *UploadService) UploadState(ctx context.Context, ownerID, uploadID int64) (UploadState, error) {
	session, err := s.store.UploadByID(ctx, ownerID, uploadID)
	if err != nil {
		logging.FromContext(ctx).Error("meeting storage failed",
			zap.String("component", "meetings"),
			zap.String("operation", "find_upload"),
			zap.Int64("owner_id", ownerID),
			zap.Int64("upload_id", uploadID),
			zap.String("reason_code", "storage_failed"),
		)
		return UploadState{}, fmt.Errorf("find upload: %w", err)
	}
	parts, err := s.store.ListParts(ctx, ownerID, uploadID)
	if err != nil {
		logging.FromContext(ctx).Error("meeting storage failed",
			zap.String("component", "meetings"),
			zap.String("operation", "list_upload_parts"),
			zap.Int64("owner_id", ownerID),
			zap.Int64("upload_id", uploadID),
			zap.String("reason_code", "storage_failed"),
		)
		return UploadState{}, fmt.Errorf("list upload parts: %w", err)
	}
	confirmed := make([]int, 0, len(parts))
	for _, part := range parts {
		confirmed = append(confirmed, part.PartNumber)
	}
	sort.Ints(confirmed)
	return UploadState{Session: session, ConfirmedParts: confirmed}, nil
}
