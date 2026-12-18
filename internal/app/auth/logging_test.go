package auth

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/platform/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestAuthLifecycleLoggingRedactsCredentials(t *testing.T) {
	service, _ := newTestService(t)
	core, entries := observer.New(zap.DebugLevel)
	ctx := logging.WithLogger(context.Background(), zap.New(core))
	result, err := service.Register(ctx, "sensitive-login", "sensitive-password")
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if _, err := service.Login(ctx, "sensitive-login", "sensitive-password"); err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if err := service.Logout(ctx, result.Token); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if _, err := service.Login(ctx, "missing-login", "wrong-password"); err == nil {
		t.Fatal("Login() with unknown credentials succeeded")
	}
	logs := entries.All()
	if len(logs) != 4 {
		t.Fatalf("log entries = %d, want 4", len(logs))
	}
	wantMessages := []string{"user registered", "session created", "session revoked", "session rejected"}
	for index, message := range wantMessages {
		if logs[index].Message != message {
			t.Errorf("message %d = %q, want %q", index, logs[index].Message, message)
		}
	}
	if logs[0].Level != zapcore.InfoLevel || logs[3].Level != zapcore.WarnLevel {
		t.Errorf("levels: registration=%s rejection=%s", logs[0].Level, logs[3].Level)
	}
	for _, log := range logs {
		serialized := fmt.Sprint(log.ContextMap())
		for _, sensitive := range []string{"sensitive-login", "sensitive-password", "missing-login", "wrong-password", result.Token} {
			if strings.Contains(serialized, sensitive) {
				t.Errorf("%q log contains %q: %#v", log.Message, sensitive, log.ContextMap())
			}
		}
	}
}
