package httpapi

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestUploadEndpoints(t *testing.T) {
	authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7, Login: "alice"}}}
	service := &fakeUploadService{session: domain.UploadSession{
		ID:             11,
		FileName:       "meeting.wav",
		FileSize:       10,
		PartSize:       4,
		PartCount:      3,
		ChecksumSHA256: bytes.Repeat([]byte{1}, 32),
		Status:         domain.UploadOpen,
		ExpiresAt:      time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}}
	router := NewRouter(authService)
	MountUploads(router, service, authService)

	t.Run("create upload", func(t *testing.T) {
		response := performUploadRequest(router, http.MethodPost, "/v1/uploads", `{"file_name":"meeting.wav","file_size":10,"checksum_sha256":"`+strings.Repeat("01", 32)+`"}`, "upload-key", "")
		if response.Code != http.StatusCreated {
			t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
		}
	})
}

func TestUploadPartErrorStatuses(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "not found", err: domain.ErrUploadNotFound, want: http.StatusNotFound},
		{name: "conflict", err: domain.ErrUploadConflict, want: http.StatusConflict},
		{name: "checksum conflict", err: domain.ErrChecksumMismatch, want: http.StatusConflict},
		{name: "expired conflict", err: domain.ErrUploadExpired, want: http.StatusConflict},
		{name: "too large", err: ports.ErrFileTooLarge, want: http.StatusRequestEntityTooLarge},
		{name: "unexpected size", err: ports.ErrUnexpectedFileSize, want: http.StatusUnprocessableEntity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
			service := &fakeUploadService{err: tt.err}
			router := NewRouter(authService)
			MountUploads(router, service, authService)
			response := performUploadRequest(router, http.MethodPut, "/v1/uploads/11/parts/1", "data", "", strings.Repeat("01", 32))
			if response.Code != tt.want {
				t.Errorf("status = %d, body = %s, want %d", response.Code, response.Body.String(), tt.want)
			}
		})
	}
}

func TestPutPartStreamsRequestBody(t *testing.T) {
	authService := &fakeAuthService{result: auth.Result{User: domain.User{ID: 7}}}
	service := &fakeUploadService{}
	service.put = func(_ context.Context, _, _ int64, _ int, _ []byte, body io.Reader) (domain.UploadPart, error) {
		buffer := make([]byte, 512)
		var size int64
		for {
			n, err := body.Read(buffer)
			size += int64(n)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return domain.UploadPart{}, err
			}
		}
		return domain.UploadPart{UploadID: 11, PartNumber: 1, Size: size, ChecksumSHA256: make([]byte, 32)}, nil
	}
	router := NewRouter(authService)
	MountUploads(router, service, authService)
	body := &trackingReader{remaining: 2 << 20}
	request := httptest.NewRequest(http.MethodPut, "/v1/uploads/11/parts/1", body)
	request.Header.Set("Authorization", "Bearer valid-token")
	request.Header.Set("X-Checksum-SHA256", strings.Repeat("00", 32))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if body.maxBuffer > 512 {
		t.Errorf("handler requested a %d-byte read; part was buffered", body.maxBuffer)
	}
	if body.readCalls < 2 {
		t.Errorf("body was read %d time, want streaming reads", body.readCalls)
	}
	var payload partResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Size != 2<<20 || payload.ChecksumSHA256 != hex.EncodeToString(make([]byte, 32)) {
		t.Errorf("part response = %+v", payload)
	}
}

func performUploadRequest(handler http.Handler, method, path, body, idempotencyKey, checksum string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer valid-token")
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	if checksum != "" {
		request.Header.Set("X-Checksum-SHA256", checksum)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type fakeUploadService struct {
	session domain.UploadSession
	part    domain.UploadPart
	err     error
	put     func(context.Context, int64, int64, int, []byte, io.Reader) (domain.UploadPart, error)
}

func (s *fakeUploadService) CreateUpload(context.Context, int64, meetings.CreateUploadRequest) (domain.UploadSession, error) {
	return s.session, s.err
}

func (s *fakeUploadService) PutPart(ctx context.Context, ownerID, uploadID int64, number int, checksum []byte, body io.Reader) (domain.UploadPart, error) {
	if s.put != nil {
		return s.put(ctx, ownerID, uploadID, number, checksum, body)
	}
	return s.part, s.err
}

func (s *fakeUploadService) UploadState(context.Context, int64, int64) (meetings.UploadState, error) {
	return meetings.UploadState{Session: s.session, ConfirmedParts: []int{}}, s.err
}

func (s *fakeUploadService) CompleteUpload(context.Context, int64, int64, string) (domain.CompletionResult, error) {
	return domain.CompletionResult{Meeting: domain.Meeting{ID: 21}, Job: domain.ProcessingJob{ID: 31}}, s.err
}

type trackingReader struct {
	remaining int
	maxBuffer int
	readCalls int
}

func (r *trackingReader) Read(buffer []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	r.readCalls++
	if len(buffer) > r.maxBuffer {
		r.maxBuffer = len(buffer)
	}
	n := min(len(buffer), r.remaining)
	for i := range n {
		buffer[i] = 'a'
	}
	r.remaining -= n
	return n, nil
}
