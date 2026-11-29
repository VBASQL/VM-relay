package applock

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// Lock is a held single-instance lock.
type Lock struct {
	f    *os.File
	path string
}

// ErrAlreadyRunning is the sentinel wrapped when another instance holds the lock.
// Callers compare with errors.Is; the kind is Integrity.
var ErrAlreadyRunning = fmt.Errorf("another vm-relay instance is already running for this data directory")

// Acquire takes an exclusive lock on <dir>/vm-relay.lock without blocking. If the
// lock is already held it returns an Integrity-kind error wrapping
// ErrAlreadyRunning, so the caller can exit cleanly rather than run redundantly.
func Acquire(dir string) (*Lock, error) {
	const op = "applock.Acquire"
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, apperr.New(apperr.Config, op, fmt.Errorf("create %s: %w", dir, err))
	}
	path := filepath.Join(dir, "vm-relay.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, apperr.New(apperr.Config, op, fmt.Errorf("open lock %s: %w", path, err))
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if err == errWouldBlock {
			return nil, apperr.New(apperr.Integrity, op, ErrAlreadyRunning)
		}
		return nil, apperr.New(apperr.Config, op, fmt.Errorf("lock %s: %w", path, err))
	}
	// Record our PID for humans inspecting the file; not used for the lock itself.
	_ = f.Truncate(0)
	if _, err := f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0); err != nil {
		// Non-fatal: the lock is held regardless of whether we annotated it.
		_ = err
	}
	return &Lock{f: f, path: path}, nil
}

// Release unlocks and closes the lock file.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := unlockFile(l.f)
	closeErr := l.f.Close()
	l.f = nil
	if err != nil {
		return fmt.Errorf("applock.Release: unlock: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("applock.Release: close: %w", closeErr)
	}
	return nil
}
