package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type Processor struct {
	ffmpeg      string
	ffprobe     string
	maxDuration time.Duration
	timeout     time.Duration
}

func NewProcessor(ffmpeg, ffprobe string, maxDuration, timeout time.Duration) (*Processor, error) {
	if ffmpeg == "" || ffprobe == "" || maxDuration <= 0 || timeout <= 0 {
		return nil, fmt.Errorf("invalid FFmpeg processor configuration")
	}
	return &Processor{ffmpeg: ffmpeg, ffprobe: ffprobe, maxDuration: maxDuration, timeout: timeout}, nil
}

func (p *Processor) Probe(ctx context.Context, path string) (ports.MediaInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	command := exec.CommandContext(ctx, p.ffprobe,
		"-v", "error",
		"-show_entries", "format=format_name,duration:stream=index,codec_type,codec_name,sample_rate,channels",
		"-of", "json",
		path,
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return ports.MediaInfo{}, mediaCommandError(ctx, "ffprobe", err, stderr.Bytes())
	}
	var document probeDocument
	if err := json.Unmarshal(output, &document); err != nil {
		return ports.MediaInfo{}, fmt.Errorf("%w: decode ffprobe response", domain.ErrAudioInvalid)
	}
	seconds, err := strconv.ParseFloat(document.Format.Duration, 64)
	if err != nil || seconds <= 0 {
		return ports.MediaInfo{}, fmt.Errorf("%w: invalid media duration", domain.ErrAudioInvalid)
	}
	duration := time.Duration(seconds * float64(time.Second))
	if duration > p.maxDuration {
		return ports.MediaInfo{}, fmt.Errorf("%w: duration %s", domain.ErrAudioTooLong, duration)
	}
	info := ports.MediaInfo{Container: document.Format.FormatName, TrackCount: len(document.Streams), Duration: duration}
	for _, stream := range document.Streams {
		if stream.CodecType != "audio" {
			continue
		}
		info.Codec = stream.CodecName
		info.SampleRate, _ = strconv.Atoi(stream.SampleRate)
		info.Channels = stream.Channels
		break
	}
	if info.Codec == "" {
		return ports.MediaInfo{}, fmt.Errorf("%w: no audio stream", domain.ErrAudioInvalid)
	}
	return info, nil
}

func (p *Processor) Normalize(ctx context.Context, inputPath, outputPath string) (ports.MediaInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	if _, err := p.Probe(ctx, inputPath); err != nil {
		return ports.MediaInfo{}, err
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o750); err != nil {
		return ports.MediaInfo{}, fmt.Errorf("create normalized audio directory: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(outputPath), ".normalized-*")
	if err != nil {
		return ports.MediaInfo{}, fmt.Errorf("create temporary WAV: %w", err)
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		os.Remove(temporaryPath)
		return ports.MediaInfo{}, err
	}
	defer os.Remove(temporaryPath)
	command := exec.CommandContext(ctx, p.ffmpeg,
		"-hide_banner",
		"-loglevel", "error",
		"-nostdin",
		"-y",
		"-i", inputPath,
		"-map", "0:a:0",
		"-vn",
		"-ac", "1",
		"-ar", "16000",
		"-c:a", "pcm_s16le",
		"-f", "wav",
		temporaryPath,
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return ports.MediaInfo{}, mediaCommandError(ctx, "ffmpeg", err, stderr.Bytes())
	}
	if err := os.Rename(temporaryPath, outputPath); err != nil {
		return ports.MediaInfo{}, fmt.Errorf("commit normalized WAV: %w", err)
	}
	return p.Probe(ctx, outputPath)
}

func mediaCommandError(ctx context.Context, action string, err error, stderr []byte) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	const maxStderr = 4096
	if len(stderr) > maxStderr {
		stderr = stderr[:maxStderr]
	}
	return fmt.Errorf("%w: %s failed: %v: %s", domain.ErrAudioInvalid, action, err, strings.TrimSpace(string(stderr)))
}

type probeDocument struct {
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType  string `json:"codec_type"`
		CodecName  string `json:"codec_name"`
		SampleRate string `json:"sample_rate"`
		Channels   int    `json:"channels"`
	} `json:"streams"`
}

var _ ports.MediaProcessor = (*Processor)(nil)
