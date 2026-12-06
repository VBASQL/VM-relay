package config

import (
	"fmt"
	"strings"
)

// Setting is one row in the masked settings view shown in logs and the UI.
type Setting struct {
	Key    string
	Value  string
	Secret bool // true if this held a secret and the value is masked
}

// mask hides a secret's value while still showing whether it is set.
func mask(s string) string {
	if s == "" {
		return "(empty)"
	}
	return "********"
}

// Redacted returns every effective setting with secrets masked, in a stable
// order. This is the ONLY representation of secrets allowed to leave the process
// (ground rule 6). The Settings UI page and the "service started" log line both
// use it.
func (c *Config) Redacted() []Setting {
	cutover := "new-only"
	switch c.Cutover.Mode {
	case CutoverAll:
		cutover = "all"
	case CutoverSince:
		cutover = "since:" + c.Cutover.Since.Format("2006-01-02")
	}
	out := []Setting{
		{Key: "SITE_NAME", Value: c.SiteName},
		{Key: "IMAP_HOST", Value: c.IMAP.Host},
		{Key: "IMAP_PORT", Value: fmt.Sprint(c.IMAP.Port)},
		{Key: "IMAP_CA_FILE", Value: c.IMAP.CAFile},
		{Key: "IMAP_SERVER_NAME", Value: orEmpty(c.IMAP.ServerName)},
		{Key: "IMAP_USER", Value: c.IMAP.User},
		{Key: "IMAP_PASSWORD", Value: mask(c.IMAP.Password), Secret: true},
		{Key: "MAILBOX_LABEL", Value: c.MailboxLabel},
		{Key: "POLL_SECONDS", Value: fmt.Sprint(int(c.PollInterval.Seconds()))},
		{Key: "API_URL", Value: c.API.URL},
		{Key: "API_TOKEN", Value: mask(c.API.Token), Secret: true},
		{Key: "API_TIMEOUT_SECONDS", Value: fmt.Sprint(int(c.API.Timeout.Seconds()))},
		{Key: "MAX_SENDS_PER_MINUTE", Value: fmt.Sprint(c.API.MaxSendsPerMin)},
		{Key: "AUDIO_FORMAT", Value: string(c.API.AudioFormat)},
		{Key: "CUTOVER", Value: cutover},
		{Key: "RETRY_GIVE_UP_HOURS", Value: fmt.Sprint(int(c.RetryGiveUp.Hours()))},
		{Key: "SEND_ENABLED", Value: fmt.Sprint(c.SendEnabled)},
		{Key: "MARK_READ_AFTER_DELIVERY", Value: fmt.Sprint(c.MarkRead)},
		{Key: "DATA_DIR", Value: c.DataDir},
		{Key: "AUDIO_KEEP_DAYS", Value: fmt.Sprint(int(c.AudioKeepDays.Hours() / 24))},
		{Key: "AUDIO_MAX_MB", Value: fmt.Sprint(c.AudioMaxBytes / 1024 / 1024)},
		{Key: "HISTORY_KEEP_DAYS", Value: fmt.Sprint(int(c.HistoryKeepDays.Hours() / 24))},
		{Key: "DISK_MIN_FREE_GB", Value: fmt.Sprint(c.DiskMinFreeGB)},
		{Key: "UI_LISTEN", Value: c.UI.Listen},
		{Key: "UI_PASSWORD", Value: mask(c.UI.Password), Secret: true},
		{Key: "ALERT_NO_SUCCESS_MINUTES", Value: fmt.Sprint(int(c.AlertNoSuccess.Minutes()))},
		{Key: "LOG_LEVEL", Value: c.Log.Level},
	}
	scope := "system"
	switch {
	case c.EmailAll:
		scope = "all"
	case c.EmailOutages:
		scope = "outages"
	}
	out = append(out,
		Setting{Key: "ALERT_BACKLOG_COUNT", Value: fmt.Sprint(c.BacklogCount)},
		Setting{Key: "ALERT_MEMORY_MB", Value: fmt.Sprint(c.MemoryLimitMB)},
		Setting{Key: "ALERT_HANDLES", Value: fmt.Sprint(c.HandleLimit)},
		Setting{Key: "ALERT_EMAIL_SCOPE", Value: scope},
		Setting{Key: "ALERT_EMAIL_AFTER_MINUTES", Value: fmt.Sprint(int(c.EmailAfter.Minutes()))},
	)
	if c.SMTP.Enabled() {
		out = append(out,
			Setting{Key: "ALERT_SMTP_HOST", Value: c.SMTP.Host},
			Setting{Key: "ALERT_SMTP_PORT", Value: fmt.Sprint(c.SMTP.Port)},
			Setting{Key: "ALERT_SMTP_ALLOW_PLAIN", Value: fmt.Sprint(c.SMTP.AllowPlain)},
			Setting{Key: "ALERT_SMTP_USER", Value: orEmpty(c.SMTP.User)},
			Setting{Key: "ALERT_SMTP_PASSWORD", Value: mask(c.SMTP.Password), Secret: true},
			Setting{Key: "ALERT_EMAIL_FROM", Value: c.SMTP.From},
			Setting{Key: "ALERT_EMAIL_TO", Value: strings.Join(c.SMTP.To, ", ")},
		)
	} else {
		out = append(out, Setting{Key: "ALERT_SMTP_HOST", Value: "(empty: e-mail alerts off)"})
	}
	if c.Porta.Enabled() {
		out = append(out,
			Setting{Key: "PORTA_URL", Value: c.Porta.URL},
			Setting{Key: "PORTA_LOGIN", Value: c.Porta.Login},
			Setting{Key: "PORTA_PASSWORD", Value: mask(c.Porta.Password), Secret: true},
			Setting{Key: "PORTA_API_TOKEN", Value: mask(c.Porta.Token), Secret: true},
			Setting{Key: "PORTA_MAILBOX_LABEL", Value: c.Porta.Label},
		)
	} else {
		out = append(out, Setting{Key: "PORTA_URL", Value: "(empty: PortaSwitch source off)"})
	}
	return out
}

func orEmpty(s string) string {
	if s == "" {
		return "(empty)"
	}
	return s
}
