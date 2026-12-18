package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/credentialfile"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/restapi"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestCatalogCommandContracts(t *testing.T) {
	summary := "short summary"
	reason := "rate_limited"
	nextAttempt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	client := &fakeCatalogClient{
		items:         []domain.MeetingListItem{{Meeting: domain.Meeting{ID: 11, Name: "meeting"}, Status: domain.JobCompleted, Stage: domain.StageCompleted, Summary: &summary}},
		status:        domain.ProcessingJob{MeetingID: 11, Status: domain.JobWaiting, Stage: domain.StageTranscribing, Attempt: 2, ReasonCode: &reason, NextAttemptAt: &nextAttempt},
		transcription: domain.Transcription{Text: "full transcript"},
		summary:       domain.Summary{Text: "summary text"},
		results:       []domain.SearchResult{{MeetingID: 11, Status: domain.JobCompleted, Snippet: "relevant fragment"}},
		chatResult:    domain.ChatRequest{ID: "request-1", Status: domain.ChatCompleted, Answer: "meeting answer"},
	}
	tests := []struct {
		name       string
		args       []string
		wantOutput string
	}{
		{name: "list", args: []string{"list"}, wantOutput: "short summary"},
		{name: "status", args: []string{"status", "11"}, wantOutput: "waiting/transcribing"},
		{name: "get", args: []string{"get", "11"}, wantOutput: "full transcript"},
		{name: "summary", args: []string{"summary", "11"}, wantOutput: "summary text"},
		{name: "find", args: []string{"find", "договорённости", "сроки"}, wantOutput: "relevant fragment"},
		{name: "chat", args: []string{"chat", "11", "Что", "решили?"}, wantOutput: "meeting answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := executeCatalogCommand(t, client, tt.args)
			if !strings.Contains(output, tt.wantOutput) {
				t.Errorf("output = %q, want substring %q", output, tt.wantOutput)
			}
		})
	}
	if client.query != "договорённости сроки" {
		t.Errorf("find query = %q", client.query)
	}
	if client.question != "Что решили?" || client.meetingID != 11 {
		t.Errorf("chat arguments: meeting=%d question=%q", client.meetingID, client.question)
	}
}

func TestStatusCommandDiagnostics(t *testing.T) {
	reasonCode := "permanent"
	safeReason := "speech recognition failed"
	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("MSK", 3*60*60))
	updatedAt := createdAt.Add(2 * time.Hour)
	tests := []struct {
		name       string
		status     domain.JobStatus
		reason     *string
		wantOutput string
		omitOutput string
	}{
		{name: "failed safe reason", status: domain.JobFailed, reason: &safeReason, wantOutput: safeReason, omitOutput: "reason=permanent"},
		{name: "failed legacy fallback", status: domain.JobFailed, wantOutput: "reason=permanent"},
		{name: "waiting uses reason code", status: domain.JobWaiting, reason: &safeReason, wantOutput: "reason=permanent", omitOutput: safeReason},
		{name: "completed", status: domain.JobCompleted, wantOutput: "completed/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeCatalogClient{status: domain.ProcessingJob{
				MeetingID: 11, Status: tt.status, ReasonCode: &reasonCode, Reason: tt.reason,
				CreatedAt: createdAt, UpdatedAt: updatedAt,
			}}
			output := executeCatalogCommand(t, client, []string{"status", "11"})
			if !strings.Contains(output, tt.wantOutput) {
				t.Errorf("output = %q, want substring %q", output, tt.wantOutput)
			}
			if !strings.Contains(output, "created_at=2026-01-02T03:04:05+03:00 updated_at=2026-01-02T05:04:05+03:00") {
				t.Errorf("output = %q, want RFC3339 timestamps", output)
			}
			if tt.omitOutput != "" && strings.Contains(output, tt.omitOutput) {
				t.Errorf("output = %q, must not contain %q", output, tt.omitOutput)
			}
		})
	}
}

func TestListCommandIncludesCreatedAt(t *testing.T) {
	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	summary := "short summary"
	client := &fakeCatalogClient{items: []domain.MeetingListItem{{
		Meeting: domain.Meeting{ID: 11, CreatedAt: createdAt},
		Status:  domain.JobCompleted,
		Stage:   domain.StageCompleted,
		Summary: &summary,
	}}}
	output := executeCatalogCommand(t, client, []string{"list"})
	want := "ID CREATED_AT STATUS STAGE SUMMARY 11 2026-01-02T03:04:05Z completed completed short summary"
	if got := strings.Join(strings.Fields(output), " "); got != want {
		t.Errorf("output fields = %q, want %q", got, want)
	}
}

func TestFindCommandIncludesCreatedAtAndSupportsEmptyResults(t *testing.T) {
	client := &fakeCatalogClient{results: []domain.SearchResult{
		{MeetingID: 11, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Status: domain.JobCompleted, Snippet: "first fragment"},
		{MeetingID: 12, CreatedAt: time.Date(2026, 1, 3, 4, 5, 6, 0, time.UTC), Status: domain.JobCompleted, Snippet: "second fragment"},
	}}
	output := executeCatalogCommand(t, client, []string{"find", "fragment"})
	want := "MEETING_ID CREATED_AT STATUS SNIPPET 11 2026-01-02T03:04:05Z completed first fragment 12 2026-01-03T04:05:06Z completed second fragment"
	if got := strings.Join(strings.Fields(output), " "); got != want {
		t.Errorf("output fields = %q, want %q", got, want)
	}

	client.results = nil
	output = executeCatalogCommand(t, client, []string{"find", "missing"})
	want = "MEETING_ID CREATED_AT STATUS SNIPPET"
	if got := strings.Join(strings.Fields(output), " "); got != want {
		t.Errorf("empty output fields = %q, want %q", got, want)
	}
}

func TestCatalogCommandErrors(t *testing.T) {
	client := &fakeCatalogClient{err: &restapi.APIError{StatusCode: 409, Message: "meeting material is not ready"}}
	root := NewRootCommand(&fakeAuthClient{}, newTestCredentialStoreWithoutPath(t), fakePasswordReader{})
	credentials := credentialfile.NewStore(t.TempDir() + "/credentials.json")
	if err := credentials.Save(credentialfile.Credentials{Token: "token"}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	AddCatalogCommands(root, client, credentials)
	root.SetArgs([]string{"get", "11"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Errorf("Not Ready error = %v", err)
	}
	client.err = &restapi.APIError{StatusCode: 404, Message: "meeting not found"}
	root.SetArgs([]string{"status", "11"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("access error = %v", err)
	}
	root.SetArgs([]string{"status", "not-a-number"})
	if err := root.Execute(); err == nil {
		t.Error("invalid meeting ID was accepted")
	}
}

func executeCatalogCommand(t *testing.T, client CatalogClient, args []string) string {
	t.Helper()
	output, err := executeCatalogCommandContext(t, client, context.Background(), args)
	if err != nil {
		t.Fatalf("Execute(%v) error = %v", args, err)
	}
	return output
}

func executeCatalogCommandContext(t *testing.T, client CatalogClient, ctx context.Context, args []string) (string, error) {
	t.Helper()
	credentials := credentialfile.NewStore(t.TempDir() + "/credentials.json")
	if err := credentials.Save(credentialfile.Credentials{Token: "token"}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	root := NewRootCommand(&fakeAuthClient{}, credentials, fakePasswordReader{})
	AddCatalogCommands(root, client, credentials)
	root.SetArgs(args)
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	err := root.ExecuteContext(ctx)
	return output.String(), err
}

type fakeCatalogClient struct {
	items         []domain.MeetingListItem
	results       []domain.SearchResult
	status        domain.ProcessingJob
	transcription domain.Transcription
	summary       domain.Summary
	chatResult    domain.ChatRequest
	err           error
	resultErr     error
	ackErr        error
	query         string
	question      string
	meetingID     int64
	submitCount   int
	resultCount   int
	ackCount      int
	submitHook    func()
}

func (c *fakeCatalogClient) ListMeetings(context.Context, string) ([]domain.MeetingListItem, error) {
	return c.items, c.err
}

func (c *fakeCatalogClient) FindMeetings(_ context.Context, _, query string) ([]domain.SearchResult, error) {
	c.query = query
	return c.results, c.err
}

func (c *fakeCatalogClient) GetMeetingStatus(_ context.Context, _ string, meetingID int64) (domain.ProcessingJob, error) {
	c.meetingID = meetingID
	return c.status, c.err
}

func (c *fakeCatalogClient) GetTranscription(context.Context, string, int64) (domain.Transcription, error) {
	return c.transcription, c.err
}

func (c *fakeCatalogClient) GetSummary(context.Context, string, int64) (domain.Summary, error) {
	return c.summary, c.err
}

func (c *fakeCatalogClient) SubmitQuestion(_ context.Context, _ string, meetingID int64, question string) (domain.ChatRequest, error) {
	c.meetingID = meetingID
	c.question = question
	c.submitCount++
	if c.submitHook != nil {
		c.submitHook()
	}
	return domain.ChatRequest{ID: "request-1", Status: domain.ChatQueued}, c.err
}

func (c *fakeCatalogClient) ChatResult(ctx context.Context, _ string, _ domain.ChatRequestID) (domain.ChatRequest, error) {
	c.resultCount++
	if err := ctx.Err(); err != nil {
		return domain.ChatRequest{}, err
	}
	if c.resultErr != nil {
		return domain.ChatRequest{}, c.resultErr
	}
	result := c.chatResult
	if result.ID == "" {
		result.ID = "request-1"
	}
	return result, c.err
}

func (c *fakeCatalogClient) AckChatResult(context.Context, string, domain.ChatRequestID) error {
	c.ackCount++
	return c.ackErr
}

func TestChatCommandFailureAndDeletedResult(t *testing.T) {
	reason := "question answering failed"
	failed := &fakeCatalogClient{chatResult: domain.ChatRequest{Status: domain.ChatFailed, Reason: &reason}}
	output := executeCatalogCommand(t, failed, []string{"chat", "11", "question"})
	if !strings.Contains(output, "request_id: request-1") || !strings.Contains(output, "waiting answer") || !strings.Contains(output, reason) {
		t.Errorf("failed chat output = %q", output)
	}
	if failed.ackCount != 1 {
		t.Errorf("failed result acks = %d, want 1", failed.ackCount)
	}

	legacyCode := "permanent"
	legacy := &fakeCatalogClient{chatResult: domain.ChatRequest{Status: domain.ChatFailed, ReasonCode: &legacyCode}}
	output = executeCatalogCommand(t, legacy, []string{"chat", "11", "question"})
	if !strings.Contains(output, legacyCode) {
		t.Errorf("legacy failed chat output = %q, want %q", output, legacyCode)
	}

	deleted := &fakeCatalogClient{resultErr: &restapi.APIError{StatusCode: 404, Message: "chat request not found"}}
	output = executeCatalogCommand(t, deleted, []string{"chat", "11", "question"})
	if !strings.Contains(output, "information for chat request request-1 was deleted") {
		t.Errorf("deleted result output = %q", output)
	}
	if deleted.ackCount != 0 {
		t.Errorf("deleted result acks = %d, want 0", deleted.ackCount)
	}
}

func TestChatResultRetriesLostAckWithoutNewSubmit(t *testing.T) {
	client := &fakeCatalogClient{
		chatResult: domain.ChatRequest{Status: domain.ChatCompleted, Answer: "answer"},
		ackErr:     errors.New("ack connection lost"),
	}
	output, err := executeCatalogCommandContext(t, client, context.Background(), []string{"chat", "11", "question"})
	if err == nil || !strings.Contains(err.Error(), "ack connection lost") || !strings.Contains(output, "answer") {
		t.Fatalf("lost ack output/error = %q, %v", output, err)
	}
	client.ackErr = nil
	output, err = executeCatalogCommandContext(t, client, context.Background(), []string{"chat", "result", "request-1"})
	if err != nil || !strings.Contains(output, "answer") {
		t.Fatalf("chat result output/error = %q, %v", output, err)
	}
	if client.submitCount != 1 || client.ackCount != 2 {
		t.Errorf("submits = %d, acks = %d, want 1 and 2", client.submitCount, client.ackCount)
	}
}

func TestChatResultResumesAfterCancellation(t *testing.T) {
	client := &fakeCatalogClient{chatResult: domain.ChatRequest{Status: domain.ChatCompleted, Answer: "resumed answer"}}
	ctx, cancel := context.WithCancel(context.Background())
	client.submitHook = cancel
	output, err := executeCatalogCommandContext(t, client, ctx, []string{"chat", "11", "question"})
	if !errors.Is(err, context.Canceled) || !strings.Contains(output, "request_id: request-1") {
		t.Fatalf("interrupted chat output/error = %q, %v", output, err)
	}
	client.submitHook = nil
	output, err = executeCatalogCommandContext(t, client, context.Background(), []string{"chat", "result", "request-1"})
	if err != nil || !strings.Contains(output, "resumed answer") {
		t.Fatalf("resumed chat output/error = %q, %v", output, err)
	}
	if client.submitCount != 1 || client.ackCount != 1 {
		t.Errorf("submits = %d, acks = %d, want 1 and 1", client.submitCount, client.ackCount)
	}
}
