// Package winsvc wraps the Windows service lifecycle and the Windows event log.
//
// It lets vm-relay run as an auto-starting service that the SCM restarts on
// failure, install/remove that service (including its crash-recovery actions and
// event-log source), and forward warnings and errors to the Application event log
// as a slog.Handler.
//
// The real implementation is Windows-only (winsvc_windows.go). On other platforms
// a stub (winsvc_other.go) reports "not a service" and makes install/uninstall a
// clear error, so the rest of the program compiles and the logic is testable on
// Linux.
//
// Ref: golang.org/x/sys/windows/svc, .../svc/mgr, .../svc/eventlog.
package winsvc

import "time"

// InstallConfig describes a service to register.
type InstallConfig struct {
	Name        string   // service name, e.g. "vm-relay"
	DisplayName string   // shown in services.msc
	Description string   //
	BinPath     string   // absolute path to vm-relay.exe
	EnvPath     string   // the .env this instance uses
	Args        []string // extra args appended after the service mode
	// RestartDelay is how long the SCM waits before restarting after a crash.
	RestartDelay time.Duration
}
