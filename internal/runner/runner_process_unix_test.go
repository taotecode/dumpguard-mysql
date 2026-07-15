//go:build darwin || linux

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunCancellationTerminatesProcessGroupAndInheritedPipes(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type outcome struct {
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		_, err := New().Run(ctx, helperCommand("spawn-descendant-with-pipe", pidFile))
		done <- outcome{err: err}
	}()

	descendantPID := waitForDescendantPID(t, pidFile, 3*time.Second)
	t.Cleanup(func() {
		_ = syscall.Kill(descendantPID, syscall.SIGKILL)
	})

	canceledAt := time.Now()
	cancel()
	select {
	case got := <-done:
		elapsed := time.Since(canceledAt)
		t.Logf("process-tree cancellation returned in %v", elapsed)
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("Run() error = %v, want context.Canceled", got.err)
		}
	case <-time.After(1500 * time.Millisecond):
		_ = syscall.Kill(descendantPID, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Run() remained blocked after descendant cleanup")
		}
		t.Fatal("Run() did not return within 1.5s after cancellation")
	}

	deadline := time.Now().Add(time.Second)
	for processExists(descendantPID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if processExists(descendantPID) {
		t.Fatalf("descendant process %d is still alive after cancellation", descendantPID)
	}
}

func waitForDescendantPID(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatalf("parse descendant pid %q: %v", data, err)
			}
			return pid
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read descendant pid: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("descendant pid file was not created within %v", timeout)
	return 0
}

func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
