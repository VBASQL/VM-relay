// Package outbox is vm-relay's durable record: every voicemail seen, its state,
// its delivery attempts, and a small key/value meta table (the UIDVALIDITY
// baseline, the pause flag, heartbeats).
//
// It is the watermark that makes the cycle crash-safe: a UID is "new" only if it
// is not already a row here, and Add is idempotent, so a crash between saving the
// audio and inserting the row never creates a duplicate on restart
// (01-Plan.md test "killed mid-cycle ... no loss, no duplicate").
//
// Storage is a single SQLite file via the pure-Go modernc.org/sqlite driver, so
// the build needs no C compiler. Times are stored as RFC3339 UTC strings.
//
// It implements app.Outbox and adds read methods the UI needs (counts, filtered
// lists, attempt history).
package outbox
