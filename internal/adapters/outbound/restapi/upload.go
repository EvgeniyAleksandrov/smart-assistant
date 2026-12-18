package restapi

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func (c *Client) CreateUpload(ctx context.Context, token string, upload meetings.CreateUploadRequest) (domain.UploadSession, error) {
	body, err := json.Marshal(createUploadRequest{
		FileName:       upload.FileName,
		FileSize:       upload.FileSize,
		ChecksumSHA256: hex.EncodeToString(upload.ChecksumSHA256),
	})
	if err != nil {
		return domain.UploadSession{}, fmt.Errorf("encode upload request: %w", err)
	}
	request, err := c.newRequest(ctx, http.MethodPost, "/v1/uploads", bytes.NewReader(body), token)
	if err != nil {
		return domain.UploadSession{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", upload.IdempotencyKey)
	response, err := c.httpClient.Do(request)
	if err != nil {
		return domain.UploadSession{}, fmt.Errorf("create upload request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		return domain.UploadSession{}, decodeAPIError(response)
	}
	var payload uploadResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return domain.UploadSession{}, fmt.Errorf("decode upload response: %w", err)
	}
	return payload.session(), nil
}

func (c *Client) GetUploadState(ctx context.Context, token string, uploadID int64) (meetings.UploadState, error) {
	request, err := c.newRequest(ctx, http.MethodGet, "/v1/uploads/"+strconv.FormatInt(uploadID, 10), nil, token)
	if err != nil {
		return meetings.UploadState{}, err
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return meetings.UploadState{}, fmt.Errorf("get upload state request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return meetings.UploadState{}, decodeAPIError(response)
	}
	var payload uploadStateResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return meetings.UploadState{}, fmt.Errorf("decode upload state: %w", err)
	}
	return meetings.UploadState{Session: payload.uploadResponse.session(), ConfirmedParts: payload.ConfirmedParts}, nil
}

func (c *Client) PutPart(ctx context.Context, token string, uploadID int64, partNumber int, checksum []byte, body io.Reader) (domain.UploadPart, error) {
	path := "/v1/uploads/" + strconv.FormatInt(uploadID, 10) + "/parts/" + strconv.Itoa(partNumber)
	request, err := c.newRequest(ctx, http.MethodPut, path, body, token)
	if err != nil {
		return domain.UploadPart{}, err
	}
	request.Header.Set("X-Checksum-SHA256", hex.EncodeToString(checksum))
	response, err := c.httpClient.Do(request)
	if err != nil {
		return domain.UploadPart{}, fmt.Errorf("put upload part request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return domain.UploadPart{}, decodeAPIError(response)
	}
	var payload partResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return domain.UploadPart{}, fmt.Errorf("decode part response: %w", err)
	}
	decodedChecksum, err := hex.DecodeString(payload.ChecksumSHA256)
	if err != nil {
		return domain.UploadPart{}, fmt.Errorf("decode part checksum: %w", err)
	}
	return domain.UploadPart{UploadID: payload.UploadID, PartNumber: payload.PartNumber, Size: payload.Size, ChecksumSHA256: decodedChecksum}, nil
}

type createUploadRequest struct {
	FileName       string `json:"file_name"`
	FileSize       int64  `json:"file_size"`
	ChecksumSHA256 string `json:"checksum_sha256"`
}

type uploadResponse struct {
	ID             int64     `json:"id"`
	FileName       string    `json:"file_name"`
	FileSize       int64     `json:"file_size"`
	PartSize       int64     `json:"part_size"`
	PartCount      int       `json:"part_count"`
	ChecksumSHA256 string    `json:"checksum_sha256"`
	Status         string    `json:"status"`
	ExpiresAt      time.Time `json:"expires_at"`
}

func (r uploadResponse) session() domain.UploadSession {
	checksum, _ := hex.DecodeString(r.ChecksumSHA256)
	return domain.UploadSession{
		ID:             r.ID,
		FileName:       r.FileName,
		FileSize:       r.FileSize,
		PartSize:       r.PartSize,
		PartCount:      r.PartCount,
		ChecksumSHA256: checksum,
		Status:         domain.UploadStatus(r.Status),
		ExpiresAt:      r.ExpiresAt,
	}
}

type uploadStateResponse struct {
	uploadResponse
	ConfirmedParts []int `json:"confirmed_parts"`
}

type partResponse struct {
	UploadID       int64  `json:"upload_id"`
	PartNumber     int    `json:"part_number"`
	Size           int64  `json:"size"`
	ChecksumSHA256 string `json:"checksum_sha256"`
}

func (c *Client) CompleteUpload(ctx context.Context, token string, uploadID int64, completionKey string) (domain.CompletionResult, error) {
	request, err := c.newRequest(ctx, http.MethodPost, "/v1/uploads/"+strconv.FormatInt(uploadID, 10)+"/complete", nil, token)
	if err != nil {
		return domain.CompletionResult{}, err
	}
	request.Header.Set("Idempotency-Key", completionKey)
	response, err := c.httpClient.Do(request)
	if err != nil {
		return domain.CompletionResult{}, fmt.Errorf("complete upload request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		return domain.CompletionResult{}, decodeAPIError(response)
	}
	var payload struct {
		MeetingID int64 `json:"meeting_id"`
		JobID     int64 `json:"job_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return domain.CompletionResult{}, fmt.Errorf("decode complete response: %w", err)
	}
	return domain.CompletionResult{Meeting: domain.Meeting{ID: payload.MeetingID}, Job: domain.ProcessingJob{ID: payload.JobID}}, nil
}
