//go:build integration

package ffmpeg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestExampleFixturesNormalize(t *testing.T) {
	requireFFmpeg(t)
	processor := newTestProcessor(t)
	for _, name := range []string{"valid-meeting.wav", "valid-other.mp3", "valid-video.mp4"} {
		t.Run(name, func(t *testing.T) {
			input := exampleFixturePath(name)
			probe, err := processor.Probe(context.Background(), input)
			if err != nil {
				t.Fatalf("Probe() error = %v", err)
			}
			if name == "valid-video.mp4" && (probe.TrackCount != 3 || probe.SampleRate != 44100) {
				t.Fatalf("video streams = %+v, want video and first 44.1 kHz audio track", probe)
			}
			output := filepath.Join(t.TempDir(), "normalized.wav")
			info, err := processor.Normalize(context.Background(), input, output)
			if err != nil {
				t.Fatalf("Normalize() error = %v", err)
			}
			if info.Codec != "pcm_s16le" || info.SampleRate != 16000 || info.Channels != 1 || info.TrackCount != 1 {
				t.Errorf("normalized media info = %+v", info)
			}
			if stat, err := os.Stat(output); err != nil || stat.Size() == 0 {
				t.Errorf("normalized output: stat=%v err=%v", stat, err)
			}
		})
	}
}

func TestBrokenExampleFixturesAreRejected(t *testing.T) {
	requireFFmpeg(t)
	processor := newTestProcessor(t)
	for _, name := range []string{"broken-not-audio.wav", "broken-truncated.mp3"} {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "normalized.wav")
			if _, err := processor.Normalize(context.Background(), exampleFixturePath(name), output); !errors.Is(err, domain.ErrAudioInvalid) {
				t.Errorf("Normalize() error = %v, want ErrAudioInvalid", err)
			}
		})
	}
}

func exampleFixturePath(name string) string {
	return filepath.Join("..", "..", "..", "..", "examples", "audio", name)
}
