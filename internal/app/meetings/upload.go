package meetings

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
)

type CreateUploadRequest struct {
	IdempotencyKey string
	FileName       string
	FileSize       int64
	ChecksumSHA256 []byte
}

type UploadStore interface {
	CreateUpload(context.Context, domain.UploadSession) (domain.UploadSession, error)
	UploadByID(context.Context, int64, int64) (domain.UploadSession, error)
	PartByNumber(context.Context, int64, int64, int) (domain.UploadPart, error)
	SavePart(context.Context, int64, domain.UploadPart) (domain.UploadPart, error)
	ListParts(context.Context, int64, int64) ([]domain.UploadPart, error)
	CompleteUpload(context.Context, int64, int64, string, time.Time) (domain.CompletionResult, error)
	RecordAssembly(context.Context, domain.CompletionResult, ports.AudioArtifact) error
	ExpireUploads(context.Context, time.Time) ([]domain.UploadSession, error)
}

type UploadService struct {
	store         UploadStore
	storage       ports.AudioStorage
	maxFileSize   int64
	partSize      int64
	ttl           time.Duration
	now           func() time.Time
	assemblyQueue chan domain.CompletionResult
}

func NewUploadService(store UploadStore, storage ports.AudioStorage, maxFileSize, partSize int64, ttl time.Duration, options ...UploadOption) *UploadService {
	service := &UploadService{
		store:         store,
		storage:       storage,
		maxFileSize:   maxFileSize,
		partSize:      partSize,
		ttl:           ttl,
		now:           time.Now,
		assemblyQueue: make(chan domain.CompletionResult, 128),
	}
	for _, option := range options {
		option(service)
	}
	return service
}

func (s *UploadService) CreateUpload(ctx context.Context, ownerID int64, request CreateUploadRequest) (domain.UploadSession, error) {
	request.IdempotencyKey = strings.TrimSpace(request.IdempotencyKey)
	request.FileName = strings.TrimSpace(request.FileName)
	if ownerID <= 0 || request.IdempotencyKey == "" || len(request.IdempotencyKey) > 128 || request.FileName == "" || len(request.FileName) > 255 {
		return domain.UploadSession{}, fmt.Errorf("%w: invalid owner, idempotency key, or file name", domain.ErrInvalidUpload)
	}
	if request.FileSize <= 0 || len(request.ChecksumSHA256) != 32 || s.partSize <= 0 {
		return domain.UploadSession{}, fmt.Errorf("%w: invalid file size or checksum", domain.ErrInvalidUpload)
	}
	if request.FileSize > s.maxFileSize {
		return domain.UploadSession{}, ports.ErrFileTooLarge
	}
	partCount := int((request.FileSize + s.partSize - 1) / s.partSize)
	if partCount > 128 {
		return domain.UploadSession{}, fmt.Errorf("%w: too many parts", domain.ErrInvalidUpload)
	}
	now := s.now()
	session, err := s.store.CreateUpload(ctx, domain.UploadSession{
		OwnerID:        ownerID,
		IdempotencyKey: request.IdempotencyKey,
		FileName:       request.FileName,
		FileSize:       request.FileSize,
		PartSize:       s.partSize,
		PartCount:      partCount,
		ChecksumSHA256: request.ChecksumSHA256,
		Status:         domain.UploadOpen,
		ExpiresAt:      now.Add(s.ttl),
		CreatedAt:      now,
		UpdatedAt:      now,
	})
	if err != nil {
		logMeetingStoreError(ctx, "create_upload")
		return domain.UploadSession{}, fmt.Errorf("create upload: %w", err)
	}
	logging.FromContext(ctx).Info("upload created",
		zap.String("component", "upload"),
		zap.Int64("owner_id", ownerID),
		zap.Int64("upload_id", session.ID),
		zap.Int64("file_size", session.FileSize),
		zap.Int("part_count", session.PartCount),
	)
	return session, nil
}

func (s *UploadService) PutPart(ctx context.Context, ownerID, uploadID int64, partNumber int, checksum []byte, source io.Reader) (domain.UploadPart, error) {
	session, err := s.store.UploadByID(ctx, ownerID, uploadID)
	if err != nil {
		logMeetingStoreError(ctx, "find_upload")
		return domain.UploadPart{}, fmt.Errorf("find upload: %w", err)
	}
	if session.Status == domain.UploadExpired || !s.now().Before(session.ExpiresAt) {
		return domain.UploadPart{}, domain.ErrUploadExpired
	}
	if session.Status != domain.UploadOpen || partNumber < 1 || partNumber > session.PartCount || len(checksum) != 32 {
		return domain.UploadPart{}, domain.ErrUploadConflict
	}
	existing, err := s.store.PartByNumber(ctx, ownerID, uploadID, partNumber)
	if err == nil {
		if !bytes.Equal(existing.ChecksumSHA256, checksum) {
			return domain.UploadPart{}, domain.ErrUploadConflict
		}
		return existing, nil
	}
	if !errors.Is(err, domain.ErrUploadNotFound) {
		logMeetingStoreError(ctx, "find_upload_part")
		return domain.UploadPart{}, fmt.Errorf("find upload part: %w", err)
	}
	expectedSize := session.PartSize
	if partNumber == session.PartCount {
		expectedSize = session.FileSize - int64(partNumber-1)*session.PartSize
	}
	artifact, err := s.storage.WritePart(ctx, uploadID, partNumber, source, expectedSize)
	if err != nil {
		return domain.UploadPart{}, fmt.Errorf("store upload part: %w", err)
	}
	if !bytes.Equal(artifact.SHA256, checksum) {
		_ = s.storage.DeletePart(ctx, uploadID, partNumber)
		return domain.UploadPart{}, domain.ErrChecksumMismatch
	}
	part, err := s.store.SavePart(ctx, ownerID, domain.UploadPart{
		UploadID:       uploadID,
		PartNumber:     partNumber,
		Size:           artifact.Size,
		ChecksumSHA256: checksum,
		Path:           artifact.Path,
		CreatedAt:      s.now(),
	})
	if err != nil {
		_ = s.storage.DeletePart(ctx, uploadID, partNumber)
		logMeetingStoreError(ctx, "save_upload_part")
		return domain.UploadPart{}, fmt.Errorf("save upload part: %w", err)
	}
	logging.FromContext(ctx).Debug("upload part stored",
		zap.String("component", "upload"),
		zap.Int64("owner_id", ownerID),
		zap.Int64("upload_id", uploadID),
		zap.Int("part_number", partNumber),
		zap.Int64("size", part.Size),
	)
	return part, nil
}

func logMeetingStoreError(ctx context.Context, operation string) {
	logging.FromContext(ctx).Error("meeting storage failed",
		zap.String("component", "meetings"),
		zap.String("operation", operation),
		zap.String("reason_code", "storage_failed"),
	)
}
