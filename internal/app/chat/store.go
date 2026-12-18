package chat

import (
	"context"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

const ChatResultTTL = time.Minute

type ChatRequestStore interface {
	Create(context.Context, domain.ChatRequest) error
	Get(context.Context, int64, domain.ChatRequestID) (domain.ChatRequest, error)
	Claim(context.Context) (domain.ChatRequest, error)
	Retry(context.Context, domain.ChatRequestID, int, int, time.Time, string) error
	Complete(context.Context, domain.ChatRequestID, string) error
	Fail(context.Context, domain.ChatRequestID, string, string) error
	Ack(context.Context, int64, domain.ChatRequestID) error
	DeleteExpired(context.Context) (int, error)
}
