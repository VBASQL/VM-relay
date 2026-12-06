package notify

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/config"
)

// fakeSMTP is a minimal plain SMTP server on loopback that records one message.
type fakeSMTP struct {
	l    net.Listener
	mu   sync.Mutex
	from string
	to   []string
	data string
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{l: l}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTP) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			say("250-fake")
			say("250 8BITMIME")
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			f.mu.Lock()
			f.from = strings.TrimSpace(line[len("MAIL FROM:"):])
			f.mu.Unlock()
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			f.mu.Lock()
			f.to = append(f.to, strings.TrimSpace(line[len("RCPT TO:"):]))
			f.mu.Unlock()
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			f.mu.Lock()
			f.data = b.String()
			f.mu.Unlock()
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("500 what")
		}
	}
}

func (f *fakeSMTP) cfg() config.SMTP {
	host, port, _ := net.SplitHostPort(f.l.Addr().String())
	p, _ := strconv.Atoi(port)
	return config.SMTP{Host: host, Port: p, From: "relay@example.com", To: []string{"a@example.com", "b@example.com"}}
}

func TestSendDeliversToEveryRecipient(t *testing.T) {
	f := startFakeSMTP(t)
	err := NewMailer(f.cfg()).Send(context.Background(), "Backlog: 30 waiting\r\nBcc: evil@example.com", "line one\nline two")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(f.from, "relay@example.com") || len(f.to) != 2 {
		t.Errorf("from=%q to=%v", f.from, f.to)
	}
	head, body, _ := strings.Cut(f.data, "\r\n\r\n")
	if !strings.Contains(head, "To: a@example.com, b@example.com") || !strings.Contains(head, "Subject: Backlog: 30 waiting Bcc: evil@example.com") {
		t.Errorf("headers wrong:\n%s", head)
	}
	if strings.Contains(head, "\r\nBcc:") {
		t.Error("a line break in the subject added a header")
	}
	if body != "line one\r\nline two\r\n" {
		t.Errorf("body = %q", body)
	}
}

func TestSendTimesOutOnASilentServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }() // accept, then say nothing
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	p, _ := strconv.Atoi(port)
	m := NewMailer(config.SMTP{Host: host, Port: p, From: "r@example.com", To: []string{"a@example.com"}})
	m.timeout = time.Second

	done := make(chan error, 1)
	go func() { done <- m.Send(context.Background(), "s", "b") }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("expected an error from a server that never greets")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Send still waiting 10 s after a 1 s timeout")
	}
}

func TestRefusesPlainConnectionToAnotherHost(t *testing.T) {
	if isLoopback("smtp.example.com") || isLoopback("10.10.47.201") {
		t.Error("only this machine counts as loopback")
	}
	if !isLoopback("localhost") || !isLoopback("127.0.0.1") || !isLoopback("::1") {
		t.Error("loopback not recognised")
	}
}

type recordSender struct {
	mu   sync.Mutex
	subj []string
	err  error
}

func (r *recordSender) Send(_ context.Context, subject, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subj = append(r.subj, subject)
	return r.err
}

func TestAlerterSendsOncePerAlertWithinTheGap(t *testing.T) {
	rec := &recordSender{}
	a := NewAlerter(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), "hf-main", "v1", "http://127.0.0.1:8765")
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }

	a.Notify("backlog", "warn", "30 voicemails are waiting")
	a.Notify("backlog", "warn", "31 voicemails are waiting") // same alert flapping: suppressed
	a.Notify("auth", "error", "API rejected the token")
	a.Wait()
	now = now.Add(31 * time.Minute)
	a.Notify("backlog", "warn", "40 voicemails are waiting")
	a.Wait()

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.subj) != 3 {
		t.Fatalf("e-mails sent = %d (%v), want 3", len(rec.subj), rec.subj)
	}
	joined := strings.Join(rec.subj, "\n")
	if !strings.Contains(joined, "[vm-relay hf-main] ERROR: API rejected the token") || !strings.Contains(joined, "[vm-relay hf-main] Warning: 30 voicemails") {
		t.Errorf("subjects:\n%s", joined)
	}
}

func TestAlerterFailureDoesNotPanicOrBlock(t *testing.T) {
	rec := &recordSender{err: errors.New("smtp down")}
	a := NewAlerter(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), "s", "v", "u")
	a.Notify("k", "warn", "m")
	a.Wait()
}

func TestHeldAlertIsMailedOnlyOnceItHasLasted(t *testing.T) {
	rec := &recordSender{}
	a := NewAlerter(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), "hf-main", "v1", "u")
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	now := start
	a.now = func() time.Time { return now }
	hold := 10 * time.Minute
	sent := func() int {
		a.Wait()
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.subj)
	}

	// A flicker: down for 3 minutes, then back. Nothing is sent.
	for m := 0; m <= 3; m++ {
		now = start.Add(time.Duration(m) * time.Minute)
		a.NotifyHeld("source-down:avaya", "warn", "Avaya is not answering", start, hold)
		a.Wait() // a background send reads the clock: let it finish before moving time
	}
	if n := sent(); n != 0 {
		t.Fatalf("e-mails for a 3-minute drop = %d, want 0", n)
	}

	// A new outage that lasts: one e-mail at 10 minutes, none after.
	second := start.Add(20 * time.Minute)
	for m := 0; m <= 45; m++ {
		now = second.Add(time.Duration(m) * time.Minute)
		a.NotifyHeld("source-down:avaya", "warn", "Avaya is not answering", second, hold)
		a.Wait()
	}
	if n := sent(); n != 1 {
		t.Fatalf("e-mails for one lasting outage = %d, want 1", n)
	}
	rec.mu.Lock()
	subj := rec.subj[0]
	rec.mu.Unlock()
	if !strings.Contains(subj, "Avaya is not answering (This has lasted 10 minutes so far.)") {
		t.Errorf("subject = %q", subj)
	}

	// It recovers and fails again later: a second e-mail, after its own hold.
	third := second.Add(2 * time.Hour)
	now = third.Add(11 * time.Minute)
	a.NotifyHeld("source-down:avaya", "warn", "Avaya is not answering", third, hold)
	if n := sent(); n != 2 {
		t.Errorf("e-mails after a second outage = %d, want 2", n)
	}
}

func TestPlainRelayNeedsTheSetting(t *testing.T) {
	relay := config.SMTP{Host: "mail.example.net", Port: 2525}
	if plainAllowed(relay) {
		t.Error("an unencrypted server on another host must be refused by default")
	}
	relay.AllowPlain = true
	if !plainAllowed(relay) {
		t.Error("ALERT_SMTP_ALLOW_PLAIN should allow it")
	}
	if !plainAllowed(config.SMTP{Host: "127.0.0.1"}) {
		t.Error("a relay on this machine needs no setting")
	}
}
