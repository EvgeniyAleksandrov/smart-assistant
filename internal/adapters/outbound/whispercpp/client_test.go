package whispercpp_test

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/whispercpp"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

func TestClientStreamsMultipartAndAcceptsEmptyText(t *testing.T) {
	for _, text := range []string{"Распознанный текст", ""} {
		t.Run(fmt.Sprintf("text_%q", text), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/inference" || r.Method != http.MethodPost {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if mediaType != "multipart/form-data" {
					t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
				}
				reader, err := r.MultipartReader()
				if err != nil {
					t.Errorf("multipart reader: %v", err)
					return
				}
				fields := make(map[string]string)
				var fileBytes int64
				for {
					part, err := reader.NextPart()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Errorf("read multipart: %v", err)
						return
					}
					if part.FormName() == "file" {
						fileBytes, err = io.Copy(io.Discard, part)
						if err != nil {
							t.Errorf("stream WAV: %v", err)
						}
						continue
					}
					value, err := io.ReadAll(io.LimitReader(part, 100))
					if err == nil {
						fields[part.FormName()] = string(value)
					}
				}
				if fields["response_format"] != "json" || fields["language"] != "ru" || fileBytes == 0 {
					t.Errorf("multipart fields/file = %+v/%d", fields, fileBytes)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"text":%q}`, text)
			}))
			defer server.Close()
			client, err := whispercpp.New(whispercpp.Config{
				BaseURL: server.URL, Model: "small", Language: "ru", HTTPClient: server.Client(),
			})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "part.wav")
			if err := os.WriteFile(path, []byte("RIFFtest-WAV-data"), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := client.Transcribe(context.Background(), path)
			if err != nil {
				t.Fatalf("Transcribe() error = %v", err)
			}
			if result.Text != text || result.Language != "ru" || result.Provider != ports.ProviderWhisperCPP || result.Model != "small" {
				t.Errorf("result = %+v", result)
			}
			if calls.Load() != 1 {
				t.Errorf("HTTP calls = %d, want 1", calls.Load())
			}
		})
	}
}
