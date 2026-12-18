package domain

import (
	"errors"
	"time"
)

var (
	ErrUploadNotFound   = errors.New("upload session not found")
	ErrUploadConflict   = errors.New("upload session conflict")
	ErrUploadExpired    = errors.New("upload session expired")
	ErrChecksumMismatch = errors.New("checksum mismatch")
	ErrInvalidUpload    = errors.New("invalid upload")
)

type UploadStatus string

const (
	UploadOpen      UploadStatus = "open"
	UploadCompleted UploadStatus = "completed"
	UploadExpired   UploadStatus = "expired"
)

type UploadSession struct {
	ID             int64
	OwnerID        int64
	IdempotencyKey string
	FileName       string
	FileSize       int64
	PartSize       int64
	PartCount      int
	ChecksumSHA256 []byte
	Status         UploadStatus
	CompletionKey  *string
	ExpiresAt      time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	CompletedAt    *time.Time
}

type UploadPart struct {
	UploadID       int64
	PartNumber     int
	Size           int64
	ChecksumSHA256 []byte
	Path           string
	CreatedAt      time.Time
}
