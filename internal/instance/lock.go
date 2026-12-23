package instance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

const lockFileName = "tinymr.lock"

type Lock struct {
	file *os.File
	path string
}

func Acquire(dataDir string) (*Lock, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	path := filepath.Join(dataDir, lockFileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock: %w", err)
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("data directory %s is already in use by another TinyMR process", dataDir)
	}
	_ = file.Truncate(0)
	if _, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err == nil {
		_ = file.Sync()
	}
	return &Lock{file: file, path: path}, nil
}

func (l *Lock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *Lock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	errUnlock := unlockFile(l.file)
	errClose := l.file.Close()
	l.file = nil
	return errors.Join(errUnlock, errClose)
}
