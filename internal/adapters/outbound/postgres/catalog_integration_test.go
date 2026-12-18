//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/postgres"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/meetings"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestCatalogOwnershipAndNotReady(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping PostgreSQL integration test in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := tcpostgres.Run(ctx,
		"postgres:16-alpine",
		tcpostgres.WithDatabase("assistant"),
		tcpostgres.WithUsername("assistant"),
		tcpostgres.WithPassword("test-password"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start PostgreSQL container: %v", err)
	}
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Errorf("terminate PostgreSQL container: %v", err)
		}
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("container connection string: %v", err)
	}
	if err := postgres.Migrate(dsn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	pool, err := postgres.NewPool(ctx, dsn, postgres.PoolConfig{MaxConns: 3, MinConns: 1, MaxConnLifetime: time.Minute})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer pool.Close()
	var ownerID, otherOwnerID int64
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('catalog-owner') RETURNING id").Scan(&ownerID); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	if err := pool.QueryRow(ctx, "INSERT INTO users (login) VALUES ('catalog-other') RETURNING id").Scan(&otherOwnerID); err != nil {
		t.Fatalf("insert other owner: %v", err)
	}
	var ownMeetingID, foreignMeetingID int64
	for index, owner := range []int64{ownerID, ownerID, otherOwnerID} {
		var uploadID, meetingID int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO upload_sessions (owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, expires_at)
			VALUES ($1, $2, 'catalog.wav', 4, 4, 1, $3, 'completed', $4) RETURNING id`,
			owner,
			"catalog-key-"+string(rune('a'+index)),
			make([]byte, 32),
			time.Now().Add(time.Hour),
		).Scan(&uploadID); err != nil {
			t.Fatalf("insert upload: %v", err)
		}
		if err := pool.QueryRow(ctx,
			"INSERT INTO meetings (owner_id, upload_id, name, original_file_name) VALUES ($1, $2, 'catalog.wav', 'catalog.wav') RETURNING id",
			owner,
			uploadID,
		).Scan(&meetingID); err != nil {
			t.Fatalf("insert meeting: %v", err)
		}
		if _, err := pool.Exec(ctx, "INSERT INTO processing_jobs (meeting_id, status, stage) VALUES ($1, 'queued', 'transcribing')", meetingID); err != nil {
			t.Fatalf("insert job: %v", err)
		}
		if index == 0 {
			ownMeetingID = meetingID
		} else if index == 2 {
			foreignMeetingID = meetingID
		}
	}
	service := meetings.NewCatalogService(postgres.NewCatalogStore(pool))
	items, err := service.List(ctx, ownerID, 50)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 2 {
		t.Errorf("own meetings = %d, want 2", len(items))
	}
	for _, item := range items {
		if item.Meeting.OwnerID != ownerID {
			t.Errorf("foreign meeting in list: %+v", item)
		}
	}
	if _, err := service.Transcription(ctx, ownerID, ownMeetingID); !errors.Is(err, domain.ErrMaterialNotReady) {
		t.Errorf("Transcription() error = %v, want ErrMaterialNotReady", err)
	}
	_, missingErr := service.Get(ctx, ownerID, 999999)
	_, foreignErr := service.Get(ctx, ownerID, foreignMeetingID)
	if !errors.Is(missingErr, domain.ErrMeetingNotFound) || !errors.Is(foreignErr, domain.ErrMeetingNotFound) {
		t.Fatalf("resource hiding errors = %v and %v", missingErr, foreignErr)
	}
	if missingErr.Error() != foreignErr.Error() {
		t.Errorf("missing and foreign errors differ: %q and %q", missingErr, foreignErr)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, 'Обсуждение договорённостей и сроков 50%', 'ru', 'mock', 'model')",
		ownMeetingID,
	); err != nil {
		t.Fatalf("insert transcription: %v", err)
	}
	transcription, err := service.Transcription(ctx, ownerID, ownMeetingID)
	if err != nil {
		t.Fatalf("ready Transcription() error = %v", err)
	}
	if transcription.Text != "Обсуждение договорённостей и сроков 50%" || transcription.Provider != "mock" {
		t.Errorf("transcription = %+v", transcription)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO transcriptions (meeting_id, text, language, provider, model) VALUES ($1, 'секретный материал', 'ru', 'mock', 'model')",
		foreignMeetingID,
	); err != nil {
		t.Fatalf("insert foreign transcription: %v", err)
	}
	search := meetings.NewSearchService(postgres.NewSearchStore(pool))
	for _, tt := range []struct {
		name      string
		query     string
		wantCount int
	}{
		{name: "full word", query: "договорённостей", wantCount: 1},
		{name: "substring fallback", query: "говорённост", wantCount: 1},
		{name: "literal percent", query: "%", wantCount: 1},
		{name: "escaped underscore", query: "_", wantCount: 0},
		{name: "foreign data hidden", query: "секретный", wantCount: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			results, err := search.Search(ctx, ownerID, tt.query, 50)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Search(%q) returned %d results, want %d: %+v", tt.query, len(results), tt.wantCount, results)
			}
			for _, result := range results {
				if result.MeetingID != ownMeetingID {
					t.Errorf("unexpected meeting in search: %+v", result)
				}
				if result.Snippet == "" {
					t.Errorf("empty search snippet: %+v", result)
				}
			}
		})
	}
	if _, err := search.Search(ctx, ownerID, " ", 50); !errors.Is(err, domain.ErrInvalidSearch) {
		t.Errorf("empty Search() error = %v, want ErrInvalidSearch", err)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO summaries (meeting_id, text, provider, model) VALUES ($1, 'Выжимка договорённостей', 'mock', 'model')",
		ownMeetingID,
	); err != nil {
		t.Fatalf("insert summary: %v", err)
	}
	llm := llmmock.New()
	chat, err := meetings.NewChatService(postgres.NewCatalogStore(pool), postgres.NewSearchStore(pool), llm, 12000, 3)
	if err != nil {
		t.Fatalf("NewChatService() error = %v", err)
	}
	contextText, err := chat.BuildContext(ctx, ownerID, ownMeetingID, "договорённостей")
	if err != nil {
		t.Fatalf("BuildContext() error = %v", err)
	}
	if !strings.Contains(contextText, "Выжимка договорённостей") || !strings.Contains(contextText, "договор") || strings.Contains(contextText, "секретный") {
		t.Errorf("unexpected chat context: %s", contextText)
	}
	if _, err := chat.Ask(ctx, ownerID, ownMeetingID, "Что решили?"); err != nil {
		t.Fatalf("Ask() error = %v", err)
	}
	if llm.Calls() != 1 {
		t.Errorf("LLM calls = %d, want 1", llm.Calls())
	}
	if _, err := chat.Ask(ctx, ownerID, foreignMeetingID, "Что решили?"); !errors.Is(err, domain.ErrMeetingNotFound) {
		t.Errorf("foreign Ask() error = %v, want ErrMeetingNotFound", err)
	}
	if llm.Calls() != 1 {
		t.Error("LLM called for foreign meeting")
	}
}
