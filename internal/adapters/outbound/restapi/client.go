package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
}

func NewClient(baseURL string, httpClient *http.Client) (*Client, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid API URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("API URL must use HTTP or HTTPS")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("API URL must not contain credentials")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{baseURL: parsed, httpClient: httpClient}, nil
}

func (c *Client) Register(ctx context.Context, login, password string) (auth.Result, error) {
	return c.authenticate(ctx, "/v1/auth/register", login, password, http.StatusCreated)
}

func (c *Client) Login(ctx context.Context, login, password string) (auth.Result, error) {
	return c.authenticate(ctx, "/v1/auth/login", login, password, http.StatusOK)
}

func (c *Client) Logout(ctx context.Context, token string) error {
	request, err := c.newRequest(ctx, http.MethodPost, "/v1/auth/logout", nil, token)
	if err != nil {
		return err
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("logout request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return decodeAPIError(response)
	}
	return nil
}

func (c *Client) authenticate(ctx context.Context, path, login, password string, wantStatus int) (auth.Result, error) {
	body, err := json.Marshal(credentialsRequest{Login: login, Password: password})
	if err != nil {
		return auth.Result{}, fmt.Errorf("encode credentials: %w", err)
	}
	request, err := c.newRequest(ctx, http.MethodPost, path, bytes.NewReader(body), "")
	if err != nil {
		return auth.Result{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return auth.Result{}, fmt.Errorf("authentication request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != wantStatus {
		return auth.Result{}, decodeAPIError(response)
	}
	var payload authResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return auth.Result{}, fmt.Errorf("decode authentication response: %w", err)
	}
	return auth.Result{
		User:      domain.User{ID: payload.UserID, Login: payload.Login},
		Token:     payload.Token,
		ExpiresAt: payload.ExpiresAt,
	}, nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader, token string) (*http.Request, error) {
	reference, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse API path: %w", err)
	}
	endpoint := c.baseURL.JoinPath(reference.Path)
	endpoint.RawQuery = reference.RawQuery
	request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return nil, fmt.Errorf("create API request: %w", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request, nil
}

func decodeAPIError(response *http.Response) error {
	var payload errorResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil || strings.TrimSpace(payload.Error) == "" {
		return &APIError{StatusCode: response.StatusCode, Message: response.Status}
	}
	return &APIError{StatusCode: response.StatusCode, Message: payload.Error}
}

type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API returned %d: %s", e.StatusCode, e.Message)
}

type credentialsRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type authResponse struct {
	UserID    int64     `json:"user_id"`
	Login     string    `json:"login"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type errorResponse struct {
	Error string `json:"error"`
}
