package uploadstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type State struct {
	UploadID       int64  `json:"upload_id"`
	FilePath       string `json:"file_path"`
	FileSize       int64  `json:"file_size"`
	ChecksumSHA256 string `json:"checksum_sha256"`
	IdempotencyKey string `json:"idempotency_key"`
}

type Store struct {
	path string
}

func NewStore(path string) *Store {
	return &Store{path: path}
}

func (s *Store) Load() (State, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return State{}, fmt.Errorf("read upload state: %w", err)
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, fmt.Errorf("decode upload state: %w", err)
	}
	if state.UploadID <= 0 || state.FilePath == "" || state.FileSize <= 0 || state.IdempotencyKey == "" {
		return State{}, fmt.Errorf("invalid upload state")
	}
	return state, nil
}

func (s *Store) Save(state State) error {
	directory := filepath.Dir(s.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create upload state directory: %w", err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode upload state: %w", err)
	}
	file, err := os.CreateTemp(directory, ".upload-state-*")
	if err != nil {
		return fmt.Errorf("create temporary upload state: %w", err)
	}
	temporaryPath := file.Name()
	defer os.Remove(temporaryPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("write upload state: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("sync upload state: %w", err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, s.path); err != nil {
		return fmt.Errorf("replace upload state: %w", err)
	}
	return os.Chmod(s.path, 0o600)
}

func (s *Store) Delete() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete upload state: %w", err)
	}
	return nil
}
