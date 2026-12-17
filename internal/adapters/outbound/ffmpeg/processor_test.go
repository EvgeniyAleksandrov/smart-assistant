//go:build integration

package ffmpeg

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestNormalizeSupportedAudio(t *testing.T) {
	requireFFmpeg(t)
	directory := t.TempDir()
	input := filepath.Join(directory, "input.wav")
	generateFixture(t, directory, input,
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.1",
		"-c:a", "pcm_s16le", input,
	)
	processor := newTestProcessor(t)
	output := filepath.Join(directory, "normalized.wav")
	info, err := processor.Normalize(context.Background(), input, output)
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if info.Codec != "pcm_s16le" || info.SampleRate != 16000 || info.Channels != 1 {
		t.Errorf("normalized media info = %+v", info)
	}
	if info.TrackCount != 1 {
		t.Errorf("track count = %d, want 1", info.TrackCount)
	}
	if stat, err := os.Stat(output); err != nil || stat.Size() == 0 {
		t.Errorf("normalized output: stat=%v err=%v", stat, err)
	}
}

func TestVideoWithAudioUsesOnlyAudioStream(t *testing.T) {
	requireFFmpeg(t)
	directory := t.TempDir()
	input := filepath.Join(directory, "video.avi")
	generateFixture(t, directory, input,
		"-f", "lavfi", "-i", "testsrc=size=16x16:rate=1:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-shortest", "-c:v", "mpeg4", "-c:a", "pcm_s16le", input,
	)
	processor := newTestProcessor(t)
	probe, err := processor.Probe(context.Background(), input)
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if probe.TrackCount < 2 {
		t.Errorf("video fixture track count = %d, want audio and video", probe.TrackCount)
	}
	output := filepath.Join(directory, "normalized.wav")
	info, err := processor.Normalize(context.Background(), input, output)
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if info.TrackCount != 1 || info.Codec != "pcm_s16le" {
		t.Errorf("normalized video info = %+v", info)
	}
}

func TestProbeRejectsCorruptedFile(t *testing.T) {
	requireFFmpeg(t)
	path := filepath.Join(t.TempDir(), "broken.wav")
	if err := os.WriteFile(path, []byte("not an audio file"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	processor := newTestProcessor(t)
	if _, err := processor.Probe(context.Background(), path); !errors.Is(err, domain.ErrAudioInvalid) {
		t.Errorf("Probe() error = %v, want ErrAudioInvalid", err)
	}
}

func TestNormalizeHonorsContextCancellation(t *testing.T) {
	requireFFmpeg(t)
	path := filepath.Join(t.TempDir(), "input.wav")
	generateFixture(t, filepath.Dir(path), path,
		"-f", "lavfi", "-i", "sine=duration=1", path,
	)
	processor := newTestProcessor(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := processor.Normalize(ctx, path, filepath.Join(t.TempDir(), "output.wav")); !errors.Is(err, context.Canceled) {
		t.Errorf("Normalize() error = %v, want context.Canceled", err)
	}
}

func newTestProcessor(t *testing.T) *Processor {
	t.Helper()
	processor, err := NewProcessor("ffmpeg", "ffprobe", 4*time.Hour, time.Minute)
	if err != nil {
		t.Fatalf("NewProcessor() error = %v", err)
	}
	return processor
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping FFmpeg integration test in short mode")
	}
	for _, binary := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s is unavailable", binary)
		}
	}
}

func generateFixture(t *testing.T, directory, output string, arguments ...string) {
	t.Helper()
	command := exec.Command("ffmpeg", append([]string{"-hide_banner", "-loglevel", "error", "-y"}, arguments...)...)
	command.Dir = directory
	if outputBytes, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture %s: %v: %s", output, err, outputBytes)
	}
}
