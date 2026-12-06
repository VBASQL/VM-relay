package notify

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// minGap is the least time between two e-mails about the same alert, so a
// condition hovering around its threshold cannot flood the inbox.
const minGap = 30 * time.Minute

// Sender is what the Alerter needs from a Mailer (a fake in tests).
type Sender interface {
	Send(ctx context.Context, subject, body string) error
}

// Alerter turns a raised alert into one e-mail.
type Alerter struct {
	send    Sender
	log     *slog.Logger
	site    string // SITE_NAME, in the subject so several sites can share an inbox
	version string
	uiURL   string
	gap     time.Duration
	now     func() time.Time

	mu   sync.Mutex
	last map[string]time.Time // alert key -> when it was last e-mailed
	held map[string]time.Time // alert key -> the occurrence (its start) NotifyHeld e-mailed
	wg   sync.WaitGroup
}

// NewAlerter returns an Alerter that sends through send.
func NewAlerter(send Sender, log *slog.Logger, site, version, uiURL string) *Alerter {
	return &Alerter{send: send, log: log, site: site, version: version, uiURL: uiURL,
		gap: minGap, now: time.Now, last: map[string]time.Time{}, held: map[string]time.Time{}}
}

// Notify e-mails the alert in the background and returns at once, so a slow
// mail server never delays the cycle that raised it. A failure is logged as a
// warning; it never raises an alert of its own.
func (a *Alerter) Notify(key, level, message string) {
	if !a.due(key) {
		return
	}
	a.sendAsync(key, level, message)
}

// NotifyHeld e-mails an alert only once it has lasted hold, and once per
// occurrence, so a connection that drops and comes straight back sends nothing.
// since is when this occurrence began: an alert that clears and returns has a
// new since and waits out hold again. Call it repeatedly while the alert is
// active.
func (a *Alerter) NotifyHeld(key, level, message string, since time.Time, hold time.Duration) {
	lasted := a.now().Sub(since)
	if lasted < hold {
		return
	}
	a.mu.Lock()
	sent := a.held[key].Equal(since)
	a.mu.Unlock()
	if sent || !a.due(key) {
		return
	}
	a.mu.Lock()
	a.held[key] = since
	a.mu.Unlock()
	if m := int(lasted.Minutes()); m > 0 {
		message = fmt.Sprintf("%s (This has lasted %d minutes so far.)", message, m)
	}
	a.sendAsync(key, level, message)
}

// sendAsync sends in the background; the caller has already checked due.
func (a *Alerter) sendAsync(key, level, message string) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		if err := a.NotifyNow(ctx, key, level, message); err != nil {
			a.log.Warn("alert email failed", "alert", key, "err", err.Error())
		}
	}()
}

// NotifyNow sends the alert and waits for the result. The watchdog uses it just
// before the service exits, when a background send would be cut off.
func (a *Alerter) NotifyNow(ctx context.Context, key, level, message string) error {
	subject := fmt.Sprintf("[vm-relay %s] %s: %s", a.site, levelWord(level), shorten(message, 90))
	body := fmt.Sprintf("%s\n\nAlert:   %s\nSite:    %s\nTime:    %s\nVersion: %s\nConsole: %s (on the relay PC)\n",
		message, key, a.site, a.now().Format("2006-01-02 15:04:05 MST"), a.version, a.uiURL)
	return a.send.Send(ctx, subject, body)
}

// Wait blocks until background sends have finished (shutdown and tests).
func (a *Alerter) Wait() { a.wg.Wait() }

// due reports whether key may be e-mailed now, and records that it was.
func (a *Alerter) due(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if t, ok := a.last[key]; ok && now.Sub(t) < a.gap {
		return false
	}
	a.last[key] = now
	return true
}

func levelWord(level string) string {
	if level == "error" {
		return "ERROR"
	}
	return "Warning"
}

func shorten(s string, n int) string {
	s = oneLine(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
