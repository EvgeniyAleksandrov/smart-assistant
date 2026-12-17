package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

const (
	maxTranscriptionPart = 5 * time.Minute
	silenceSearchWindow  = 15 * time.Second
)

func (p *Processor) SplitTranscription(ctx context.Context, jobID int64, inputPath string) ([]domain.TranscriptionPart, error) {
	info, err := p.Probe(ctx, inputPath)
	if err != nil {
		return nil, err
	}
	directory := filepath.Join(filepath.Dir(inputPath), "transcription-parts")
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return nil, fmt.Errorf("create transcription parts directory: %w", err)
	}
	var parts []domain.TranscriptionPart
	for start, partNumber := time.Duration(0), 1; start < info.Duration; partNumber++ {
		end := info.Duration
		if remaining := info.Duration - start; remaining > maxTranscriptionPart {
			target := start + maxTranscriptionPart
			end = p.silenceBoundary(ctx, inputPath, start, target)
		}
		path := filepath.Join(directory, fmt.Sprintf("part-%05d.wav", partNumber))
		if err := p.writeTranscriptionPart(ctx, inputPath, path, start, end); err != nil {
			return nil, err
		}
		parts = append(parts, domain.TranscriptionPart{
			JobID:        jobID,
			PartNumber:   partNumber,
			StartSeconds: start.Seconds(),
			EndSeconds:   end.Seconds(),
			Path:         path,
		})
		start = end
	}
	return parts, nil
}

func (p *Processor) silenceBoundary(ctx context.Context, inputPath string, start, target time.Duration) time.Duration {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	windowStart := target - silenceSearchWindow
	if windowStart < start {
		windowStart = start
	}
	command := exec.CommandContext(ctx, p.ffmpeg,
		"-hide_banner", "-nostdin", "-ss", formatSeconds(windowStart), "-t", formatSeconds(target-windowStart),
		"-i", inputPath, "-af", "silencedetect=noise=-35dB:d=0.5", "-f", "null", "-",
	)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Run(); err != nil {
		return target
	}
	boundary := target
	for _, line := range strings.Split(output.String(), "\n") {
		_, value, found := strings.Cut(line, "silence_end:")
		if !found {
			continue
		}
		value, _, _ = strings.Cut(strings.TrimSpace(value), " ")
		seconds, err := strconv.ParseFloat(value, 64)
		if err != nil {
			continue
		}
		candidate := windowStart + time.Duration(seconds*float64(time.Second))
		if candidate > start && candidate <= target {
			boundary = candidate
		}
	}
	return boundary
}

func (p *Processor) writeTranscriptionPart(ctx context.Context, inputPath, outputPath string, start, end time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	temporary, err := os.CreateTemp(filepath.Dir(outputPath), ".part-*.wav")
	if err != nil {
		return fmt.Errorf("create temporary transcription part: %w", err)
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		os.Remove(temporaryPath)
		return fmt.Errorf("close temporary transcription part: %w", err)
	}
	defer os.Remove(temporaryPath)
	command := exec.CommandContext(ctx, p.ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-ss", formatSeconds(start), "-t", formatSeconds(end-start), "-i", inputPath,
		"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-f", "wav", temporaryPath,
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return mediaCommandError(ctx, "ffmpeg transcription split", err, stderr.Bytes())
	}
	if err := os.Rename(temporaryPath, outputPath); err != nil {
		return fmt.Errorf("commit transcription part: %w", err)
	}
	return nil
}

func (p *Processor) DeleteTranscriptionParts(ctx context.Context, parts []domain.TranscriptionPart) error {
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(part.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("delete transcription part: %w", err)
		}
	}
	return nil
}

func formatSeconds(duration time.Duration) string {
	return strconv.FormatFloat(duration.Seconds(), 'f', 6, 64)
}
