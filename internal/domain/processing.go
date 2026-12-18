package domain

import (
	"errors"
	"fmt"
)

var ErrInvalidJobTransition = errors.New("invalid processing job transition")
var ErrJobUnavailable = errors.New("processing job is unavailable")
var ErrAudioInvalid = errors.New("audio is invalid or unsupported")
var ErrAudioTooLong = errors.New("audio exceeds duration limit")

var allowedJobStatusTransitions = map[JobStatus]map[JobStatus]bool{
	JobQueued:    {JobQueued: true, JobRunning: true, JobWaiting: true, JobFailed: true},
	JobRunning:   {JobQueued: true, JobRunning: true, JobWaiting: true, JobCompleted: true, JobFailed: true},
	JobWaiting:   {JobQueued: true, JobRunning: true, JobWaiting: true, JobFailed: true},
	JobCompleted: {JobCompleted: true},
	JobFailed:    {JobFailed: true},
}

var activeJobStages = map[JobStage]int{
	StageAssembling:   0,
	StageNormalizing:  1,
	StageTranscribing: 2,
	StageSummarizing:  3,
}

func (j *ProcessingJob) Transition(status JobStatus, stage JobStage) error {
	if !allowedJobStatusTransitions[j.Status][status] || !validJobStageTransition(j.Stage, status, stage) {
		return fmt.Errorf("%w: %s/%s -> %s/%s", ErrInvalidJobTransition, j.Status, j.Stage, status, stage)
	}
	j.Status = status
	j.Stage = stage
	return nil
}

func validJobStageTransition(current JobStage, status JobStatus, next JobStage) bool {
	if status == JobFailed {
		return next == StageFailed
	}
	if status == JobCompleted {
		return current == StageSummarizing && next == StageCompleted
	}
	currentRank, currentActive := activeJobStages[current]
	nextRank, nextActive := activeJobStages[next]
	if !currentActive || !nextActive || next == StageCompleted || next == StageFailed {
		return false
	}
	return nextRank >= currentRank && nextRank <= currentRank+1
}
