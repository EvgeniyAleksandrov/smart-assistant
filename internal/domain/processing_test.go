package domain

import (
	"errors"
	"testing"
)

func TestProcessingJobTransitions(t *testing.T) {
	tests := []struct {
		name    string
		current ProcessingJob
		status  JobStatus
		stage   JobStage
		wantErr bool
	}{
		{name: "queued to running", current: ProcessingJob{Status: JobQueued, Stage: StageAssembling}, status: JobRunning, stage: StageAssembling},
		{name: "queued to waiting", current: ProcessingJob{Status: JobQueued, Stage: StageAssembling}, status: JobWaiting, stage: StageAssembling},
		{name: "running to waiting", current: ProcessingJob{Status: JobRunning, Stage: StageTranscribing}, status: JobWaiting, stage: StageTranscribing},
		{name: "waiting to queued", current: ProcessingJob{Status: JobWaiting, Stage: StageSummarizing}, status: JobQueued, stage: StageSummarizing},
		{name: "waiting to running", current: ProcessingJob{Status: JobWaiting, Stage: StageSummarizing}, status: JobRunning, stage: StageSummarizing},
		{name: "shutdown returns to queued", current: ProcessingJob{Status: JobRunning, Stage: StageNormalizing}, status: JobQueued, stage: StageNormalizing},
		{name: "next stage", current: ProcessingJob{Status: JobRunning, Stage: StageAssembling}, status: JobQueued, stage: StageNormalizing},
		{name: "completed", current: ProcessingJob{Status: JobRunning, Stage: StageSummarizing}, status: JobCompleted, stage: StageCompleted},
		{name: "failed", current: ProcessingJob{Status: JobRunning, Stage: StageTranscribing}, status: JobFailed, stage: StageFailed},
		{name: "terminal completed", current: ProcessingJob{Status: JobCompleted, Stage: StageCompleted}, status: JobRunning, stage: StageCompleted, wantErr: true},
		{name: "terminal failed", current: ProcessingJob{Status: JobFailed, Stage: StageFailed}, status: JobQueued, stage: StageTranscribing, wantErr: true},
		{name: "skip stage", current: ProcessingJob{Status: JobRunning, Stage: StageAssembling}, status: JobRunning, stage: StageTranscribing, wantErr: true},
		{name: "active completed stage", current: ProcessingJob{Status: JobRunning, Stage: StageSummarizing}, status: JobRunning, stage: StageCompleted, wantErr: true},
		{name: "premature completion", current: ProcessingJob{Status: JobRunning, Stage: StageTranscribing}, status: JobCompleted, stage: StageCompleted, wantErr: true},
		{name: "failed without failed stage", current: ProcessingJob{Status: JobRunning, Stage: StageTranscribing}, status: JobFailed, stage: StageTranscribing, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := tt.current
			err := job.Transition(tt.status, tt.stage)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidJobTransition) {
					t.Fatalf("Transition() error = %v, want ErrInvalidJobTransition", err)
				}
				if job != tt.current {
					t.Errorf("failed transition mutated job: %+v", job)
				}
				return
			}
			if err != nil {
				t.Fatalf("Transition() error = %v", err)
			}
			if job.Status != tt.status || job.Stage != tt.stage {
				t.Errorf("job = %+v, want %s/%s", job, tt.status, tt.stage)
			}
		})
	}
}
