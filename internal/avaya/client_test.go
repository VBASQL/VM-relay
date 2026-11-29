package avaya

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/client"
	imapserver "github.com/emersion/go-imap/server"

	"github.com/vbasql/vm-relay/internal/config"
)

// recordConn tees everything the client writes so the test can prove the client
// issues only read-only IMAP commands.
type recordConn struct {
	net.Conn
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (c *recordConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.buf.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// startServer runs an in-memory IMAP server and returns its address plus a
// cleanup. AllowInsecureAuth lets the test skip TLS.
func startServer(t *testing.T) (addr string, stop func()) {
	t.Helper()
	be := memory.New()
	s := imapserver.New(be)
	s.AllowInsecureAuth = true
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = s.Serve(l) }()
	return l.Addr().String(), func() { _ = s.Close(); _ = l.Close() }
}

func TestIMAPSourceIsReadOnly(t *testing.T) {
	addr, stop := startServer(t)
	defer stop()

	// Seed a voicemail using a plain (unrecorded) client via APPEND.
	seed, err := client.Dial(addr)
	if err != nil {
		t.Fatalf("seed dial: %v", err)
	}
	if err := seed.Login("username", "password"); err != nil {
		t.Fatalf("seed login: %v", err)
	}
	raw := buildMessage("Moshe Cohen (8455350244)", "Voicemail", "Fri, 27 Nov 2026 10:15:00 -0500")
	if err := seed.Append("INBOX", nil, time.Now(), bytes.NewBuffer(raw)); err != nil {
		t.Fatalf("seed append: %v", err)
	}
	_ = seed.Logout()

	// Now connect through a recording dialer and run Snapshot + Fetch.
	var mu sync.Mutex
	rec := &bytes.Buffer{}
	dialer := func(_ string, _ *tls.Config) (*client.Client, error) {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			return nil, err
		}
		return client.New(&recordConn{Conn: conn, mu: &mu, buf: rec})
	}

	src, err := NewIMAPSource(
		config.IMAP{Host: "127.0.0.1", Port: 143, User: "username", Password: "password", Timeout: 5 * time.Second},
		testLogger(), WithDialer(dialer), WithTLSConfig(&tls.Config{}),
	)
	if err != nil {
		t.Fatalf("NewIMAPSource: %v", err)
	}
	defer func() { _ = src.Close() }()

	ctx := context.Background()
	snap, err := src.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.UIDs) == 0 {
		t.Fatal("expected at least one UID (the seeded message plus any defaults)")
	}

	msg, err := src.Fetch(ctx, snap.UIDs[len(snap.UIDs)-1])
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if msg.CallerNumber != "8455350244" {
		t.Errorf("fetched caller number = %q, want 8455350244", msg.CallerNumber)
	}

	mu.Lock()
	commands := strings.ToUpper(rec.String())
	mu.Unlock()

	// It must open read-only and peek, and must never mutate the mailbox.
	if !strings.Contains(commands, "EXAMINE") {
		t.Error("expected EXAMINE (read-only open), got:\n" + commands)
	}
	if !strings.Contains(commands, "BODY.PEEK") {
		t.Error("expected BODY.PEEK fetch, got:\n" + commands)
	}
	for _, forbidden := range []string{" STORE ", "EXPUNGE", " COPY ", "APPEND", " DELETE ", " MOVE "} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("client issued a mutating command %q:\n%s", strings.TrimSpace(forbidden), commands)
		}
	}
}
