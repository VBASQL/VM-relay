//go:build windows

package applock

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// errWouldBlock signals that the lock is already held by another process.
var errWouldBlock = errors.New("lock held")

// lockFile takes an exclusive, fail-immediately byte-range lock via LockFileEx.
// ERROR_LOCK_VIOLATION means another instance holds it.
// Ref: https://learn.microsoft.com/windows/win32/api/fileapi/nf-fileapi-lockfileex
func lockFile(f *os.File) error {
	ol := new(windows.Overlapped)
	err := windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, ol,
	)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errWouldBlock
	}
	return err
}

func unlockFile(f *os.File) error {
	ol := new(windows.Overlapped)
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, ol)
}
