// Package logx builds vm-relay's logger: structured JSON to a rotating file,
// readable text to the console when running in the foreground, an in-memory ring
// of recent lines for the UI, and an optional sink for the Windows event log.
//
// Redaction happens in exactly one place here, as a slog attribute replacer that
// runs on every line, so no caller can forget it (02-Build-Guide.md §Logging):
//   - attributes named password, token, code or authorization become [redacted]
//   - caller_number is masked to its last 4 digits
//   - audio bytes and request bodies are never passed in; only their sizes are
//
// Ref: log/slog https://pkg.go.dev/log/slog ; lumberjack for rotation.
package logx
