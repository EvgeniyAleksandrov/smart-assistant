package meetings

import (
	"context"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func (s *UploadService) DeleteNormalized(ctx context.Context, state domain.PipelineState) error {
	return s.storage.DeleteNormalized(ctx, state.Completion.Meeting.ID)
}
