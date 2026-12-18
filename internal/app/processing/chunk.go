package processing

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type TextChunk struct {
	Text  string
	Start int64
	End   int64
}

func ChunkText(text string, maxBytes int) []TextChunk {
	chunks := make([]TextChunk, 0)
	if text == "" || maxBytes <= 0 {
		return chunks
	}
	builder := chunkBuilder{text: text, maxBytes: maxBytes, chunks: chunks}
	for _, paragraph := range textRanges(text, splitParagraphs) {
		if len(paragraph.text) <= maxBytes {
			builder.append(paragraph)
			continue
		}
		builder.flush()
		for _, sentence := range textRanges(paragraph.text, splitSentences) {
			sentence.start += paragraph.start
			sentence.end += paragraph.start
			if len(sentence.text) > maxBytes {
				builder.flush()
				builder.appendHard(sentence)
				continue
			}
			builder.append(sentence)
		}
	}
	builder.flush()
	return builder.chunks
}

type textRange struct {
	text       string
	start, end int64
}

type chunkBuilder struct {
	text         string
	maxBytes     int
	chunks       []TextChunk
	currentStart int64
	currentEnd   int64
	hasCurrent   bool
}

func (b *chunkBuilder) append(segment textRange) {
	if segment.text == "" {
		return
	}
	if b.hasCurrent && segment.end-b.currentStart > int64(b.maxBytes) {
		b.flush()
	}
	if !b.hasCurrent {
		b.currentStart = segment.start
		b.hasCurrent = true
	}
	b.currentEnd = segment.end
}

func (b *chunkBuilder) appendHard(segment textRange) {
	for start := 0; start < len(segment.text); {
		end := min(start+b.maxBytes, len(segment.text))
		for end > start && end < len(segment.text) && !utf8.RuneStart(segment.text[end]) {
			end--
		}
		if end == start {
			_, size := utf8.DecodeRuneInString(segment.text[start:])
			end = start + size
		}
		b.chunks = append(b.chunks, TextChunk{
			Text:  segment.text[start:end],
			Start: segment.start + int64(start),
			End:   segment.start + int64(end),
		})
		start = end
	}
}

func (b *chunkBuilder) flush() {
	if !b.hasCurrent {
		return
	}
	b.chunks = append(b.chunks, TextChunk{Text: b.text[b.currentStart:b.currentEnd], Start: b.currentStart, End: b.currentEnd})
	b.hasCurrent = false
}

func textRanges(text string, split func(string) []textRange) []textRange {
	return split(text)
}

func splitParagraphs(text string) []textRange {
	ranges := make([]textRange, 0)
	start := 0
	for index := 0; index < len(text); {
		delimiter := 0
		switch {
		case strings.HasPrefix(text[index:], "\r\n\r\n"):
			delimiter = 4
		case strings.HasPrefix(text[index:], "\n\n"):
			delimiter = 2
		}
		if delimiter == 0 {
			index++
			continue
		}
		end := index + delimiter
		ranges = append(ranges, textRange{text: text[start:end], start: int64(start), end: int64(end)})
		start = end
		index = end
	}
	if start < len(text) {
		ranges = append(ranges, textRange{text: text[start:], start: int64(start), end: int64(len(text))})
	}
	return ranges
}

func splitSentences(text string) []textRange {
	ranges := make([]textRange, 0)
	start := 0
	for index, r := range text {
		if !strings.ContainsRune(".!?…", r) {
			continue
		}
		end := index + utf8.RuneLen(r)
		for end < len(text) {
			next, size := utf8.DecodeRuneInString(text[end:])
			if !unicode.IsSpace(next) {
				break
			}
			end += size
		}
		ranges = append(ranges, textRange{text: text[start:end], start: int64(start), end: int64(end)})
		start = end
	}
	if start < len(text) {
		ranges = append(ranges, textRange{text: text[start:], start: int64(start), end: int64(len(text))})
	}
	return ranges
}
