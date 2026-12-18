package processing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestClassifyError(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		stage      ErrorStage
		action     ErrorAction
		reasonCode string
		reason     string
		retryAfter time.Duration
	}{
		{name: "permanent", err: &ports.ProviderError{Kind: ports.ProviderPermanent, Err: errors.New("same text")}, stage: StageSpeech, action: ActionFail, reasonCode: "permanent", reason: "speech recognition failed"},
		{name: "invalid request", err: &ports.ProviderError{Kind: ports.ProviderInvalidRequest, Err: errors.New("same text")}, stage: StageSummarization, action: ActionFail, reasonCode: "invalid_request", reason: "summary generation request was rejected"},
		{name: "transient", err: &ports.ProviderError{Kind: ports.ProviderTransient, Err: errors.New("same text"), RetryAfter: 2 * time.Second}, stage: StageChat, action: ActionRetry, reasonCode: "transient", retryAfter: 2 * time.Second},
		{name: "rate limited", err: &ports.ProviderError{Kind: ports.ProviderRateLimited, RetryAfter: time.Minute}, stage: StageSpeech, action: ActionWaitProvider, reasonCode: "rate_limited", retryAfter: time.Minute},
		{name: "unavailable", err: &ports.ProviderError{Kind: ports.ProviderUnavailable}, stage: StageSummarization, action: ActionWaitProvider, reasonCode: "unavailable"},
		{name: "misconfigured", err: &ports.ProviderError{Kind: ports.ProviderMisconfigured}, stage: StageChat, action: ActionFail, reasonCode: "misconfigured", reason: "question answering failed"},
		{name: "provider canceled", err: &ports.ProviderError{Kind: ports.ProviderCanceled}, stage: StageSpeech, action: ActionQueue, reasonCode: "canceled"},
		{name: "wrapped typed error", err: fmt.Errorf("outer: %w", &ports.ProviderError{Kind: ports.ProviderTransient}), stage: StageSummarization, action: ActionRetry, reasonCode: "transient"},
		{name: "context canceled", err: context.Canceled, stage: StageNormalization, action: ActionQueue, reasonCode: "canceled"},
		{name: "deadline", err: context.DeadlineExceeded, stage: StageSpeech, action: ActionRetry, reasonCode: "provider_timeout"},
		{name: "invalid audio", err: domain.ErrAudioInvalid, stage: StageNormalization, action: ActionFail, reasonCode: "audio_invalid", reason: "audio is invalid or unsupported"},
		{name: "long audio", err: domain.ErrAudioTooLong, stage: StageNormalization, action: ActionFail, reasonCode: "audio_too_long", reason: "audio exceeds duration limit"},
		{name: "checksum mismatch", err: domain.ErrChecksumMismatch, stage: StageAssembly, action: ActionFail, reasonCode: "checksum_mismatch", reason: "uploaded file checksum does not match"},
		{name: "missing source", err: domain.ErrSourceMissing, stage: StageAssembly, action: ActionFail, reasonCode: "source_missing", reason: "source file is missing"},
		{name: "unknown", err: errors.New("network-looking text is not classified"), stage: StageChat, action: ActionFail, reasonCode: "processing_failed", reason: "question answering failed"},
		{name: "unknown provider category", err: &ports.ProviderError{Kind: "unexpected", Err: errors.New("private provider response")}, stage: StageSpeech, action: ActionFail, reasonCode: "processing_failed", reason: "speech recognition failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := ClassifyError(tt.err, tt.stage)
			if policy.Action != tt.action || policy.ReasonCode != tt.reasonCode || policy.RetryAfter != tt.retryAfter {
				t.Errorf("ClassifyError() = %+v, want action=%s reason_code=%s retry=%s", policy, tt.action, tt.reasonCode, tt.retryAfter)
			}
			if policy.Reason != tt.reason {
				t.Errorf("reason = %q, want %q", policy.Reason, tt.reason)
			}
			var providerErr *ports.ProviderError
			if errors.As(tt.err, &providerErr) && strings.Contains(policy.Reason, tt.err.Error()) {
				t.Errorf("reason exposes original provider error: %q", policy.Reason)
			}
		})
	}
}

func TestFailureReasonUsesStageAndCategory(t *testing.T) {
	tests := []struct {
		stage      ErrorStage
		kind       ports.ProviderErrorKind
		reasonCode string
		reason     string
	}{
		{stage: StageSpeech, kind: ports.ProviderPermanent, reasonCode: "permanent", reason: "speech recognition failed"},
		{stage: StageSpeech, kind: ports.ProviderInvalidRequest, reasonCode: "invalid_request", reason: "speech recognition request was rejected"},
		{stage: StageSummarization, kind: ports.ProviderPermanent, reasonCode: "permanent", reason: "summary generation failed"},
		{stage: StageSummarization, kind: ports.ProviderInvalidRequest, reasonCode: "invalid_request", reason: "summary generation request was rejected"},
		{stage: StageChat, kind: ports.ProviderPermanent, reasonCode: "permanent", reason: "question answering failed"},
		{stage: StageChat, kind: ports.ProviderInvalidRequest, reasonCode: "invalid_request", reason: "question answering request was rejected"},
	}
	for _, tt := range tests {
		t.Run(string(tt.stage)+"/"+string(tt.kind), func(t *testing.T) {
			err := &ports.ProviderError{Kind: tt.kind, Err: errors.New("token=secret private provider response")}
			policy := ClassifyError(err, tt.stage)
			if policy.ReasonCode != tt.reasonCode || policy.Reason != tt.reason {
				t.Errorf("ClassifyError() = %+v, want reason_code=%q reason=%q", policy, tt.reasonCode, tt.reason)
			}
			if strings.Contains(policy.Reason, "secret") || strings.Contains(policy.Reason, "private provider") {
				t.Errorf("reason exposes provider details: %q", policy.Reason)
			}
		})
	}
}

func TestApplyRetryBudget(t *testing.T) {
	tests := []struct {
		name                 string
		policy               ErrorPolicy
		transientFailures    int
		providerWaitFailures int
		wantAction           ErrorAction
		wantReasonCode       string
		wantTransient        int
		wantProviderWait     int
	}{
		{name: "first transient", policy: ErrorPolicy{Action: ActionRetry, ReasonCode: "transient"}, wantAction: ActionRetry, wantReasonCode: "transient", wantTransient: 1},
		{name: "last transient", policy: ErrorPolicy{Action: ActionRetry, ReasonCode: "provider_timeout", RetryAfter: time.Second}, transientFailures: TransientRetryLimit - 1, wantAction: ActionFail, wantReasonCode: "transient_retries_exhausted", wantTransient: TransientRetryLimit},
		{name: "first provider wait", policy: ErrorPolicy{Action: ActionWaitProvider, ReasonCode: "unavailable"}, wantAction: ActionWaitProvider, wantReasonCode: "unavailable", wantProviderWait: 1},
		{name: "last provider wait", policy: ErrorPolicy{Action: ActionWaitProvider, ReasonCode: "rate_limited", RetryAfter: time.Second}, providerWaitFailures: ProviderWaitRetryLimit - 1, wantAction: ActionFail, wantReasonCode: "provider_retries_exhausted", wantProviderWait: ProviderWaitRetryLimit},
		{name: "switch to provider wait", policy: ErrorPolicy{Action: ActionWaitProvider, ReasonCode: "unavailable"}, transientFailures: 4, providerWaitFailures: 3, wantAction: ActionWaitProvider, wantReasonCode: "unavailable", wantProviderWait: 1},
		{name: "switch to transient", policy: ErrorPolicy{Action: ActionRetry, ReasonCode: "transient"}, transientFailures: 3, providerWaitFailures: 19, wantAction: ActionRetry, wantReasonCode: "transient", wantTransient: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, transient, providerWait := ApplyRetryBudget(tt.policy, StageSpeech, tt.transientFailures, tt.providerWaitFailures)
			if policy.Action != tt.wantAction || policy.ReasonCode != tt.wantReasonCode || transient != tt.wantTransient || providerWait != tt.wantProviderWait {
				t.Errorf("ApplyRetryBudget() = %+v, %d, %d; want action=%s reason=%s transient=%d provider=%d", policy, transient, providerWait, tt.wantAction, tt.wantReasonCode, tt.wantTransient, tt.wantProviderWait)
			}
			if policy.Action == ActionFail && (policy.Reason == "" || policy.RetryAfter != 0) {
				t.Errorf("terminal policy = %+v, want safe reason and no Retry-After", policy)
			}
		})
	}
}
