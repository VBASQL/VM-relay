//go:build !windows

package winsvc

import (
	"context"
	"fmt"
	"io"
	"log/slog"
)

// errNotWindows is returned by the service-management operations off Windows.
var errNotWindows = fmt.Errorf("winsvc: Windows service operations are only available on Windows")

// IsService reports whether the process was started by the Windows SCM. Always
// false off Windows.
func IsService() bool { return false }

// Run is never used off Windows; the CLI runs the service loop directly instead.
func Run(string, func(ctx context.Context) error) error { return errNotWindows }

// Install is unavailable off Windows.
func Install(InstallConfig) error { return errNotWindows }

// Uninstall is unavailable off Windows.
func Uninstall(string, bool) error { return errNotWindows }

// EventLogHandler returns no handler off Windows; logging still goes to the file
// and console. The returned closer is a no-op.
func EventLogHandler(string, slog.Leveler) (slog.Handler, io.Closer, error) {
	return nil, io.NopCloser(nil), nil
}
