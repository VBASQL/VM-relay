// Package app holds vm-relay's business rules: find new voicemails, record them,
// deliver them, clean up. It knows nothing about IMAP, HTTP, SQLite or Windows;
// those live behind the interfaces in ports.go so each can be faked in tests and
// replaced without touching this package.
//
// The cycle (01-Plan.md §Behavior), run every POLL_SECONDS:
//  1. Snapshot the mailbox (UIDVALIDITY + all UIDs), read-only.
//  2. If UIDVALIDITY changed, pause sending and raise an Integrity alert instead
//     of re-sending the whole mailbox.
//  3. For each UID not in the outbox, fetch with BODY.PEEK, parse, save the WAV,
//     and add an outbox row (new, or skipped at cutover).
//  4. Send due rows one at a time, at most MaxSendsPerMinute, reusing external_id.
//  5. Clean up local audio and update alerts.
//
// Must never: mark, move, delete or flag anything on Avaya; follow HTTP
// redirects; or write secrets to logs.
package app
