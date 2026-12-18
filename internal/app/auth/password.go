package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"golang.org/x/crypto/argon2"
)

type Argon2Params struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
	SaltLength  int
	KeyLength   int
}

type Argon2id struct {
	params Argon2Params
}

func NewArgon2id(params Argon2Params) (*Argon2id, error) {
	if params.MemoryKiB < 8 || params.Iterations == 0 || params.Parallelism == 0 {
		return nil, fmt.Errorf("invalid Argon2id work parameters")
	}
	if params.SaltLength < 16 || params.KeyLength < 16 {
		return nil, fmt.Errorf("Argon2id salt and key must contain at least 16 bytes")
	}
	return &Argon2id{params: params}, nil
}

func (a *Argon2id) Hash(password string) (domain.Credentials, error) {
	salt := make([]byte, a.params.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return domain.Credentials{}, fmt.Errorf("generate password salt: %w", err)
	}
	return domain.Credentials{
		PasswordHash:      argon2.IDKey([]byte(password), salt, a.params.Iterations, a.params.MemoryKiB, a.params.Parallelism, uint32(a.params.KeyLength)),
		Salt:              salt,
		Argon2MemoryKiB:   a.params.MemoryKiB,
		Argon2Iterations:  a.params.Iterations,
		Argon2Parallelism: a.params.Parallelism,
	}, nil
}

func (a *Argon2id) Verify(password string, credentials domain.Credentials) bool {
	hash := argon2.IDKey(
		[]byte(password),
		credentials.Salt,
		credentials.Argon2Iterations,
		credentials.Argon2MemoryKiB,
		credentials.Argon2Parallelism,
		uint32(len(credentials.PasswordHash)),
	)
	return subtle.ConstantTimeCompare(hash, credentials.PasswordHash) == 1
}
