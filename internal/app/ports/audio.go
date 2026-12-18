package ports

import (
	"context"
	"errors"
	"io"
)

var (
	ErrFileTooLarge       = errors.New("file exceeds size limit")
	ErrUnexpectedFileSize = errors.New("file has unexpected size")
)

type AudioArtifact struct {
	Path   string
	Size   int64
	SHA256 []byte
}

type AudioStorage interface {
	WritePart(context.Context, int64, int, io.Reader, int64) (AudioArtifact, error)
	DeletePart(context.Context, string) error
	Assemble(context.Context, int64, int64, []string, int64, []byte) (AudioArtifact, error)
	DeleteParts(context.Context, int64) error
	DeleteUpload(context.Context, int64) error
	DeleteNormalized(context.Context, int64) error
}
