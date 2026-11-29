//go:build !windows

package applock

import (
	"errors"
	"os"
	"syscall"
)

// errWouldBlock signals that the lock is already held by another process.
var errWouldBlock = errors.New("lock held")

// lockFile takes a non-blocking exclusive flock. EWOULDBLOCK means another
// instance holds it.
func lockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errWouldBlock
	}
	return err
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
