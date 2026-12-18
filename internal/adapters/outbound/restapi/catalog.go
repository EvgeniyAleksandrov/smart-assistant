package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func (c *Client) ListMeetings(ctx context.Context, token string) ([]domain.MeetingListItem, error) {
	var response []struct {
		ID        int64     `json:"id"`
		Name      string    `json:"name"`
		CreatedAt time.Time `json:"created_at"`
		Status    string    `json:"status"`
		Stage     string    `json:"stage"`
		Summary   *string   `json:"summary"`
	}
	if err := c.getJSON(ctx, token, "/v1/meetings", &response); err != nil {
		return nil, err
	}
	items := make([]domain.MeetingListItem, 0, len(response))
	for _, item := range response {
		items = append(items, domain.MeetingListItem{
			Meeting: domain.Meeting{ID: item.ID, Name: item.Name, CreatedAt: item.CreatedAt},
			Status:  domain.JobStatus(item.Status), Stage: domain.JobStage(item.Stage), Summary: item.Summary,
		})
	}
	return items, nil
}

func (c *Client) FindMeetings(ctx context.Context, token, query string) ([]domain.SearchResult, error) {
	var response []struct {
		MeetingID int64     `json:"meeting_id"`
		CreatedAt time.Time `json:"created_at"`
		Status    string    `json:"status"`
		Snippet   string    `json:"snippet"`
		Rank      float64   `json:"rank"`
	}
	if err := c.getJSON(ctx, token, "/v1/meetings?q="+url.QueryEscape(query), &response); err != nil {
		return nil, err
	}
	results := make([]domain.SearchResult, 0, len(response))
	for _, item := range response {
		results = append(results, domain.SearchResult{MeetingID: item.MeetingID, CreatedAt: item.CreatedAt, Status: domain.JobStatus(item.Status), Snippet: item.Snippet, Rank: item.Rank})
	}
	return results, nil
}

func (c *Client) GetMeetingStatus(ctx context.Context, token string, meetingID int64) (domain.ProcessingJob, error) {
	var response struct {
		MeetingID     int64      `json:"meeting_id"`
		Status        string     `json:"status"`
		Stage         string     `json:"stage"`
		Attempt       int        `json:"attempt"`
		ReasonCode    *string    `json:"reason_code"`
		Reason        *string    `json:"reason"`
		NextAttemptAt *time.Time `json:"next_attempt_at"`
		CreatedAt     time.Time  `json:"created_at"`
		UpdatedAt     time.Time  `json:"updated_at"`
	}
	if err := c.getJSON(ctx, token, "/v1/meetings/"+strconv.FormatInt(meetingID, 10)+"/status", &response); err != nil {
		return domain.ProcessingJob{}, err
	}
	return domain.ProcessingJob{
		MeetingID: response.MeetingID, Status: domain.JobStatus(response.Status), Stage: domain.JobStage(response.Stage),
		Attempt: response.Attempt, ReasonCode: response.ReasonCode, Reason: response.Reason, NextAttemptAt: response.NextAttemptAt,
		CreatedAt: response.CreatedAt, UpdatedAt: response.UpdatedAt,
	}, nil
}

func (c *Client) GetTranscription(ctx context.Context, token string, meetingID int64) (domain.Transcription, error) {
	var response struct {
		Text     string `json:"text"`
		Language string `json:"language"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := c.getJSON(ctx, token, "/v1/meetings/"+strconv.FormatInt(meetingID, 10)+"/transcript", &response); err != nil {
		return domain.Transcription{}, err
	}
	return domain.Transcription{MeetingID: meetingID, Text: response.Text, Language: response.Language, Provider: response.Provider, Model: response.Model}, nil
}

func (c *Client) GetSummary(ctx context.Context, token string, meetingID int64) (domain.Summary, error) {
	var response struct {
		Text     string `json:"text"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := c.getJSON(ctx, token, "/v1/meetings/"+strconv.FormatInt(meetingID, 10)+"/summary", &response); err != nil {
		return domain.Summary{}, err
	}
	return domain.Summary{MeetingID: meetingID, Text: response.Text, Provider: response.Provider, Model: response.Model}, nil
}

func (c *Client) SubmitQuestion(ctx context.Context, token string, meetingID int64, question string) (domain.ChatRequest, error) {
	body, err := json.Marshal(struct {
		Question string `json:"question"`
	}{Question: question})
	if err != nil {
		return domain.ChatRequest{}, err
	}
	request, err := c.newRequest(ctx, http.MethodPost, "/v1/meetings/"+strconv.FormatInt(meetingID, 10)+"/questions", bytes.NewReader(body), token)
	if err != nil {
		return domain.ChatRequest{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return domain.ChatRequest{}, fmt.Errorf("submit question: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		return domain.ChatRequest{}, decodeAPIError(response)
	}
	var payload chatResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return domain.ChatRequest{}, fmt.Errorf("decode question submission: %w", err)
	}
	return payload.chatRequest(), nil
}

func (c *Client) ChatResult(ctx context.Context, token string, id domain.ChatRequestID) (domain.ChatRequest, error) {
	var payload chatResponse
	if err := c.getJSON(ctx, token, "/v1/chat-requests/"+url.PathEscape(string(id)), &payload); err != nil {
		return domain.ChatRequest{}, err
	}
	return payload.chatRequest(), nil
}

func (c *Client) AckChatResult(ctx context.Context, token string, id domain.ChatRequestID) error {
	request, err := c.newRequest(ctx, http.MethodPost, "/v1/chat-requests/"+url.PathEscape(string(id))+"/ack", nil, token)
	if err != nil {
		return err
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("acknowledge chat result: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return decodeAPIError(response)
	}
	return nil
}

type chatResponse struct {
	RequestID     domain.ChatRequestID `json:"request_id"`
	Status        domain.ChatStatus    `json:"status"`
	Answer        string               `json:"answer"`
	ReasonCode    *string              `json:"reason_code"`
	Reason        *string              `json:"reason"`
	Attempt       int                  `json:"attempt"`
	NextAttemptAt *time.Time           `json:"next_attempt_at"`
	CreatedAt     time.Time            `json:"created_at"`
	UpdatedAt     time.Time            `json:"updated_at"`
	ResultReadyAt *time.Time           `json:"result_ready_at"`
	ExpiresAt     *time.Time           `json:"expires_at"`
}

func (r chatResponse) chatRequest() domain.ChatRequest {
	return domain.ChatRequest{
		ID: r.RequestID, Status: r.Status, Answer: r.Answer, ReasonCode: r.ReasonCode, Reason: r.Reason,
		Attempt: r.Attempt, NextAttemptAt: r.NextAttemptAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		ResultReadyAt: r.ResultReadyAt, ExpiresAt: r.ExpiresAt,
	}
}

func (c *Client) getJSON(ctx context.Context, token, path string, destination any) error {
	request, err := c.newRequest(ctx, http.MethodGet, path, nil, token)
	if err != nil {
		return err
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("GET request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return decodeAPIError(response)
	}
	if err := json.NewDecoder(response.Body).Decode(destination); err != nil {
		return fmt.Errorf("decode GET response: %w", err)
	}
	return nil
}
