package web

import (
	"errors"
	"io"
	"mime/multipart"
	"os"
)

const multipartCopyBuffer = 64 << 10

var errPartTooLarge = errors.New("multipart part too large")

func streamFilePart(part *multipart.Part, dir string, limit int64) (string, int64, error) {
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	buf := make([]byte, multipartCopyBuffer)
	size, err := io.CopyBuffer(tmp, io.LimitReader(part, limit+1), buf)
	if err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	if size > limit {
		_ = tmp.Close()
		return "", 0, errPartTooLarge
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return "", 0, err
	}
	cleanup = false
	return tmpName, size, nil
}

func nextFilePart(reader *multipart.Reader) (*multipart.Part, error) {
	for {
		part, err := reader.NextPart()
		if err != nil {
			return nil, err
		}
		if part.FileName() != "" {
			return part, nil
		}
		_, _ = io.Copy(io.Discard, part)
		_ = part.Close()
	}
}
