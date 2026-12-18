package processing

import (
	"context"
	"errors"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type ErrorAction string

type ErrorStage string

const (
	StageUnknown       ErrorStage = "unknown"
	StageAssembly      ErrorStage = "assembly"
	StageNormalization ErrorStage = "normalization"
	StageSpeech        ErrorStage = "speech"
	StageSummarization ErrorStage = "summarization"
	StageChat          ErrorStage = "chat"
)

const (
	ActionFail         ErrorAction = "fail"
	ActionRetry        ErrorAction = "retry"
	ActionWaitProvider ErrorAction = "wait_provider"
	ActionQueue        ErrorAction = "queue"
)

const (
	TransientRetryLimit    = 5
	ProviderWaitRetryLimit = 20
)

type ErrorPolicy struct {
	Action     ErrorAction
	RetryAfter time.Duration
	ReasonCode string
	Reason     string
}

type failureReasonKey struct {
	stage      ErrorStage
	reasonCode string
}

var failureReasons = map[failureReasonKey]string{
	{stage: StageAssembly, reasonCode: "checksum_mismatch"}:    "uploaded file checksum does not match",
	{stage: StageAssembly, reasonCode: "source_missing"}:       "source file is missing",
	{stage: StageNormalization, reasonCode: "audio_invalid"}:   "audio is invalid or unsupported",
	{stage: StageNormalization, reasonCode: "audio_too_long"}:  "audio exceeds duration limit",
	{stage: StageSpeech, reasonCode: "permanent"}:              "speech recognition failed",
	{stage: StageSpeech, reasonCode: "invalid_request"}:        "speech recognition request was rejected",
	{stage: StageSummarization, reasonCode: "permanent"}:       "summary generation failed",
	{stage: StageSummarization, reasonCode: "invalid_request"}: "summary generation request was rejected",
	{stage: StageChat, reasonCode: "permanent"}:                "question answering failed",
	{stage: StageChat, reasonCode: "invalid_request"}:          "question answering request was rejected",
}

var stageFailureReasons = map[ErrorStage]string{
	StageAssembly:      "file assembly failed",
	StageNormalization: "audio normalization failed",
	StageSpeech:        "speech recognition failed",
	StageSummarization: "summary generation failed",
	StageChat:          "question answering failed",
	StageUnknown:       "processing failed",
}

func ClassifyError(err error, stage ErrorStage) ErrorPolicy {
	policy := classifyError(err)
	if policy.Action == ActionFail {
		policy.Reason = failureReason(stage, policy.ReasonCode)
	}
	return policy
}

func classifyError(err error) ErrorPolicy {
	var providerErr *ports.ProviderError
	if errors.As(err, &providerErr) {
		policy := ErrorPolicy{RetryAfter: providerErr.RetryAfter, ReasonCode: string(providerErr.Kind)}
		switch providerErr.Kind {
		case ports.ProviderPermanent, ports.ProviderInvalidRequest:
			policy.Action = ActionFail
		case ports.ProviderTransient:
			policy.Action = ActionRetry
		case ports.ProviderRateLimited, ports.ProviderUnavailable:
			policy.Action = ActionWaitProvider
		case ports.ProviderMisconfigured:
			policy.Action = ActionFail
		case ports.ProviderCanceled:
			policy.Action = ActionQueue
		default:
			policy.Action = ActionFail
			policy.ReasonCode = "processing_failed"
		}
		return policy
	}
	switch {
	case errors.Is(err, context.Canceled):
		return ErrorPolicy{Action: ActionQueue, ReasonCode: "canceled"}
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorPolicy{Action: ActionRetry, ReasonCode: "provider_timeout"}
	case errors.Is(err, domain.ErrAudioTooLong):
		return ErrorPolicy{Action: ActionFail, ReasonCode: "audio_too_long"}
	case errors.Is(err, domain.ErrAudioInvalid):
		return ErrorPolicy{Action: ActionFail, ReasonCode: "audio_invalid"}
	case errors.Is(err, domain.ErrChecksumMismatch):
		return ErrorPolicy{Action: ActionFail, ReasonCode: "checksum_mismatch"}
	case errors.Is(err, domain.ErrSourceMissing):
		return ErrorPolicy{Action: ActionFail, ReasonCode: "source_missing"}
	default:
		return ErrorPolicy{Action: ActionFail, ReasonCode: "processing_failed"}
	}
}

func ApplyRetryBudget(policy ErrorPolicy, stage ErrorStage, transientFailures, providerWaitFailures int) (ErrorPolicy, int, int) {
	switch policy.Action {
	case ActionRetry:
		if providerWaitFailures > 0 {
			transientFailures = 0
		}
		transientFailures++
		providerWaitFailures = 0
		if transientFailures >= TransientRetryLimit {
			policy.Action = ActionFail
			policy.RetryAfter = 0
			policy.ReasonCode = "transient_retries_exhausted"
			policy.Reason = failureReason(stage, policy.ReasonCode)
		}
	case ActionWaitProvider:
		if transientFailures > 0 {
			providerWaitFailures = 0
		}
		providerWaitFailures++
		transientFailures = 0
		if providerWaitFailures >= ProviderWaitRetryLimit {
			policy.Action = ActionFail
			policy.RetryAfter = 0
			policy.ReasonCode = "provider_retries_exhausted"
			policy.Reason = failureReason(stage, policy.ReasonCode)
		}
	}
	return policy, transientFailures, providerWaitFailures
}

func failureReason(stage ErrorStage, reasonCode string) string {
	if reason := failureReasons[failureReasonKey{stage: stage, reasonCode: reasonCode}]; reason != "" {
		return reason
	}
	if reason := stageFailureReasons[stage]; reason != "" {
		return reason
	}
	return stageFailureReasons[StageUnknown]
}
