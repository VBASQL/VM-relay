package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/avaya"
	"github.com/vbasql/vm-relay/internal/config"
	"github.com/vbasql/vm-relay/internal/porta"
	"github.com/vbasql/vm-relay/internal/sender"
)

// checker runs the connectivity tests behind `check` and the Settings buttons. It
// never sends a voicemail.
type checker struct {
	cfg    *config.Config
	src    *avaya.IMAPSource
	client *http.Client
}

func newChecker(cfg *config.Config, src *avaya.IMAPSource, _ *sender.Sender) *checker {
	return &checker{
		cfg: cfg,
		src: src,
		client: &http.Client{
			Timeout: cfg.API.Timeout,
			// Never follow a redirect, same as the sender: the token must not leak.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// TestAvaya verifies the certificate, the login and the mailbox by taking one
// read-only snapshot. It changes nothing on Avaya.
func (c *checker) TestAvaya(ctx context.Context) error {
	snap, err := c.src.Snapshot(ctx)
	if err != nil {
		return err
	}
	_ = snap
	return nil
}

// avayaStatus returns the message count for the check report.
func (c *checker) avayaStatus(ctx context.Context) (uidValidity uint32, messages int, err error) {
	snap, err := c.src.Snapshot(ctx)
	if err != nil {
		return 0, 0, err
	}
	return snap.UIDValidity, len(snap.UIDs), nil
}

// portaStatus signs in to PortaBilling and lists the voicemail box once. It
// changes nothing: listing never marks a message heard.
func portaStatus(ctx context.Context, src *porta.Source) (int, error) {
	snap, err := src.Snapshot(ctx)
	if err != nil {
		return 0, err
	}
	return len(snap.UIDs), nil
}

// TestAPI confirms the endpoint is reachable over verified TLS. Any HTTP response
// counts as reachable; only a transport failure is an error. Nothing is posted.
func (c *checker) TestAPI(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.API.URL, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if c.cfg.API.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.API.Token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("reach %s: %w", c.cfg.API.URL, err)
	}
	_ = resp.Body.Close()
	return nil
}

// emailScope names which alerts are e-mailed, as written in ALERT_EMAIL_SCOPE.
func emailScope(cfg *config.Config) string {
	switch {
	case cfg.EmailAll:
		return "all"
	case cfg.EmailOutages:
		return fmt.Sprintf("outages (after %d min)", int(cfg.EmailAfter.Minutes()))
	default:
		return "system"
	}
}

// cmdCheck tests the certificate, Avaya login, mailbox and API; sends nothing.
func cmdCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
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
	a, err := buildApp(cfg, buildOptions{console: true})
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	chk := newChecker(cfg, a.src, a.snd)

	fmt.Printf("vm-relay %s check\n", version)
	fmt.Printf("  env:        %s\n", cfg.EnvPath)
	fmt.Printf("  IMAP:       %s (user %s)\n", cfg.IMAP.Addr(), cfg.IMAP.User)

	// Every part is tested even after one fails, so a single run shows the whole
	// picture (e.g. PortaSwitch fine while Avaya is unreachable from this PC).
	failed := 0
	validity, count, err := chk.avayaStatus(ctx)
	if err != nil {
		fmt.Printf("  Avaya:      FAIL: %v\n", err)
		failed++
	} else {
		fmt.Printf("  Avaya:      OK (UIDVALIDITY=%d, %d message(s), read-only)\n", validity, count)
	}

	if a.porta != nil {
		fmt.Printf("  Porta:      %s (login %s, mailbox %s)\n", cfg.Porta.URL, cfg.Porta.Login, cfg.Porta.Label)
		n, err := portaStatus(ctx, a.porta)
		if err != nil {
			fmt.Printf("  Porta:      FAIL: %v\n", err)
			failed++
		} else {
			fmt.Printf("  Porta:      OK (%d voicemail(s), read-only)\n", n)
		}
	} else {
		fmt.Printf("  Porta:      off (PORTA_URL empty)\n")
	}

	if err := chk.TestAPI(ctx); err != nil {
		fmt.Printf("  API:        FAIL: %v\n", err)
		failed++
	} else {
		fmt.Printf("  API:        reachable: %s\n", cfg.API.URL)
	}
	if cfg.SMTP.Enabled() {
		fmt.Printf("  E-mail:     alerts to %s via %s:%d, scope %s (test with: vm-relay test-email)\n",
			strings.Join(cfg.SMTP.To, ", "), cfg.SMTP.Host, cfg.SMTP.Port, emailScope(cfg))
	} else {
		fmt.Printf("  E-mail:     alerts off (ALERT_SMTP_HOST empty)\n")
	}
	fmt.Printf("  UI:         http://%s  (nothing was sent)\n", cfg.UI.Listen)
	if failed > 0 {
		return fmt.Errorf("check failed: %d part(s) failed", failed)
	}
	return nil
}
