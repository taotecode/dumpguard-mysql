//go:build linux || darwin

package lock

import (
	"os"
	"testing"
)

func TestValidateLockDirectoryOwnerAcceptsEffectiveUID(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatalf("Stat(temp directory) error = %v", err)
	}
	if err := validateLockDirectoryOwner(info); err != nil {
		t.Fatalf("validateLockDirectoryOwner() error = %v, want current effective UID accepted", err)
	}
}

func TestValidateLockDirectoryOwnerRejectsDifferentUID(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatalf("Stat(temp directory) error = %v", err)
	}
	if err := validateLockDirectoryUID(info, os.Geteuid()+1); err == nil {
		t.Fatal("validateLockDirectoryUID() error = nil, want foreign-owner rejection")
	}
}
