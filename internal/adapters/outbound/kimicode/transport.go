package kimicode

import (
	"fmt"
	"io"
	"net/http"
)

type limitedTransport struct {
	base  http.RoundTripper
	limit int64
}

func withErrorBodyLimit(client *http.Client, limit int64) *http.Client {
	copy := *client
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	copy.Transport = limitedTransport{base: transport, limit: limit}
	return &copy
}

func (t limitedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil || response.StatusCode < 400 {
		return response, err
	}
	response.Body = &limitedResponseBody{reader: response.Body, remaining: t.limit, statusCode: response.StatusCode, header: response.Header}
	return response, nil
}

type limitedResponseBody struct {
	reader     io.ReadCloser
	remaining  int64
	statusCode int
	header     http.Header
}

func (b *limitedResponseBody) Read(buffer []byte) (int, error) {
	if b.remaining > 0 {
		if int64(len(buffer)) > b.remaining {
			buffer = buffer[:b.remaining]
		}
		read, err := b.reader.Read(buffer)
		b.remaining -= int64(read)
		return read, err
	}
	var probe [1]byte
	read, err := b.reader.Read(probe[:])
	if read > 0 {
		return 0, &errorBodyLimitError{statusCode: b.statusCode, header: b.header}
	}
	return 0, err
}

func (b *limitedResponseBody) Close() error {
	return b.reader.Close()
}

type errorBodyLimitError struct {
	statusCode int
	header     http.Header
}

func (e *errorBodyLimitError) Error() string {
	return fmt.Sprintf("provider error response exceeds limit for status %d", e.statusCode)
}
