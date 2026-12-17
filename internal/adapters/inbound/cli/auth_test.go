package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/credentialfile"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestAuthCommandsSaveUseAndDeleteToken(t *testing.T) {
	for _, commandName := range []string{"register", "login"} {
		t.Run(commandName, func(t *testing.T) {
			const (
				token    = "super-secret-session-token"
				password = "super-secret-password"
			)
			store, credentialPath := newTestCredentialStore(t)
			client := &fakeAuthClient{result: auth.Result{
				User:      domain.User{ID: 7, Login: "alice"},
				Token:     token,
				ExpiresAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			}}
			command := NewRootCommand(client, store, fakePasswordReader{password: password})
			command.SetArgs([]string{"auth", commandName, "alice"})
			var output bytes.Buffer
			command.SetOut(&output)
			command.SetErr(&output)
			if err := command.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			stored, err := store.Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if stored.Token != token {
				t.Errorf("stored token = %q, want %q", stored.Token, token)
			}
			info, err := os.Stat(credentialPath)
			if err != nil {
				t.Fatalf("Stat() error = %v", err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("credential mode = %o, want 600", info.Mode().Perm())
			}
			if strings.Contains(output.String(), token) || strings.Contains(output.String(), password) {
				t.Errorf("CLI output contains a secret: %s", output.String())
			}

			output.Reset()
			logout := NewRootCommand(client, store, fakePasswordReader{})
			logout.SetArgs([]string{"auth", "logout"})
			logout.SetOut(&output)
			logout.SetErr(&output)
			if err := logout.Execute(); err != nil {
				t.Fatalf("logout Execute() error = %v", err)
			}
			if client.logoutToken != token {
				t.Errorf("logout token = %q, want %q", client.logoutToken, token)
			}
			if _, err := os.Stat(credentialPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("credential file still exists: %v", err)
			}
			if strings.Contains(output.String(), token) || strings.Contains(output.String(), password) {
				t.Errorf("logout output contains a secret: %s", output.String())
			}
		})
	}
}

func TestLogoutKeepsCredentialsWhenServerRejects(t *testing.T) {
	store := newTestCredentialStoreWithoutPath(t)
	client := &fakeAuthClient{result: auth.Result{User: domain.User{ID: 7, Login: "alice"}, Token: "token"}}
	command := NewRootCommand(client, store, fakePasswordReader{password: "password"})
	command.SetArgs([]string{"auth", "login", "alice"})
	if err := command.Execute(); err != nil {
		t.Fatalf("login Execute() error = %v", err)
	}
	client.err = errors.New("server unavailable")
	logout := NewRootCommand(client, store, fakePasswordReader{})
	logout.SetArgs([]string{"auth", "logout"})
	if err := logout.Execute(); err == nil {
		t.Fatal("logout succeeded during server error")
	}
	if _, err := store.Load(); err != nil {
		t.Errorf("credentials removed after failed logout: %v", err)
	}
}

type fakePasswordReader struct {
	password string
}

func (r fakePasswordReader) ReadPassword() (string, error) {
	return r.password, nil
}

type fakeAuthClient struct {
	result      auth.Result
	err         error
	logoutToken string
}

func (c *fakeAuthClient) Register(context.Context, string, string) (auth.Result, error) {
	return c.result, c.err
}

func (c *fakeAuthClient) Login(context.Context, string, string) (auth.Result, error) {
	return c.result, c.err
}

func (c *fakeAuthClient) Logout(_ context.Context, token string) error {
	c.logoutToken = token
	return c.err
}

func newTestCredentialStore(t *testing.T) (*credentialfile.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credentials.json")
	return credentialfile.NewStore(path), path
}

func newTestCredentialStoreWithoutPath(t *testing.T) *credentialfile.Store {
	t.Helper()
	store, _ := newTestCredentialStore(t)
	return store
}
