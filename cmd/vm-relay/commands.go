package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/applock"
	"github.com/vbasql/vm-relay/internal/winsvc"
)

// signalContext cancels when the process is asked to stop.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// cmdRun runs the relay in the foreground, or one cycle with --once.
func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	once := fs.Bool("once", false, "run exactly one cycle, then exit")
	envPath := fs.String("env", "", "path to the .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*envPath)
	if err != nil {
		return err
	}
	if err := cfg.RequireRuntime(); err != nil {
		return err
	}

	// Fail safe against a second instance writing the same data dir.
	lock, err := applock.Acquire(cfg.DataDir)
	if err != nil {
		return instanceError(err)
	}
	defer func() { _ = lock.Release() }()

	a, err := buildApp(cfg, buildOptions{console: true})
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, cancel := signalContext()
	defer cancel()

	if *once {
		if err := a.runner.RunOnce(ctx); err != nil {
			return err
		}
		fmt.Println("one cycle complete")
		return nil
	}
	return a.run(ctx)
}

// cmdService is the entry point the Windows SCM invokes (run-service).
func cmdService(args []string) error {
	fs := flag.NewFlagSet("run-service", flag.ContinueOnError)
	envPath := fs.String("env", "", "path to the .env file")
	name := fs.String("name", serviceName, "service name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*envPath)
	if err != nil {
		return err
	}
	if err := cfg.RequireRuntime(); err != nil {
		return err
	}

	lock, err := applock.Acquire(cfg.DataDir)
	if err != nil {
		return instanceError(err)
	}
	defer func() { _ = lock.Release() }()

	a, err := buildApp(cfg, buildOptions{eventLog: true})
	if err != nil {
		return err
	}
	defer a.Close()

	return winsvc.Run(*name, a.run)
}

// maybeRunAsService handles the case where the SCM starts the exe with no args.
func maybeRunAsService() bool {
	if !winsvc.IsService() {
		return false
	}
	if err := cmdService(nil); err != nil {
		fmt.Fprintf(os.Stderr, "service error: %v\n", err)
		os.Exit(1)
	}
	return true
}

// cmdStatus prints counts, last success and pause state from the outbox.
func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	envPath := fs.String("env", "", "path to the .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*envPath)
	if err != nil {
		return err
	}
	a, err := buildApp(cfg, buildOptions{console: false})
	if err != nil {
		return err
	}
	defer a.Close()

	ctx := context.Background()
	fmt.Printf("vm-relay %s  mailbox=%s  send_enabled=%v\n", version, cfg.MailboxLabel, cfg.SendEnabled)
	for _, st := range []app.State{app.StateNew, app.StateDelivered, app.StateRetrying, app.StateFailed, app.StateSkipped} {
		n, err := a.box.CountState(ctx, st)
		if err != nil {
			return err
		}
		fmt.Printf("  %-10s %d\n", st, n)
	}
	if last, ok, _ := a.box.LastSuccess(ctx); ok {
		fmt.Printf("  last delivery: %s\n", last.Local().Format(time.RFC3339))
	} else {
		fmt.Println("  last delivery: never")
	}
	if paused, reason := a.relay.Paused(ctx); paused {
		fmt.Printf("  SENDING PAUSED (%s)\n", reason)
	}
	return nil
}

// cmdInstall registers the Windows service.
func cmdInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	name := fs.String("name", serviceName, "service name")
	envPath := fs.String("env", `C:\ProgramData\vm-relay\.env`, "path to the .env file for this instance")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find own path: %w", err)
	}
	if err := winsvc.Install(winsvc.InstallConfig{
		Name:         *name,
		DisplayName:  "vm-relay (" + *name + ")",
		Description:  "Relays Avaya Voicemail Pro messages to Lustigman's voicemail API.",
		BinPath:      exe,
		EnvPath:      *envPath,
		RestartDelay: time.Minute,
	}); err != nil {
		return err
	}
	fmt.Printf("installed service %q (auto-start, restart on failure)\n", *name)
	return nil
}

// cmdUninstall removes the Windows service, and data with --purge.
func cmdUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	name := fs.String("name", serviceName, "service name")
	purge := fs.Bool("purge", false, "also delete data and audio copies")
	envPath := fs.String("env", "", "path to the .env file (used to find DATA_DIR for --purge)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := winsvc.Uninstall(*name, *purge); err != nil {
		return err
	}
	fmt.Printf("removed service %q\n", *name)
	if *purge {
		cfg, err := loadConfig(*envPath)
		if err != nil {
			fmt.Printf("warning: could not load config to purge data: %v\n", err)
			return nil
		}
		if err := os.RemoveAll(cfg.DataDir); err != nil {
			fmt.Printf("warning: could not remove %s: %v\n", cfg.DataDir, err)
			return nil
		}
		fmt.Printf("purged data directory %s\n", cfg.DataDir)
	}
	return nil
}

// instanceError turns the lock error into a clear, non-panicking message.
func instanceError(err error) error {
	if errors.Is(err, applock.ErrAlreadyRunning) {
		return fmt.Errorf("another vm-relay instance is already running for this data directory; " +
			"stop it first (this guard prevents duplicate sends)")
	}
	return err
}
