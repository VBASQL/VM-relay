// Package apperr defines vm-relay's error kinds and the single error type used
// across the program.
//
// Why: a failure must produce exactly one log line that reads from the outermost
// step down to the root cause, and it must carry a machine-readable kind that
// decides what happens next (retry, give up, pause, refuse to start). Matching on
// error strings is fragile, so every decision is made on a Kind that survives any
// amount of wrapping (errors.As).
//
// Rules this package serves (02-Build-Guide.md §Errors):
//   - Lower layers wrap with %w and never log; the boundary logs once.
//   - The kind, not the message text, drives behaviour.
//   - errors.Is / errors.As keep working because E unwraps its cause.
//
// Ref: Go blog, "Working with Errors in Go 1.13" https://go.dev/blog/go1.13-errors
package apperr
