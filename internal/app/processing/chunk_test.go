package processing

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestChunkText(t *testing.T) {
	paragraphs := "Первый абзац.\n\nВторой абзац.\n\nТретий абзац."
	firstParagraphEnd := strings.Index(paragraphs, "Второй")
	tests := []struct {
		name      string
		text      string
		maxBytes  int
		wantCount int
	}{
		{name: "empty", text: "", maxBytes: 10, wantCount: 0},
		{name: "zero limit", text: "text", maxBytes: 0, wantCount: 0},
		{name: "exact boundary", text: "привет", maxBytes: len("привет"), wantCount: 1},
		{name: "paragraphs", text: paragraphs, maxBytes: firstParagraphEnd, wantCount: 3},
		{name: "sentences", text: "Первое. Второе! Третье?", maxBytes: len("Первое. "), wantCount: 3},
		{name: "UTF-8 hard split", text: "Привет🙂", maxBytes: 5, wantCount: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chunks := ChunkText(tt.text, tt.maxBytes)
			if len(chunks) != tt.wantCount {
				t.Errorf("chunk count = %d, want %d: %+v", len(chunks), tt.wantCount, chunks)
			}
			var joined strings.Builder
			var previousEnd int64
			for _, chunk := range chunks {
				if !utf8.ValidString(chunk.Text) {
					t.Errorf("invalid UTF-8 chunk: %q", chunk.Text)
				}
				if len(chunk.Text) > tt.maxBytes && tt.maxBytes > 0 {
					t.Errorf("chunk exceeds limit: %d > %d", len(chunk.Text), tt.maxBytes)
				}
				if chunk.Start != previousEnd || tt.text[chunk.Start:chunk.End] != chunk.Text {
					t.Errorf("invalid source range: %+v", chunk)
				}
				previousEnd = chunk.End
				joined.WriteString(chunk.Text)
			}
			if tt.maxBytes > 0 && joined.String() != tt.text {
				t.Errorf("content changed: %q != %q", joined.String(), tt.text)
			}
		})
	}
}
