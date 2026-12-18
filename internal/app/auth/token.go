package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

const tokenBytes = 32

type GeneratedToken struct {
	Value string
	Hash  []byte
}

type TokenGenerator interface {
	Generate() (GeneratedToken, error)
}

type RandomTokenGenerator struct{}

func (RandomTokenGenerator) Generate() (GeneratedToken, error) {
	value := make([]byte, tokenBytes)
	if _, err := rand.Read(value); err != nil {
		return GeneratedToken{}, fmt.Errorf("generate session token: %w", err)
	}
	hash := sha256.Sum256(value)
	return GeneratedToken{
		Value: base64.RawURLEncoding.EncodeToString(value),
		Hash:  hash[:],
	}, nil
}

func HashToken(token string) ([]byte, error) {
	value, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(value) != tokenBytes {
		return nil, fmt.Errorf("invalid session token")
	}
	hash := sha256.Sum256(value)
	return hash[:], nil
}
