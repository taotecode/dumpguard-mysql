//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package config

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestValidateProductionCredentialsRejectsFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mysql.cnf")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		if errors.Is(err, syscall.ENOSYS) {
			t.Skip("mkfifo is not supported on this platform")
		}
		t.Fatalf("syscall.Mkfifo() error = %v", err)
	}

	cfg := validConfig()
	cfg.Credentials.File = path
	result := make(chan error, 1)
	go func() {
		result <- Validate(cfg, nil)
	}()

	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Validate() error = nil for FIFO, want regular-file error")
		}
	case <-time.After(time.Second):
		t.Fatal("Validate() blocked on FIFO instead of rejecting it after stat")
	}
}
