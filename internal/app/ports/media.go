package ports

import (
	"context"
	"time"
)

type MediaInfo struct {
	Container  string
	Codec      string
	TrackCount int
	Duration   time.Duration
	SampleRate int
	Channels   int
}

type MediaProcessor interface {
	Probe(context.Context, string) (MediaInfo, error)
	Normalize(context.Context, string, string) (MediaInfo, error)
}
