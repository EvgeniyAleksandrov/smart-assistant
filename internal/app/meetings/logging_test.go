package meetings

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestUploadLifecycleLoggingRedactsFileNames(t *testing.T) {
	core, entries := observer.New(zap.DebugLevel)
	ctx := logging.WithLogger(context.Background(), zap.New(core))
	store := &assemblyStore{completion: assemblyCompletion()}
	storage := &assemblyStorage{artifact: ports.AudioArtifact{Path: "/audio/original.wav", Size: 12}}
	service := NewUploadService(store, storage, 1024, 128, time.Minute)
	_, err := service.CreateUpload(ctx, 3, CreateUploadRequest{
		IdempotencyKey: "upload-key",
		FileName:       "private-meeting-name.wav",
		FileSize:       12,
		ChecksumSHA256: make([]byte, 32),
	})
	if err != nil {
		t.Fatalf("CreateUpload() error = %v", err)
	}
	if _, err := service.CompleteUpload(ctx, 3, 7, "completion-key"); err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if err := service.ProcessAssembly(ctx, assemblyCompletion().Job, assemblyCompletion()); err != nil {
		t.Fatalf("ProcessAssembly() error = %v", err)
	}
	logs := entries.All()
	if len(logs) != 4 {
		t.Fatalf("log entries = %d, want 4", len(logs))
	}
	wantMessages := []string{"upload created", "upload completed", "upload parts deleted", "meeting file assembled"}
	for index, message := range wantMessages {
		wantLevel := zapcore.InfoLevel
		if message == "upload parts deleted" {
			wantLevel = zapcore.DebugLevel
		}
		if logs[index].Level != wantLevel || logs[index].Message != message {
			t.Errorf("log %d = %s %q, want %s %q", index, logs[index].Level, logs[index].Message, wantLevel, message)
		}
		serialized := fmt.Sprint(logs[index].ContextMap())
		if strings.Contains(serialized, "private-meeting-name.wav") || strings.Contains(serialized, "original.wav") {
			t.Errorf("log contains file name or path: %#v", logs[index].ContextMap())
		}
	}
	if fields := logs[1].ContextMap(); fields["meeting_id"] != int64(11) || fields["job_id"] != int64(13) {
		t.Errorf("completion fields = %#v", fields)
	}
}
