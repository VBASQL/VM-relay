package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/notify"
)

// cmdTestEmail sends one test message through the configured SMTP server, so
// the e-mail settings can be proven before an alert depends on them.
func cmdTestEmail(args []string) error {
	fs := flag.NewFlagSet("test-email", flag.ContinueOnError)
	envPath := fs.String("env", "", "path to the .env file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*envPath)
	if err != nil {
		return err
	}
	if !cfg.SMTP.Enabled() {
		return fmt.Errorf("e-mail alerts are off: set ALERT_SMTP_HOST and ALERT_EMAIL_TO in %s", cfg.EnvPath)
	}
	fmt.Printf("Sending a test e-mail via %s:%d as %s to %s ...\n",
		cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.From, strings.Join(cfg.SMTP.To, ", "))

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	subject := fmt.Sprintf("[vm-relay %s] Test e-mail", cfg.SiteName)
	body := fmt.Sprintf("This is a test from vm-relay %s on site %s.\n\nIf you can read this, alert e-mails will reach you.\n", version, cfg.SiteName)
	if err := notify.NewMailer(cfg.SMTP).Send(ctx, subject, body); err != nil {
		return err
	}
	fmt.Println("Accepted by the mail server. Check the inbox (and the spam folder).")
	return nil
}
