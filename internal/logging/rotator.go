package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	defaultMaxBytes   int64 = 10 << 20 // 10 MiB
	defaultMaxBackups int   = 5
)

// RotatingFileWriter writes log output to a file with 0600 permissions and size-based rotation.
type RotatingFileWriter struct {
	path       string
	maxBytes   int64
	maxBackups int

	mu      sync.Mutex
	file    *os.File
	curSize int64
	closed  bool
}

// NewRotatingFileWriter opens or creates the log file at path with mode 0600.
func NewRotatingFileWriter(path string, maxBytes int64, maxBackups int) (*RotatingFileWriter, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("log file path is empty")
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	if maxBackups < 1 {
		maxBackups = defaultMaxBackups
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	f, size, err := openLogFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return nil, err
	}
	return &RotatingFileWriter{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		file:       f,
		curSize:    size,
	}, nil
}

func openLogFile(path string, flags int) (*os.File, int64, error) {
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("open log file: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("stat log file: %w", err)
	}
	return f, info.Size(), nil
}

// Write implements io.Writer safely across concurrent goroutines and rotates when maxBytes is exceeded.
func (w *RotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed || w.file == nil {
		return 0, errors.New("log writer closed")
	}
	if w.curSize > 0 && w.curSize+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.curSize += int64(n)
	return n, err
}

func (w *RotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}

	oldest := w.path + "." + strconv.Itoa(w.maxBackups)
	_ = os.Remove(oldest)

	for i := w.maxBackups - 1; i >= 1; i-- {
		src := w.path + "." + strconv.Itoa(i)
		dst := w.path + "." + strconv.Itoa(i+1)
		if _, err := os.Stat(src); err == nil {
			if rErr := os.Rename(src, dst); rErr != nil {
				return fmt.Errorf("rotate log %s -> %s: %w", src, dst, rErr)
			}
		}
	}

	if _, err := os.Stat(w.path); err == nil {
		if rErr := os.Rename(w.path, w.path+".1"); rErr != nil {
			return fmt.Errorf("rotate current log: %w", rErr)
		}
	}

	f, size, err := openLogFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	w.file = f
	w.curSize = size
	return nil
}

// Close closes the underlying log file. Subsequent calls are no-ops.
func (w *RotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
