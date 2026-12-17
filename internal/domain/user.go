package domain

import (
	"errors"
	"time"
)

var (
	ErrLoginTaken         = errors.New("login is already taken")
	ErrInvalidCredentials = errors.New("invalid login or password")
	ErrSessionNotFound    = errors.New("session not found")
)

type User struct {
	ID        int64
	Login     string
	CreatedAt time.Time
}

type Credentials struct {
	UserID            int64
	PasswordHash      []byte
	Salt              []byte
	Argon2MemoryKiB   uint32
	Argon2Iterations  uint32
	Argon2Parallelism uint8
}

type Session struct {
	ID        int64
	UserID    int64
	TokenHash []byte
	ExpiresAt time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
}
