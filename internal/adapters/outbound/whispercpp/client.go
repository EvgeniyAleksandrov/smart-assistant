package whispercpp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

const maxResponseBytes = 4 << 20

type Config struct {
	BaseURL    string
	Model      string
	Language   string
	HTTPClient *http.Client
}

type Client struct {
	baseURL    string
	model      string
	language   string
	httpClient *http.Client
}

func New(config Config) (*Client, error) {
	endpoint, err := url.ParseRequestURI(config.BaseURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return nil, fmt.Errorf("invalid whisper.cpp base URL")
	}
	if !localHost(endpoint.Hostname()) {
		return nil, fmt.Errorf("whisper.cpp endpoint must be localhost or private")
	}
	if config.Model == "" || config.Language == "" {
		return nil, fmt.Errorf("whisper.cpp model and language are required")
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{
		baseURL:    strings.TrimRight(config.BaseURL, "/") + "/inference",
		model:      config.Model,
		language:   config.Language,
		httpClient: httpClient,
	}, nil
}

func (c *Client) Transcribe(ctx context.Context, path string) (ports.TextResult, error) {
	file, err := os.Open(path)
	if err != nil {
		return ports.TextResult{}, fmt.Errorf("open WAV part")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ports.TextResult{}, fmt.Errorf("stat WAV part")
	}
	var prefix bytes.Buffer
	multipartWriter := multipart.NewWriter(&prefix)
	if err := multipartWriter.WriteField("response_format", "json"); err != nil {
		return ports.TextResult{}, fmt.Errorf("build multipart request")
	}
	if err := multipartWriter.WriteField("language", c.language); err != nil {
		return ports.TextResult{}, fmt.Errorf("build multipart request")
	}
	if _, err := multipartWriter.CreateFormFile("file", filepath.Base(path)); err != nil {
		return ports.TextResult{}, fmt.Errorf("build multipart request")
	}
	trailer := "\r\n--" + multipartWriter.Boundary() + "--\r\n"
	body := io.MultiReader(bytes.NewReader(prefix.Bytes()), file, strings.NewReader(trailer))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, body)
	if err != nil {
		return ports.TextResult{}, fmt.Errorf("build whisper.cpp request")
	}
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	request.ContentLength = int64(prefix.Len()) + info.Size() + int64(len(trailer))
	response, err := c.httpClient.Do(request)
	if err != nil {
		return ports.TextResult{}, classifyError(err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return ports.TextResult{}, statusError(response.StatusCode, response.Header)
	}
	limited := &io.LimitedReader{R: response.Body, N: maxResponseBytes + 1}
	var payload struct {
		Text string `json:"text"`
	}
	decoder := json.NewDecoder(limited)
	if err := decoder.Decode(&payload); err != nil || limited.N <= 0 {
		return ports.TextResult{}, &ports.ProviderError{Kind: ports.ProviderPermanent, Provider: ports.ProviderWhisperCPP}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ports.TextResult{}, &ports.ProviderError{Kind: ports.ProviderPermanent, Provider: ports.ProviderWhisperCPP}
	}
	return ports.TextResult{
		Text:     payload.Text,
		Language: c.language,
		Provider: ports.ProviderWhisperCPP,
		Model:    c.model,
	}, nil
}

func localHost(host string) bool {
	if strings.EqualFold(host, "localhost") || !strings.Contains(host, ".") {
		return true
	}
	if address, err := netip.ParseAddr(host); err == nil {
		return address.IsLoopback() || address.IsPrivate()
	}
	return false
}

var _ ports.SpeechClient = (*Client)(nil)
