package httpapi

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/go-chi/chi/v5"
)

type UploadService interface {
	CreateUpload(context.Context, int64, meetings.CreateUploadRequest) (domain.UploadSession, error)
	PutPart(context.Context, int64, int64, int, []byte, io.Reader) (domain.UploadPart, error)
	UploadState(context.Context, int64, int64) (meetings.UploadState, error)
	CompleteUpload(context.Context, int64, int64, string) (domain.CompletionResult, error)
}

func MountUploads(router chi.Router, service UploadService, authenticator Authenticator) {
	router.With(ActorMiddleware(authenticator)).Post("/v1/uploads", createUpload(service))
	router.With(ActorMiddleware(authenticator)).Get("/v1/uploads/{id}", getUploadState(service))
	router.With(ActorMiddleware(authenticator)).Post("/v1/uploads/{id}/complete", completeUpload(service))
	router.With(ActorMiddleware(authenticator)).Put("/v1/uploads/{id}/parts/{number}", putUploadPart(service))
}

type createUploadRequest struct {
	FileName       string `json:"file_name" validate:"required,max=255"`
	FileSize       int64  `json:"file_size" validate:"required,min=1"`
	ChecksumSHA256 string `json:"checksum_sha256" validate:"required,hexadecimal,len=64"`
}

type uploadResponse struct {
	ID             int64     `json:"id"`
	FileName       string    `json:"file_name"`
	FileSize       int64     `json:"file_size"`
	PartSize       int64     `json:"part_size"`
	PartCount      int       `json:"part_count"`
	ChecksumSHA256 string    `json:"checksum_sha256"`
	Status         string    `json:"status"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type partResponse struct {
	UploadID       int64  `json:"upload_id"`
	PartNumber     int    `json:"part_number"`
	Size           int64  `json:"size"`
	ChecksumSHA256 string `json:"checksum_sha256"`
}

func createUpload(service UploadService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		var request createUploadRequest
		if !decodeAndValidate(w, r, &request) {
			return
		}
		checksum, err := hex.DecodeString(request.ChecksumSHA256)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid checksum")
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			writeError(w, http.StatusBadRequest, "Idempotency-Key is required")
			return
		}
		session, err := service.CreateUpload(r.Context(), actorID, meetings.CreateUploadRequest{
			IdempotencyKey: key,
			FileName:       request.FileName,
			FileSize:       request.FileSize,
			ChecksumSHA256: checksum,
		})
		if err != nil {
			writeUploadError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, uploadResponse{
			ID:             session.ID,
			FileName:       session.FileName,
			FileSize:       session.FileSize,
			PartSize:       session.PartSize,
			PartCount:      session.PartCount,
			ChecksumSHA256: hex.EncodeToString(session.ChecksumSHA256),
			Status:         string(session.Status),
			ExpiresAt:      session.ExpiresAt,
		})
	}
}

func getUploadState(service UploadService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		uploadID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
		if err != nil || uploadID <= 0 {
			writeError(w, http.StatusNotFound, "upload session not found")
			return
		}
		state, err := service.UploadState(r.Context(), actorID, uploadID)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			uploadResponse
			ConfirmedParts []int `json:"confirmed_parts"`
		}{
			uploadResponse: uploadResponse{
				ID:             state.Session.ID,
				FileName:       state.Session.FileName,
				FileSize:       state.Session.FileSize,
				PartSize:       state.Session.PartSize,
				PartCount:      state.Session.PartCount,
				ChecksumSHA256: hex.EncodeToString(state.Session.ChecksumSHA256),
				Status:         string(state.Session.Status),
				ExpiresAt:      state.Session.ExpiresAt,
			},
			ConfirmedParts: state.ConfirmedParts,
		})
	}
}

func completeUpload(service UploadService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		uploadID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
		if err != nil || uploadID <= 0 {
			writeError(w, http.StatusNotFound, "upload session not found")
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			writeError(w, http.StatusBadRequest, "Idempotency-Key is required")
			return
		}
		result, err := service.CompleteUpload(r.Context(), actorID, uploadID, key)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, struct {
			MeetingID int64 `json:"meeting_id"`
			JobID     int64 `json:"job_id"`
		}{MeetingID: result.Meeting.ID, JobID: result.Job.ID})
	}
}

func putUploadPart(service UploadService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, _ := ActorID(r.Context())
		uploadID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
		if err != nil || uploadID <= 0 {
			writeError(w, http.StatusNotFound, "upload session not found")
			return
		}
		partNumber, err := strconv.Atoi(chi.URLParam(r, "number"))
		if err != nil || partNumber <= 0 {
			writeError(w, http.StatusBadRequest, "invalid part number")
			return
		}
		checksum, err := hex.DecodeString(r.Header.Get("X-Checksum-SHA256"))
		if err != nil || len(checksum) != 32 {
			writeError(w, http.StatusBadRequest, "X-Checksum-SHA256 must contain a SHA-256 hex digest")
			return
		}
		part, err := service.PutPart(r.Context(), actorID, uploadID, partNumber, checksum, r.Body)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, partResponse{
			UploadID:       part.UploadID,
			PartNumber:     part.PartNumber,
			Size:           part.Size,
			ChecksumSHA256: hex.EncodeToString(part.ChecksumSHA256),
		})
	}
}

func writeUploadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrUploadNotFound):
		writeError(w, http.StatusNotFound, "upload session not found")
	case errors.Is(err, ports.ErrFileTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file exceeds size limit")
	case errors.Is(err, ports.ErrUnexpectedFileSize):
		writeError(w, http.StatusUnprocessableEntity, "file has unexpected size")
	case errors.Is(err, domain.ErrUploadConflict), errors.Is(err, domain.ErrUploadExpired), errors.Is(err, domain.ErrChecksumMismatch), errors.Is(err, domain.ErrUploadIncomplete):
		writeError(w, http.StatusConflict, "upload session conflict")
	case errors.Is(err, domain.ErrInvalidUpload):
		writeError(w, http.StatusBadRequest, "invalid upload")
	default:
		writeError(w, http.StatusInternalServerError, "upload failed")
	}
}
