package domain

import (
	"errors"
	"time"
)

var ErrSummaryConflict = errors.New("summary part conflict")

type SummaryPart struct {
	JobID       int64
	Round       int
	PartNumber  int
	SourceStart int64
	SourceEnd   int64
	Text        string
	Provider    string
	Model       string
	CreatedAt   time.Time
}
