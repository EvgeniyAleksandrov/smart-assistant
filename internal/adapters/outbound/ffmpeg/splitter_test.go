//go:build integration

package ffmpeg_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/ffmpeg"
)

func TestSplitTranscription(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping FFmpeg integration test in short mode")
	}
	processor, err := ffmpeg.NewProcessor("ffmpeg", "ffprobe", time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("short WAV", func(t *testing.T) {
		input := filepath.Join(t.TempDir(), "normalized.wav")
		generateWAV(t, input, "-f", "lavfi", "-i", "sine=frequency=440:duration=2")
		parts, err := processor.SplitTranscription(context.Background(), 31, input)
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) != 1 || parts[0].PartNumber != 1 || parts[0].StartSeconds != 0 || parts[0].EndSeconds < 1.9 || parts[0].EndSeconds > 2.1 {
			t.Fatalf("parts = %+v", parts)
		}
		if _, err := os.Stat(parts[0].Path); err != nil {
			t.Fatal(err)
		}
		assertNoTemporaryParts(t, input)
	})
	t.Run("pause boundary and deterministic resume", func(t *testing.T) {
		input := filepath.Join(t.TempDir(), "normalized.wav")
		generateWAV(t, input,
			"-f", "lavfi", "-i", "sine=frequency=440:duration=295",
			"-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono:d=1",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
			"-filter_complex", "[0:a][1:a][2:a]concat=n=3:v=0:a=1[out]", "-map", "[out]",
		)
		first, err := processor.SplitTranscription(context.Background(), 31, input)
		if err != nil {
			t.Fatal(err)
		}
		second, err := processor.SplitTranscription(context.Background(), 31, input)
		if err != nil {
			t.Fatal(err)
		}
		if len(first) != 2 || len(second) != 2 || first[0].EndSeconds != second[0].EndSeconds {
			t.Fatalf("split parts = %+v / %+v", first, second)
		}
		if first[0].EndSeconds < 295 || first[0].EndSeconds > 300 || first[1].StartSeconds != first[0].EndSeconds {
			t.Errorf("pause boundary = %+v", first)
		}
		if err := processor.DeleteTranscriptionParts(context.Background(), first); err != nil {
			t.Fatal(err)
		}
		for _, part := range first {
			if _, err := os.Stat(part.Path); !os.IsNotExist(err) {
				t.Errorf("part was not deleted: %s", part.Path)
			}
		}
		assertNoTemporaryParts(t, input)
	})
	t.Run("hard boundary without pause", func(t *testing.T) {
		input := filepath.Join(t.TempDir(), "normalized.wav")
		generateWAV(t, input, "-f", "lavfi", "-i", "sine=frequency=440:duration=301")
		parts, err := processor.SplitTranscription(context.Background(), 31, input)
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) != 2 || parts[0].EndSeconds != 300 || parts[1].StartSeconds != 300 {
			t.Fatalf("hard split parts = %+v", parts)
		}
	})
}

func generateWAV(t *testing.T, output string, arguments ...string) {
	t.Helper()
	arguments = append(arguments, "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", "-y", output)
	command := exec.Command("ffmpeg", append([]string{"-hide_banner", "-loglevel", "error"}, arguments...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate WAV: %v: %s", err, output)
	}
}

func assertNoTemporaryParts(t *testing.T, input string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(input), "transcription-parts", ".part-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Errorf("temporary files remain: %v", matches)
	}
}
