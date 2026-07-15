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
	if err := ensurePrivateLockDirectory(parent); err != nil {
		return nil, err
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

func ensurePrivateLockDirectory(path string) error {
	path = filepath.Clean(path)
	missing := make([]string, 0)
	current := path
	for {
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("lock directory path is a symlink: %q", current)
			}
			if !info.IsDir() {
				return fmt.Errorf("lock directory path is not a directory: %q", current)
			}
			if err := validateLockDirectoryOwner(info); err != nil {
				return fmt.Errorf("validate lock directory owner %q: %w", current, err)
			}
			if len(missing) == 0 {
				if info.Mode().Perm() != 0o700 {
					return fmt.Errorf("lock directory %q must have permissions 0700, got %04o", current, info.Mode().Perm())
				}
			} else if info.Mode().Perm()&0o022 != 0 {
				return fmt.Errorf("lock directory ancestor %q is group/world writable (%04o)", current, info.Mode().Perm())
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect lock directory path %q: %w", current, err)
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			return fmt.Errorf("find existing lock directory ancestor for %q", path)
		}
		current = parent
	}

	for index := len(missing) - 1; index >= 0; index-- {
		component := missing[index]
		if err := os.Mkdir(component, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create private lock directory %q: %w", component, err)
		}
		info, err := os.Lstat(component)
		if err != nil {
			return fmt.Errorf("inspect created lock directory %q: %w", component, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("created lock directory path is a symlink: %q", component)
		}
		if !info.IsDir() {
			return fmt.Errorf("created lock directory path is not a directory: %q", component)
		}
		if info.Mode().Perm() != 0o700 {
			return fmt.Errorf("created lock directory %q must have permissions 0700, got %04o", component, info.Mode().Perm())
		}
		if err := validateLockDirectoryOwner(info); err != nil {
			return fmt.Errorf("validate created lock directory owner %q: %w", component, err)
		}
	}
	return nil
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
