//go:build windows

package winsvc

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

// IsService reports whether the process was launched by the Windows SCM.
func IsService() bool {
	is, err := svc.IsWindowsService()
	return err == nil && is
}

// Run hands control to the SCM, driving run until the service is told to stop.
func Run(name string, run func(ctx context.Context) error) error {
	if err := svc.Run(name, &handler{run: run}); err != nil {
		return fmt.Errorf("winsvc.Run %s: %w", name, err)
	}
	return nil
}

// handler bridges the SCM control loop to the context-cancellation the rest of
// the program uses for shutdown.
type handler struct {
	run func(ctx context.Context) error
}

func (h *handler) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx) }()

	changes <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				<-errc // let the loop drain and release resources
				return false, 0
			default:
				// Ignore commands we did not advertise accepting.
			}
		case err := <-errc:
			// The service loop exited on its own (e.g. a fatal config error). A
			// non-nil error becomes a non-zero exit so the SCM recovery kicks in.
			if err != nil {
				return false, 1
			}
			return false, 0
		}
	}
}

// Install registers the service to start automatically and restart after a crash,
// and installs its event-log source.
func Install(c InstallConfig) error {
	const op = "winsvc.Install"
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("%s: connect SCM: %w", op, err)
	}
	defer func() { _ = m.Disconnect() }()

	if s, err := m.OpenService(c.Name); err == nil {
		_ = s.Close()
		return fmt.Errorf("%s: service %q already exists", op, c.Name)
	}

	args := append([]string{"run-service", "--env", c.EnvPath, "--name", c.Name}, c.Args...)
	s, err := m.CreateService(c.Name, c.BinPath, mgr.Config{
		DisplayName:  c.DisplayName,
		Description:  c.Description,
		StartType:    mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal,
	}, args...)
	if err != nil {
		return fmt.Errorf("%s: create service: %w", op, err)
	}
	defer func() { _ = s.Close() }()

	delay := c.RestartDelay
	if delay <= 0 {
		delay = time.Minute
	}
	// Restart on every failure; reset the failure counter after a day of health.
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: delay},
		{Type: mgr.ServiceRestart, Delay: delay},
		{Type: mgr.ServiceRestart, Delay: delay},
	}, uint32((24 * time.Hour).Seconds())); err != nil {
		return fmt.Errorf("%s: set recovery actions: %w", op, err)
	}

	// Event-log source so warnings/errors are categorised correctly.
	if err := eventlog.InstallAsEventCreate(c.Name,
		eventlog.Error|eventlog.Warning|eventlog.Info); err != nil {
		// Non-fatal: the service still runs; log messages just lack a registered
		// source. Report it so the installer can mention it.
		return fmt.Errorf("%s: install event source (service was created): %w", op, err)
	}
	return nil
}

// Uninstall stops and removes the service and its event-log source.
func Uninstall(name string, _ bool) error {
	const op = "winsvc.Uninstall"
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("%s: connect SCM: %w", op, err)
	}
	defer func() { _ = m.Disconnect() }()

	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("%s: service %q not found: %w", op, name, err)
	}
	defer func() { _ = s.Close() }()

	// Best effort stop before delete; ignore "not running".
	_, _ = s.Control(svc.Stop)
	if err := s.Delete(); err != nil {
		return fmt.Errorf("%s: delete: %w", op, err)
	}
	_ = eventlog.Remove(name)
	return nil
}

// EventLogHandler forwards warnings and errors to the Application event log.
func EventLogHandler(name string, level slog.Leveler) (slog.Handler, io.Closer, error) {
	elog, err := eventlog.Open(name)
	if err != nil {
		return nil, io.NopCloser(nil), fmt.Errorf("winsvc.EventLogHandler: open %q: %w", name, err)
	}
	return &eventHandler{elog: elog, level: level}, elog, nil
}
