// Package applock provides a single-instance guard so two vm-relay processes can
// never run against the same data directory at once.
//
// Why this matters: the outbox dedupes rows by external_id, but two running
// senders could still each pick the same "due" row in the same moment and upload
// it twice, and two writers on one SQLite file risk contention. An exclusive OS
// lock on a file in DATA_DIR makes the second instance fail fast with a clear
// message instead of running redundantly.
//
// The lock is advisory at the OS level (flock on Unix, LockFileEx on Windows) and
// is released when the process exits, even on a crash, so a killed instance does
// not leave the lock stuck.
package applock
