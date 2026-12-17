package processing

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func BenchmarkScheduler(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		dispatcher := newFakeDispatcher(1)
		store := &fakePipelineStore{state: domain.PipelineState{NormalizedPath: "/audio/normalized.wav"}}
		speech := speechmock.New(speechmock.Scenario{Result: ports.TextResult{Text: "transcript", Language: "ru"}})
		llm := llmmock.New(llmmock.Scenario{Result: ports.TextResult{Text: "summary"}})
		pipeline := NewPipeline(store, &fakeAssembly{}, fakeMedia{}, speech, llm, time.Millisecond)
		pool, err := NewWorkerPool(dispatcher, pipeline, 1, time.Nanosecond, time.Second)
		if err != nil {
			b.Fatalf("NewWorkerPool() error = %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			pool.Run(ctx)
			close(done)
		}()
		<-dispatcher.finishedCh
		cancel()
		<-done
	}
}

func BenchmarkChunkText(b *testing.B) {
	text := strings.Repeat("Абзац с решением и договорённостями команды. ", 2048)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		chunks := ChunkText(text, 16000)
		if len(chunks) == 0 {
			b.Fatal("no chunks")
		}
	}
}
