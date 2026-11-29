package applock

import (
	"errors"
	"testing"
)

func TestSecondInstanceIsRefused(t *testing.T) {
	dir := t.TempDir()

	first, err := Acquire(dir)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}

	_, err = Acquire(dir)
	if err == nil {
		t.Fatal("second Acquire should fail while the first holds the lock")
	}
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("error = %v, want ErrAlreadyRunning", err)
	}

	// After release, a new instance may take the lock.
	if err := first.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	second, err := Acquire(dir)
	if err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	_ = second.Release()
}
