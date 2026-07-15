package lock_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/lock"
)

func TestAcquireReturnsErrLockedForSecondHolderImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locks", "dumpguard.lock")
	first, err := lock.Acquire(path)
	if err != nil {
		t.Fatalf("first Acquire() error = %v", err)
	}
	t.Cleanup(func() {
		if err := first.Release(); err != nil {
			t.Errorf("first Release() error = %v", err)
		}
	})

	result := make(chan error, 1)
	go func() {
		second, err := lock.Acquire(path)
		if err == nil {
			_ = second.Release()
		}
		result <- err
	}()

	select {
	case err := <-result:
		if !errors.Is(err, lock.ErrLocked) {
			t.Fatalf("second Acquire() error = %v, want ErrLocked", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("second Acquire() blocked; want immediate ErrLocked")
	}
}

func TestReleaseIsIdempotent(t *testing.T) {
	handle, err := lock.Acquire(filepath.Join(t.TempDir(), "dumpguard.lock"))
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}

	if err := handle.Release(); err != nil {
		t.Fatalf("first Release() error = %v", err)
	}
	if err := handle.Release(); err != nil {
		t.Fatalf("second Release() error = %v, want nil", err)
	}
}

func TestReleaseAllowsReacquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dumpguard.lock")
	first, err := lock.Acquire(path)
	if err != nil {
		t.Fatalf("first Acquire() error = %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("first Release() error = %v", err)
	}

	second, err := lock.Acquire(path)
	if err != nil {
		t.Fatalf("second Acquire() error = %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("second Release() error = %v", err)
	}
}

func TestAcquireCreatesLockParentWithPrivatePermissions(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "private", "locks")
	handle, err := lock.Acquire(filepath.Join(parent, "dumpguard.lock"))
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
	})

	info, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("Stat(%q) error = %v", parent, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("lock parent permissions = %04o, want 0700", got)
	}
}

func TestNewLockersContendOnSamePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dumpguard.lock")
	firstLocker := lock.New()
	secondLocker := lock.New()

	first, err := firstLocker.Acquire(path)
	if err != nil {
		t.Fatalf("first Locker.Acquire() error = %v", err)
	}
	t.Cleanup(func() {
		if err := first.Release(); err != nil {
			t.Errorf("first Release() error = %v", err)
		}
	})

	second, err := secondLocker.Acquire(path)
	if err == nil {
		_ = second.Release()
		t.Fatal("second Locker.Acquire() error = nil, want ErrLocked")
	}
	if !errors.Is(err, lock.ErrLocked) {
		t.Fatalf("second Locker.Acquire() error = %v, want ErrLocked", err)
	}
}

func TestNewReturnsLocker(t *testing.T) {
	var locker lock.Locker = lock.New()

	handle, err := locker.Acquire(filepath.Join(t.TempDir(), "dumpguard.lock"))
	if err != nil {
		t.Fatalf("Locker.Acquire() error = %v", err)
	}
	if err := handle.Release(); err != nil {
		t.Fatalf("Handle.Release() error = %v", err)
	}
}

func TestNoopReturnsIdempotentLocker(t *testing.T) {
	var locker lock.Locker = lock.Noop()

	handle, err := locker.Acquire("ignored")
	if err != nil {
		t.Fatalf("Noop().Acquire() error = %v", err)
	}
	if handle == nil {
		t.Fatal("Noop().Acquire() handle = nil, want non-nil Handle")
	}
	if err := handle.Release(); err != nil {
		t.Fatalf("first no-op Release() error = %v", err)
	}
	if err := handle.Release(); err != nil {
		t.Fatalf("second no-op Release() error = %v, want nil", err)
	}
}
