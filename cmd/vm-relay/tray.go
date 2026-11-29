package main

import (
	"context"
	"flag"
	"fmt"
	"os/exec"
	"runtime"
	"time"

	"fyne.io/systray"
)

// cmdTray runs the system-tray companion. A Windows service runs in session 0 and
// cannot draw a tray icon, so this is a separate per-user process that talks to
// the service's local UI over HTTP (answering the user's "add tray" request).
func cmdTray(args []string) error {
	fs := flag.NewFlagSet("tray", flag.ContinueOnError)
	envPath := fs.String("env", "", "path to the .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*envPath)
	if err != nil {
		return err
	}
	if cfg.UI.Password == "" {
		return fmt.Errorf("UI_PASSWORD is empty; set it in .env so the tray can sign in")
	}

	t := &tray{
		client:  newUIClient(cfg.UI.Listen, cfg.UI.Password),
		uiURL:   uiURL(cfg.UI.Listen),
		pollInt: 15 * time.Second,
	}
	// Config errors above still reach the console; from here on the tray needs
	// none, and keeping it would let a closed console window kill the tray.
	detachConsole()

	// systray.Run blocks until Quit; onReady wires the menu.
	systray.Run(t.onReady, func() {})
	return nil
}

type tray struct {
	client  *uiClient
	uiURL   string
	pollInt time.Duration

	mStatus *systray.MenuItem
	mOpen   *systray.MenuItem
	mPause  *systray.MenuItem
	mResume *systray.MenuItem
	mRun    *systray.MenuItem
	mQuit   *systray.MenuItem
}

func (t *tray) onReady() {
	systray.SetIcon(trayIcon(iconPaused))
	systray.SetTitle("vm-relay")
	systray.SetTooltip("vm-relay: connecting…")

	t.mStatus = systray.AddMenuItem("Connecting…", "Current status")
	t.mStatus.Disable()
	systray.AddSeparator()
	t.mOpen = systray.AddMenuItem("Open console", "Open the web UI in a browser")
	t.mRun = systray.AddMenuItem("Run a cycle now", "Trigger one poll cycle")
	t.mPause = systray.AddMenuItem("Pause sending", "Stop sending until resumed")
	t.mResume = systray.AddMenuItem("Resume sending", "Resume sending")
	systray.AddSeparator()
	t.mQuit = systray.AddMenuItem("Quit tray", "Close this tray (the service keeps running)")

	go t.loop()
}

func (t *tray) loop() {
	ctx := context.Background()
	t.refresh(ctx)
	ticker := time.NewTicker(t.pollInt)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			t.refresh(ctx)
		case <-t.mOpen.ClickedCh:
			openBrowser(t.uiURL)
		case <-t.mRun.ClickedCh:
			t.do(ctx, "/control/run-now")
		case <-t.mPause.ClickedCh:
			t.do(ctx, "/control/pause")
		case <-t.mResume.ClickedCh:
			t.do(ctx, "/control/resume")
		case <-t.mQuit.ClickedCh:
			systray.Quit()
			return
		}
	}
}

func (t *tray) do(ctx context.Context, path string) {
	if err := t.client.action(ctx, path); err != nil {
		t.mStatus.SetTitle("Action failed: " + err.Error())
		return
	}
	t.refresh(ctx)
}

func (t *tray) refresh(ctx context.Context) {
	st, err := t.client.status(ctx)
	if err != nil {
		systray.SetTooltip("vm-relay: not reachable")
		t.mStatus.SetTitle("Service not reachable")
		systray.SetIcon(trayIcon(iconAlert))
		return
	}
	line := fmt.Sprintf("Mailbox %s · delivered %d · failed %d", st.Mailbox,
		st.Counts["delivered"], st.Counts["failed"])
	t.mStatus.SetTitle(line)

	icon := iconOK
	tip := "vm-relay: running"
	switch {
	case st.AlertCount > 0:
		icon, tip = iconAlert, "vm-relay: "+st.TopAlert
	case st.Paused || !st.SendEnabled:
		icon = iconPaused
		if st.Paused {
			tip = "vm-relay: sending paused"
		} else {
			tip = "vm-relay: dry run (sending disabled)"
		}
	}
	systray.SetIcon(trayIcon(icon))
	systray.SetTooltip(tip)
	t.mPause.Show()
	t.mResume.Show()
	if st.Paused {
		t.mPause.Hide()
	} else {
		t.mResume.Hide()
	}
}

func uiURL(listen string) string {
	host := listen
	if len(host) > 8 && host[:8] == "0.0.0.0:" {
		host = "127.0.0.1:" + host[8:]
	}
	return "http://" + host + "/"
}

// openBrowser opens url in the default browser, per OS.
func openBrowser(url string) {
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	case "darwin":
		cmd, args = "open", []string{url}
	default:
		cmd, args = "xdg-open", []string{url}
	}
	_ = exec.Command(cmd, args...).Start()
}
