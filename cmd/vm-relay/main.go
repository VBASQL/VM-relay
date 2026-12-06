// Command vm-relay relays Avaya Voicemail Pro messages to Lustigman's API.
//
// This file is the composition root: it parses the command line, loads config,
// builds the real components, and wires them together. It is the only place that
// constructs concrete types; every other package depends on interfaces, so the
// whole cycle can be tested against fakes (02-Build-Guide.md §Architecture).
package main

import (
	"fmt"
	"os"
)

// Build info, injected by the linker (-X main.version=...). Defaults mark a local
// build so the UI, logs and `version` always show what is running.
var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

const usage = `vm-relay ` + `relays Avaya Voicemail Pro messages to Lustigman's API.

Usage:
  vm-relay <command> [flags]

Commands:
  run            Run the relay in the foreground (Ctrl+C to stop)
  run --once     Run exactly one cycle, then exit
  check          Test the certificate, Avaya login, mailbox and API; send nothing
  status         Show counts by state, last success and pause state
  test-email     Send a test alert e-mail through ALERT_SMTP_HOST
  tray           Run the system-tray companion (Windows)
  install        Register the Windows service (--name, --env)
  uninstall      Remove the Windows service (--purge also deletes data)
  version        Show version, commit and build date

Global flag:
  --env <path>   Path to the .env file (default: C:\ProgramData\vm-relay\.env,
                 or ./dev.env when it exists)

The service entry point used by the Windows SCM is "run-service"; you do not run
it by hand.`

func main() {
	if len(os.Args) < 2 {
		// No subcommand: on Windows the SCM may start us directly as a service.
		if maybeRunAsService() {
			return
		}
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "run":
		err = cmdRun(args)
	case "run-service":
		err = cmdService(args)
	case "check":
		err = cmdCheck(args)
	case "status":
		err = cmdStatus(args)
	case "test-email":
		err = cmdTestEmail(args)
	case "tray":
		err = cmdTray(args)
	case "install":
		err = cmdInstall(args)
	case "uninstall":
		err = cmdUninstall(args)
	case "version", "--version", "-v":
		fmt.Printf("vm-relay %s (commit %s, built %s)\n", version, commit, buildDate)
	case "help", "--help", "-h":
		fmt.Println(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s\n", cmd, usage)
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "vm-relay %s: %v\n", cmd, err)
		os.Exit(1)
	}
}
