// Package lock provides a non-blocking process lock for backup operations.
package lock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/gofrs/flock"
)

// ErrLocked reports that another holder already owns the lock.
var ErrLocked = errors.New("lock is already held")

// Handle releases an acquired lock.
type Handle interface {
	Release() error
}

// Locker acquires non-blocking file locks.
type Locker interface {
	Acquire(path string) (Handle, error)
}

type fileLocker struct{}

type fileHandle struct {
	mu       sync.Mutex
	lock     *flock.Flock
	released bool
}

type noopLocker struct{}

type noopHandle struct{}

// New returns a filesystem-backed Locker.
func New() Locker {
	return fileLocker{}
}

// Noop returns a Locker that always succeeds and whose handles do nothing.
func Noop() Locker {
	return noopLocker{}
}

// Acquire obtains path without blocking.
func Acquire(path string) (Handle, error) {
	return New().Acquire(path)
}

func (fileLocker) Acquire(path string) (Handle, error) {
	if path == "" {
		return nil, errors.New("lock path is empty")
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}

	fileLock := flock.New(path)
	locked, err := fileLock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("acquire lock: %w", err)
	}
	if !locked {
		return nil, ErrLocked
	}
	return &fileHandle{lock: fileLock}, nil
}

func (handle *fileHandle) Release() error {
	handle.mu.Lock()
	defer handle.mu.Unlock()
	if handle.released {
		return nil
	}
	if err := handle.lock.Unlock(); err != nil {
		return fmt.Errorf("release lock: %w", err)
	}
	handle.released = true
	return nil
}

func (noopLocker) Acquire(string) (Handle, error) {
	return noopHandle{}, nil
}

func (noopHandle) Release() error {
	return nil
}
