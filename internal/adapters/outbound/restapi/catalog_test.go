package restapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMeetingStatusClientDiagnostics(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantReason string
	}{
		{
			name:       "failed with safe reason",
			body:       `{"meeting_id":11,"status":"failed","stage":"failed","reason_code":"permanent","reason":"speech recognition failed"}`,
			wantReason: "speech recognition failed",
		},
		{
			name: "legacy response without reason",
			body: `{"meeting_id":11,"status":"failed","stage":"failed","reason_code":"permanent"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/meetings/11/status" {
					t.Errorf("path = %q", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			client, err := NewClient(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			status, err := client.GetMeetingStatus(context.Background(), "token", 11)
			if err != nil {
				t.Fatalf("GetMeetingStatus() error = %v", err)
			}
			if status.ReasonCode == nil || *status.ReasonCode != "permanent" {
				t.Errorf("reason_code = %v", status.ReasonCode)
			}
			if tt.wantReason == "" && status.Reason != nil {
				t.Errorf("legacy reason = %q, want nil", *status.Reason)
			}
			if tt.wantReason != "" && (status.Reason == nil || *status.Reason != tt.wantReason) {
				t.Errorf("reason = %v, want %q", status.Reason, tt.wantReason)
			}
		})
	}
}
