package domain

import (
	"errors"
	"time"
)

var ErrInvalidSearch = errors.New("search query is empty")
var ErrInvalidQuestion = errors.New("question is empty")

type SearchResult struct {
	MeetingID int64
	CreatedAt time.Time
	Status    JobStatus
	Snippet   string
	Rank      float64
}
