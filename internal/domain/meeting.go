package domain

import (
	"errors"
	"time"
)

var (
	ErrMeetingNotFound  = errors.New("meeting not found")
	ErrMaterialNotReady = errors.New("meeting material is not ready")
	ErrUploadIncomplete = errors.New("upload session is incomplete")
	ErrSourceMissing    = errors.New("source file is missing")
)

type Meeting struct {
	ID               int64
	OwnerID          int64
	UploadID         int64
	Name             string
	OriginalFileName string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type JobStatus string

type JobStage string

const (
	JobQueued    JobStatus = "queued"
	JobRunning   JobStatus = "running"
	JobWaiting   JobStatus = "waiting"
	JobCompleted JobStatus = "completed"
	JobFailed    JobStatus = "failed"

	StageAssembling   JobStage = "assembling"
	StageNormalizing  JobStage = "normalizing"
	StageTranscribing JobStage = "transcribing"
	StageSummarizing  JobStage = "summarizing"
	StageCompleted    JobStage = "completed"
	StageFailed       JobStage = "failed"
)

type ProcessingJob struct {
	ID                   int64
	MeetingID            int64
	Status               JobStatus
	Stage                JobStage
	Attempt              int
	TransientFailures    int
	ProviderWaitFailures int
	ReasonCode           *string
	Reason               *string
	NextAttemptAt        *time.Time
	ClaimID              *string
	LockedBy             *string
	LockedAt             *time.Time
	LeaseExpiresAt       *time.Time
	HeartbeatAt          *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

type CompletionResult struct {
	Upload  UploadSession
	Meeting Meeting
	Job     ProcessingJob
}

type AudioAsset struct {
	MeetingID int64
	Kind      string
	Path      string
	Size      int64
	SHA256    []byte
}

type TranscriptionPart struct {
	JobID        int64
	PartNumber   int
	StartSeconds float64
	EndSeconds   float64
	Path         string
	Text         *string
	Language     string
	Provider     string
	Model        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type Transcription struct {
	MeetingID int64
	Text      string
	Language  string
	Provider  string
	Model     string
	CreatedAt time.Time
}

type Summary struct {
	MeetingID int64
	Text      string
	Provider  string
	Model     string
	CreatedAt time.Time
}

type PipelineState struct {
	Completion     CompletionResult
	OriginalPath   string
	NormalizedPath string
	Transcription  *Transcription
	Summary        *Summary
}

type ProviderState struct {
	Provider     string
	BlockedUntil *time.Time
	ReasonCode   *string
	UpdatedAt    time.Time
}

type MeetingListItem struct {
	Meeting Meeting
	Status  JobStatus
	Stage   JobStage
	Summary *string
}

type MeetingDetails struct {
	Meeting       Meeting
	Job           ProcessingJob
	Transcription *Transcription
	Summary       *Summary
}
