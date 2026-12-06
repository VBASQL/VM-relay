package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/avaya"
	"github.com/vbasql/vm-relay/internal/config"
	"github.com/vbasql/vm-relay/internal/logx"
	"github.com/vbasql/vm-relay/internal/notify"
	"github.com/vbasql/vm-relay/internal/outbox"
	"github.com/vbasql/vm-relay/internal/porta"
	"github.com/vbasql/vm-relay/internal/selfstat"
	"github.com/vbasql/vm-relay/internal/sender"
	"github.com/vbasql/vm-relay/internal/storage"
	"github.com/vbasql/vm-relay/internal/web"
	"github.com/vbasql/vm-relay/internal/winsvc"
)

const serviceName = "vm-relay"

const (
	// stallLimit is how long a cycle may make no progress before the service
	// restarts itself. Every step of a healthy cycle finishes well within a
	// minute (network timeouts are 30 s, the send throttle waits at most 60 s).
	stallLimit = 10 * time.Minute
	// exitStalled is the exit code after a stall, so the cause shows in the
	// Windows event log entry for the service failure.
	exitStalled = 3
	// goroutineLimit is far above the dozen or so a healthy service runs.
	goroutineLimit = 500
)

// application holds the wired components and knows how to close them.
type application struct {
	cfg    *config.Config
	logger *logx.Logger
	box    *outbox.Store
	src    *avaya.IMAPSource
	porta  *porta.Source // nil when PORTA_URL is empty
	snd    *sender.Sender
	audio  *storage.DiskStore
	alerts *app.AlertSet
	mailer *notify.Alerter // nil when e-mail alerts are off
	relay  *app.Relay
	runner *app.Runner
	web    *web.Server
	closed []func() error
}

// buildOptions tune how the app is wired for a given command.
type buildOptions struct {
	console  bool // also log readable text to stderr (run --once, check, status)
	eventLog bool // add the Windows event-log sink (service mode)
}

// buildApp constructs every component from cfg. The caller closes it with Close.
func buildApp(cfg *config.Config, opts buildOptions) (*application, error) {
	logCfg := cfg.Log
	logCfg.Console = opts.console

	var extra []slog.Handler
	var closers []func() error
	if opts.eventLog {
		if h, closer, err := winsvc.EventLogHandler(serviceName, parseLevel(cfg.Log.Level)); err == nil && h != nil {
			extra = append(extra, h)
			closers = append(closers, closer.Close)
		}
	}

	logger, err := logx.New(logCfg, version, extra...)
	if err != nil {
		return nil, err
	}
	closers = append(closers, logger.Close)

	box, err := outbox.Open(cfg.DataDir, logger.Logger)
	if err != nil {
		return nil, closeAllOnError(closers, err)
	}
	closers = append(closers, box.Close)

	audioStore, err := storage.NewDiskStore(cfg.AudioDir, logger.Logger)
	if err != nil {
		return nil, closeAllOnError(closers, err)
	}

	src, err := avaya.NewIMAPSource(cfg.IMAP, logger.Logger)
	if err != nil {
		return nil, closeAllOnError(closers, err)
	}
	closers = append(closers, src.Close)

	sources := []app.Source{{Kind: app.SourceAvaya, Label: cfg.MailboxLabel, Mail: src}}
	var portaSrc *porta.Source
	if cfg.Porta.Enabled() {
		portaSrc = porta.NewSource(cfg.Porta, logger.Logger)
		closers = append(closers, portaSrc.Close)
		sources = append(sources, app.Source{Kind: app.SourcePorta, Label: cfg.Porta.Label, Mail: portaSrc})
	}

	snd := sender.New(cfg.API, http.DefaultTransport, logger.Logger)

	var mailer *notify.Alerter
	if cfg.SMTP.Enabled() {
		mailer = notify.NewAlerter(notify.NewMailer(cfg.SMTP), logger.Logger, cfg.SiteName, version, "http://"+cfg.UI.Listen)
	}

	clock := app.SystemClock{}
	alerts := app.NewAlertSet(clock, func(a app.Alert) {
		// Every newly raised alert reaches the event log exactly once, and the
		// inbox when e-mail alerts are on.
		if a.Level == app.AlertError {
			logger.Error("alert raised", "alert", a.Key, "message", a.Message)
		} else {
			logger.Warn("alert raised", "alert", a.Key, "message", a.Message)
		}
		// Alerts about vm-relay itself or this PC are e-mailed as they are
		// raised. Outages are e-mailed by mailOutages once they have lasted;
		// everything else stays in the UI and the logs unless the scope is all.
		if mailer != nil && (cfg.EmailAll || app.IsSystemAlert(a.Key)) {
			mailer.Notify(a.Key, string(a.Level), a.Message)
		}
	})

	relay := app.NewRelay(sources, box, snd, audioStore, storage.NewDisk(), clock, alerts,
		logger.Logger, settingsFrom(cfg), cfg.DataDir)
	runner := app.NewRunner(relay, cfg.PollInterval, logger.Logger)

	tester := newChecker(cfg, src, snd)
	ui := web.New(cfg, box, audioStore, storage.NewDisk(), relay, runner, alerts, logger.Ring, tester, logger.Logger)

	return &application{
		cfg: cfg, logger: logger, box: box, src: src, porta: portaSrc, snd: snd, audio: audioStore,
		alerts: alerts, mailer: mailer, relay: relay, runner: runner, web: ui, closed: closers,
	}, nil
}

// Close releases every resource in reverse order.
func (a *application) Close() {
	for i := len(a.closed) - 1; i >= 0; i-- {
		if err := a.closed[i](); err != nil {
			// We are shutting down; report but keep closing the rest.
			a.logger.Warn("close failed", "err", err.Error())
		}
	}
}

// run starts the UI and the cycle loop, blocking until ctx is cancelled.
func (a *application) run(ctx context.Context) error {
	go func() {
		if err := a.web.Serve(ctx); err != nil {
			a.logger.Error("ui server stopped", "err", err.Error())
		}
	}()
	a.logger.Info("service started", "version", version, "env", a.cfg.EnvPath,
		"send_enabled", a.cfg.SendEnabled, "mailbox", a.cfg.MailboxLabel,
		"porta_enabled", a.cfg.Porta.Enabled(), "porta_mailbox", a.cfg.Porta.Label)
	// A cycle stuck for stallLimit cannot be recovered from inside: exit, and
	// Windows restarts the service after a minute (restart-on-failure).
	go a.watchResources(ctx)
	a.runner.WatchStalls(stallLimit, func(stalled time.Duration) {
		if a.mailer != nil {
			// Sent before exiting, with its own time limit: the cycle is stuck, not us.
			mctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if err := a.mailer.NotifyNow(mctx, app.AlertKeyStalled, string(app.AlertError), fmt.Sprintf(
				"vm-relay made no progress for %d minutes and is restarting itself. Voicemails left meanwhile are picked up after the restart. If this repeats, check the Voicemail Pro server.",
				int(stalled.Minutes()))); err != nil {
				a.logger.Warn("alert email failed", "alert", app.AlertKeyStalled, "err", err.Error())
			}
			cancel()
		}
		a.Close() // flush and close the log before exiting
		os.Exit(exitStalled)
	})
	a.runner.Run(ctx)
	return nil
}

// watchResources checks once a minute whether vm-relay's own memory, handles or
// goroutines are building up, and raises (or clears) the resources alert. The
// same tick e-mails outages that have lasted.
func (a *application) watchResources(ctx context.Context) {
	lim := app.ResourceLimits{
		PrivateBytes: int64(a.cfg.MemoryLimitMB) << 20,
		Handles:      a.cfg.HandleLimit,
		Goroutines:   goroutineLimit,
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			app.CheckResources(a.alerts, selfstat.Read(), lim)
			a.mailOutages()
		}
	}
}

// mailOutages e-mails each Avaya, PortaSwitch or API outage that is still
// active after ALERT_EMAIL_AFTER_MINUTES, once per outage, so a brief drop
// sends nothing. With the scope "all" they were already e-mailed when raised.
func (a *application) mailOutages() {
	if a.mailer == nil || !a.cfg.EmailOutages {
		return
	}
	for _, al := range a.alerts.Active() {
		if !app.IsOutageAlert(al.Key) {
			continue
		}
		hold := a.cfg.EmailAfter
		if al.Key == app.AlertKeyNoSuccess {
			hold = 0 // raised only after ALERT_NO_SUCCESS_MINUTES: it has lasted already
		}
		a.mailer.NotifyHeld(al.Key, string(al.Level), al.Message, al.Since, hold)
	}
}

// settingsFrom maps the validated config onto the app's minimal Settings.
func settingsFrom(cfg *config.Config) app.Settings {
	return app.Settings{
		SiteName:         cfg.SiteName,
		MaxSendsPerMin:   cfg.API.MaxSendsPerMin,
		SendEnabled:      cfg.SendEnabled,
		Cutover:          cutoverFrom(cfg.Cutover),
		RetryGiveUp:      cfg.RetryGiveUp,
		AudioKeep:        cfg.AudioKeepDays,
		AudioMaxBytes:    cfg.AudioMaxBytes,
		HistoryKeep:      cfg.HistoryKeepDays,
		DiskMinFreeBytes: cfg.DiskMinFreeGB * 1024 * 1024 * 1024,
		AlertNoSuccess:   cfg.AlertNoSuccess,
		BacklogCount:     cfg.BacklogCount,
		MarkRead:         cfg.MarkRead,
	}
}

func cutoverFrom(c config.Cutover) app.CutoverPolicy {
	switch c.Mode {
	case config.CutoverAll:
		return app.CutoverPolicy{Mode: app.CutoverAll}
	case config.CutoverSince:
		return app.CutoverPolicy{Mode: app.CutoverSince, Since: c.Since}
	default:
		return app.CutoverPolicy{Mode: app.CutoverNewOnly}
	}
}

func parseLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func closeAllOnError(closers []func() error, cause error) error {
	for i := len(closers) - 1; i >= 0; i-- {
		_ = closers[i]()
	}
	return cause
}

// resolveEnvPath picks the .env path: the --env flag, else ./dev.env when it
// exists (developer convenience), else the standard ProgramData location.
func resolveEnvPath(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if _, err := os.Stat("dev.env"); err == nil {
		return "dev.env"
	}
	return filepath.FromSlash(`C:\ProgramData\vm-relay\.env`)
}

// loadConfig loads and validates the config at the resolved path.
func loadConfig(flagVal string) (*config.Config, error) {
	path := resolveEnvPath(flagVal)
	cfg, err := config.Load(path)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", path, err)
	}
	cfg.UI.Version = version
	return cfg, nil
}
