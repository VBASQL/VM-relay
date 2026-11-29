// Package web serves vm-relay's local troubleshooting UI: dashboard, messages,
// message details with audio playback, logs and settings.
//
// It is read-mostly: it reads the outbox and audio store for display, and invokes
// a small set of operator actions (pause, resume, resend, mark skipped, run a
// cycle, acknowledge a mailbox change) through the app.Control interface. It does
// not contain business rules.
//
// Security (README §Security): it listens on 127.0.0.1 by default, requires a
// password, masks secrets in the settings page, and compares the password in
// constant time.
package web
