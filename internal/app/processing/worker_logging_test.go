package processing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestWorkerLogsTransitionSaveFailureOnce(t *testing.T) {
	core, entries := observer.New(zap.DebugLevel)
	ctx := logging.WithLogger(context.Background(), zap.New(core))
	dispatcher := newFakeDispatcher(1)
	dispatcher.finishErr = errors.New("database connection string with secret")
	pool := &WorkerPool{dispatcher: dispatcher}
	job := domain.ProcessingJob{ID: 31, MeetingID: 7, Stage: domain.StageTranscribing}
	pool.release(ctx, job, "worker-1", domain.JobFailed, domain.StageFailed, nil, nil, nil)
	logs := entries.All()
	if len(logs) != 1 || logs[0].Level != zapcore.ErrorLevel || logs[0].Message != "job transition save failed" {
		t.Fatalf("logs = %+v, want one transition error", logs)
	}
	fields := logs[0].ContextMap()
	if fields["job_id"] != int64(31) || fields["meeting_id"] != int64(7) || fields["worker_id"] != "worker-1" {
		t.Errorf("transition fields = %#v", fields)
	}
	if strings.Contains(fmt.Sprint(fields), "secret") {
		t.Errorf("transition log contains raw database error: %#v", fields)
	}
}

func TestProviderGateLogsTechnicalEventsAtDebugLevel(t *testing.T) {
	core, entries := observer.New(zap.DebugLevel)
	ctx := logging.WithLogger(context.Background(), zap.New(core))
	store := &memoryProviderStore{states: make(map[string]domain.ProviderState)}
	now := time.Now()
	gate := NewProviderGate(store, func() time.Time { return now })
	blockedUntil := now.Add(time.Minute)
	if err := gate.Block(ctx, "speech", blockedUntil, "rate_limited"); err != nil {
		t.Fatal(err)
	}
	now = blockedUntil
	if err := gate.Clear(ctx, "speech"); err != nil {
		t.Fatal(err)
	}
	release, err := gate.Acquire(ctx, "speech")
	if err != nil {
		t.Fatal(err)
	}
	release()
	logs := entries.All()
	if len(logs) != 4 {
		t.Fatalf("log entries = %d, want 4", len(logs))
	}
	wantMessages := []string{"provider gate blocked", "provider gate cleared", "provider gate acquired", "provider gate released"}
	for index, message := range wantMessages {
		if logs[index].Level != zapcore.DebugLevel || logs[index].Message != message {
			t.Errorf("log %d = %s %q, want debug %q", index, logs[index].Level, logs[index].Message, message)
		}
	}
}
