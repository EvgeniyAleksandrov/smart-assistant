package ffmpeg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestProbeRejectsTooLongAudioWithoutLargeFixture(t *testing.T) {
	directory := t.TempDir()
	fakeProbe := filepath.Join(directory, "ffprobe")
	script := "#!/bin/sh\nprintf '%s' '{\"format\":{\"format_name\":\"wav\",\"duration\":\"14401\"},\"streams\":[{\"index\":0,\"codec_type\":\"audio\",\"codec_name\":\"pcm_s16le\",\"sample_rate\":\"16000\",\"channels\":1}]}'\n"
	if err := os.WriteFile(fakeProbe, []byte(script), 0o700); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	input := filepath.Join(directory, "small.wav")
	if err := os.WriteFile(input, []byte("small"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	processor, err := NewProcessor("ffmpeg", fakeProbe, 4*time.Hour, time.Minute)
	if err != nil {
		t.Fatalf("NewProcessor() error = %v", err)
	}
	if _, err := processor.Normalize(context.Background(), input, filepath.Join(directory, "output.wav")); !errors.Is(err, domain.ErrAudioTooLong) {
		t.Errorf("Normalize() error = %v, want ErrAudioTooLong", err)
	}
}
