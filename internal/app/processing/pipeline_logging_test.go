package processing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestPipelineLogsSuccessfulProviderCall(t *testing.T) {
	core, entries := observer.New(zap.DebugLevel)
	ctx := logging.WithLogger(context.Background(), zap.New(core))
	store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
	speech := speechmock.New(speechmock.Scenario{Result: ports.TextResult{Text: "private meeting transcript"}})
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llmmock.New(), time.Second)
	job := domain.ProcessingJob{ID: 31, MeetingID: 7, Stage: domain.StageTranscribing, Attempt: 2}
	result := pipeline.Process(ctx, job)
	if result.Stage != domain.StageSummarizing {
		t.Fatalf("result = %+v", result)
	}
	logs := entries.All()
	if len(logs) != 1 || logs[0].Level != zapcore.InfoLevel || logs[0].Message != "provider call completed" {
		t.Fatalf("logs = %+v", logs)
	}
	fields := logs[0].ContextMap()
	for _, key := range []string{"job_id", "meeting_id", "stage", "provider", "attempt", "duration"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("missing field %q in %#v", key, fields)
		}
	}
	if fields["job_id"] != int64(31) || fields["meeting_id"] != int64(7) || fields["provider"] != "speech" {
		t.Errorf("provider fields = %#v", fields)
	}
	if strings.Contains(fmt.Sprint(fields), "private meeting transcript") {
		t.Errorf("log contains meeting text: %#v", fields)
	}
}

func TestPipelineLogsClassifiedProviderFailuresWithoutRawErrors(t *testing.T) {
	tests := []struct {
		name       string
		kind       ports.ProviderErrorKind
		wantStatus domain.JobStatus
		wantLevel  zapcore.Level
		wantReason string
	}{
		{name: "temporary", kind: ports.ProviderTransient, wantStatus: domain.JobWaiting, wantLevel: zapcore.WarnLevel},
		{name: "permanent", kind: ports.ProviderPermanent, wantStatus: domain.JobFailed, wantLevel: zapcore.ErrorLevel, wantReason: "summary generation failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, entries := observer.New(zap.DebugLevel)
			ctx := logging.WithLogger(context.Background(), zap.New(core))
			store := &fakePipelineStore{state: domain.PipelineState{Transcription: &domain.Transcription{Text: "private meeting transcript"}}}
			llm := llmmock.New(llmmock.Scenario{Err: &ports.ProviderError{Kind: tt.kind, Err: errors.New("token=secret raw provider response")}})
			pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speechmock.New(), llm, time.Second)
			result := pipeline.Process(ctx, domain.ProcessingJob{ID: 31, MeetingID: 7, Stage: domain.StageSummarizing, Attempt: 1})
			if result.Status != tt.wantStatus {
				t.Fatalf("result = %+v, want %s", result, tt.wantStatus)
			}
			logs := entries.All()
			if len(logs) != 1 || logs[0].Level != tt.wantLevel {
				t.Fatalf("logs = %+v, want one %s entry", logs, tt.wantLevel)
			}
			fields := logs[0].ContextMap()
			if fields["provider"] != "llm" || fields["reason_code"] != string(tt.kind) {
				t.Errorf("failure fields = %#v", fields)
			}
			if tt.wantReason == "" {
				if _, ok := fields["reason"]; ok {
					t.Errorf("waiting log contains failure reason: %#v", fields)
				}
				if _, ok := fields["next_attempt_at"]; !ok {
					t.Errorf("waiting log has no next attempt: %#v", fields)
				}
			} else if fields["reason"] != tt.wantReason {
				t.Errorf("reason = %#v, want %q", fields["reason"], tt.wantReason)
			}
			serialized := fmt.Sprint(fields)
			for _, sensitive := range []string{"token=secret", "raw provider response", "private meeting transcript"} {
				if strings.Contains(serialized, sensitive) {
					t.Errorf("log contains %q: %#v", sensitive, fields)
				}
			}
		})
	}
}

func TestPipelineLogsStorageFailureOnceWithoutRawError(t *testing.T) {
	core, entries := observer.New(zap.DebugLevel)
	ctx := logging.WithLogger(context.Background(), zap.New(core))
	store := &fakePipelineStore{err: errors.New("postgres://user:secret@localhost/private")}
	pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speechmock.New(), llmmock.New(), time.Second)
	result := pipeline.Process(ctx, domain.ProcessingJob{ID: 31, MeetingID: 7, Stage: domain.StageNormalizing, Attempt: 1})
	if result.Status != domain.JobQueued {
		t.Fatalf("result = %+v, want queued", result)
	}
	logs := entries.All()
	if len(logs) != 1 || logs[0].Level != zapcore.ErrorLevel || logs[0].Message != "pipeline storage failed" {
		t.Fatalf("logs = %+v, want one storage error", logs)
	}
	fields := logs[0].ContextMap()
	if fields["operation"] != "load_state" || fields["reason_code"] != "storage_failed" {
		t.Errorf("storage fields = %#v", fields)
	}
	if strings.Contains(fmt.Sprint(fields), "secret") || strings.Contains(fmt.Sprint(fields), "postgres://") {
		t.Errorf("storage log contains raw error: %#v", fields)
	}
}
