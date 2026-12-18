package auth

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
)

func TestRegisterCreatesUserCredentialsAndSession(t *testing.T) {
	service, store := newTestService(t)
	result, err := service.Register(context.Background(), "alice", "correct-horse")
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if result.User.ID != 1 || result.User.Login != "alice" {
		t.Errorf("registered user = %+v", result.User)
	}
	if result.Token == "" || len(store.sessions) != 1 {
		t.Fatalf("token or session missing: token=%q sessions=%d", result.Token, len(store.sessions))
	}
	credentials := store.credentials[result.User.ID]
	if !service.passwords.Verify("correct-horse", credentials) {
		t.Error("stored Argon2id hash does not match password")
	}
	if service.passwords.Verify("wrong-password", credentials) {
		t.Error("stored Argon2id hash matches wrong password")
	}
	tokenHash, err := HashToken(result.Token)
	if err != nil {
		t.Fatalf("HashToken() error = %v", err)
	}
	if !bytes.Equal(tokenHash, store.sessions[1].TokenHash) {
		t.Error("session does not contain hash of returned token")
	}
	if bytes.Equal([]byte(result.Token), store.sessions[1].TokenHash) {
		t.Error("session contains raw token")
	}
}

func TestRegisterRejectsDuplicateLogin(t *testing.T) {
	service, store := newTestService(t)
	if _, err := service.Register(context.Background(), "alice", "correct-horse"); err != nil {
		t.Fatalf("first Register() error = %v", err)
	}
	if _, err := service.Register(context.Background(), "alice", "another-password"); !errors.Is(err, domain.ErrLoginTaken) {
		t.Fatalf("second Register() error = %v, want ErrLoginTaken", err)
	}
	if len(store.users) != 1 || len(store.sessions) != 1 {
		t.Errorf("duplicate registration changed state: users=%d sessions=%d", len(store.users), len(store.sessions))
	}
}

func TestRegisterRollsBackWhenSessionCreationFails(t *testing.T) {
	service, store := newTestService(t)
	store.sessionErr = errors.New("session insert failed")
	if _, err := service.Register(context.Background(), "alice", "correct-horse"); !errors.Is(err, store.sessionErr) {
		t.Fatalf("Register() error = %v, want %v", err, store.sessionErr)
	}
	if len(store.users) != 0 || len(store.credentials) != 0 || len(store.sessions) != 0 {
		t.Errorf("failed registration left state: users=%d credentials=%d sessions=%d", len(store.users), len(store.credentials), len(store.sessions))
	}
}

func newTestService(t *testing.T) (*Service, *memoryRegistrationStore) {
	t.Helper()
	passwords, err := NewArgon2id(Argon2Params{
		MemoryKiB:   1024,
		Iterations:  1,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	})
	if err != nil {
		t.Fatalf("NewArgon2id() error = %v", err)
	}
	store := newMemoryRegistrationStore()
	service := NewService(store, passwords, RandomTokenGenerator{}, time.Hour)
	service.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	return service, store
}

type memoryRegistrationStore struct {
	users       map[int64]domain.User
	credentials map[int64]domain.Credentials
	sessions    map[int64]domain.Session
	sessionErr  error
}

func newMemoryRegistrationStore() *memoryRegistrationStore {
	return &memoryRegistrationStore{
		users:       make(map[int64]domain.User),
		credentials: make(map[int64]domain.Credentials),
		sessions:    make(map[int64]domain.Session),
	}
}

func (s *memoryRegistrationStore) Register(_ context.Context, registration Registration) (domain.User, error) {
	for _, user := range s.users {
		if user.Login == registration.Login {
			return domain.User{}, domain.ErrLoginTaken
		}
	}
	users := maps.Clone(s.users)
	credentials := maps.Clone(s.credentials)
	sessions := maps.Clone(s.sessions)
	id := int64(len(users) + 1)
	user := domain.User{ID: id, Login: registration.Login, CreatedAt: registration.Session.CreatedAt}
	users[id] = user
	userCredentials := registration.Credentials
	userCredentials.UserID = id
	credentials[id] = userCredentials
	if s.sessionErr != nil {
		return domain.User{}, s.sessionErr
	}
	session := registration.Session
	session.ID = id
	session.UserID = id
	sessions[id] = session
	s.users = users
	s.credentials = credentials
	s.sessions = sessions
	return user, nil
}

func (s *memoryRegistrationStore) CredentialsByLogin(_ context.Context, login string) (domain.User, domain.Credentials, error) {
	for _, user := range s.users {
		if user.Login == login {
			return user, s.credentials[user.ID], nil
		}
	}
	return domain.User{}, domain.Credentials{}, domain.ErrInvalidCredentials
}

func (s *memoryRegistrationStore) CreateSession(_ context.Context, session domain.Session) (domain.Session, error) {
	session.ID = int64(len(s.sessions) + 1)
	s.sessions[session.ID] = session
	return session, nil
}

func (s *memoryRegistrationStore) SessionByTokenHash(_ context.Context, hash []byte) (domain.Session, error) {
	for _, session := range s.sessions {
		if bytes.Equal(session.TokenHash, hash) {
			return session, nil
		}
	}
	return domain.Session{}, domain.ErrSessionNotFound
}

func (s *memoryRegistrationStore) RevokeSession(_ context.Context, hash []byte, revokedAt time.Time) error {
	for id, session := range s.sessions {
		if bytes.Equal(session.TokenHash, hash) && session.RevokedAt == nil {
			session.RevokedAt = &revokedAt
			s.sessions[id] = session
			return nil
		}
	}
	return domain.ErrSessionNotFound
}
