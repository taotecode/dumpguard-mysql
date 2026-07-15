//go:build linux || darwin

package lock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func validateLockDirectoryOwner(info os.FileInfo) error {
	return validateLockDirectoryUID(info, os.Geteuid())
}

func validateLockDirectoryUID(info os.FileInfo, effectiveUID int) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("lock directory owner information is unavailable")
	}
	if uint64(stat.Uid) != uint64(effectiveUID) {
		return fmt.Errorf("lock directory owner UID is %d, want effective UID %d", stat.Uid, effectiveUID)
	}
	return nil
}
