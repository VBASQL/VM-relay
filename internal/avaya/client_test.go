package avaya

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/client"
	imapserver "github.com/emersion/go-imap/server"

	"github.com/vbasql/vm-relay/internal/apperr"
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

// seenFlags reports, per UID, whether a plain client sees \Seen.
func seenFlags(t *testing.T, addr string) map[uint32]bool {
	t.Helper()
	c, err := client.Dial(addr)
	if err != nil {
		t.Fatalf("check dial: %v", err)
	}
	defer func() { _ = c.Logout() }()
	if err := c.Login("username", "password"); err != nil {
		t.Fatalf("check login: %v", err)
	}
	if _, err := c.Select("INBOX", true); err != nil {
		t.Fatalf("check examine: %v", err)
	}
	seq := new(imap.SeqSet)
	seq.AddRange(1, 0)
	ch := make(chan *imap.Message, 16)
	done := make(chan error, 1)
	go func() { done <- c.UidFetch(seq, []imap.FetchItem{imap.FetchUid, imap.FetchFlags}, ch) }()
	out := map[uint32]bool{}
	for m := range ch {
		for _, f := range m.Flags {
			if f == imap.SeenFlag {
				out[m.Uid] = true
			}
		}
		if _, ok := out[m.Uid]; !ok {
			out[m.Uid] = false
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("check fetch: %v", err)
	}
	return out
}

func TestMarkReadSetsSeenOnlyOnGivenUIDs(t *testing.T) {
	addr, stop := startServer(t)
	defer stop()

	seed, err := client.Dial(addr)
	if err != nil {
		t.Fatalf("seed dial: %v", err)
	}
	if err := seed.Login("username", "password"); err != nil {
		t.Fatalf("seed login: %v", err)
	}
	for i := 0; i < 2; i++ {
		raw := buildMessage("Caller (8455350244)", "Voicemail", "Fri, 27 Nov 2026 10:15:00 -0500")
		if err := seed.Append("INBOX", nil, time.Now(), bytes.NewBuffer(raw)); err != nil {
			t.Fatalf("seed append: %v", err)
		}
	}
	_ = seed.Logout()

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
	last := snap.UIDs[len(snap.UIDs)-1]
	before := seenFlags(t, addr)

	// A wrong UIDVALIDITY (mailbox rebuilt) must mark nothing.
	if err := src.MarkRead(ctx, snap.UIDValidity+1, []uint32{last}); !apperr.Is(err, apperr.Integrity) {
		t.Fatalf("MarkRead with stale UIDVALIDITY: err = %v, want Integrity", err)
	}
	if seenFlags(t, addr)[last] {
		t.Fatal("a stale UIDVALIDITY must not mark anything")
	}

	if err := src.MarkRead(ctx, snap.UIDValidity, []uint32{last}); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	after := seenFlags(t, addr)
	if !after[last] {
		t.Errorf("uid %d not marked read", last)
	}
	for uid, was := range before {
		if uid != last && after[uid] != was {
			t.Errorf("uid %d changed (%v -> %v); only %d should be marked", uid, was, after[uid], last)
		}
	}

	// Fetch still works afterwards (re-EXAMINEs) and the client never deletes.
	if _, err := src.Fetch(ctx, last); err != nil {
		t.Fatalf("Fetch after MarkRead: %v", err)
	}
	mu.Lock()
	commands := strings.ToUpper(rec.String())
	mu.Unlock()
	if !strings.Contains(commands, `+FLAGS.SILENT (\SEEN)`) {
		t.Errorf("expected UID STORE +FLAGS.SILENT (\\Seen), got:\n%s", commands)
	}
	for _, forbidden := range []string{"EXPUNGE", " COPY ", "APPEND", " DELETE ", " MOVE ", "-FLAGS", " FLAGS ("} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("client issued %q:\n%s", strings.TrimSpace(forbidden), commands)
		}
	}
}

// A server that accepts the connection but never answers (no TLS handshake, no
// greeting) must not hang the poller: this is what stopped vm-relay silently on
// 2026-12-05 02:14 until the PC was reset 36 hours later.
func TestSnapshotTimesOutWhenServerNeverAnswers(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c) // accept, then say nothing
			mu.Unlock()
		}
	}()
	defer func() {
		mu.Lock()
		for _, c := range held {
			_ = c.Close()
		}
		mu.Unlock()
	}()

	host, portStr, _ := net.SplitHostPort(l.Addr().String())
	port, _ := strconv.Atoi(portStr)
	// The production dialer (no WithDialer), with a short timeout.
	src, err := NewIMAPSource(
		config.IMAP{Host: host, Port: port, User: "u", Password: "p", Timeout: 2 * time.Second},
		testLogger(), WithTLSConfig(&tls.Config{InsecureSkipVerify: true}), //nolint:gosec // test server, never reached
	)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := src.Snapshot(context.Background()); done <- err }()
	select {
	case err := <-done:
		if !apperr.Is(err, apperr.Retryable) {
			t.Errorf("err = %v, want a Retryable connect error", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Snapshot is still waiting 15 s after a 2 s timeout: a silent server hangs the poller forever")
	}
}

// The snapshot's connection is often dead by the time voicemails have been sent
// (go-imap drops an idle connection after Timeout). MarkRead must reconnect.
func TestMarkReadReconnectsWhenTheConnectionDied(t *testing.T) {
	addr, stop := startServer(t)
	defer stop()
	src, err := NewIMAPSource(
		config.IMAP{Host: "127.0.0.1", Port: 143, User: "username", Password: "password", Timeout: 5 * time.Second},
		testLogger(), WithDialer(func(string, *tls.Config) (*client.Client, error) { return client.Dial(addr) }), WithTLSConfig(&tls.Config{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	ctx := context.Background()
	snap, err := src.Snapshot(ctx)
	if err != nil || len(snap.UIDs) == 0 {
		t.Fatalf("Snapshot: %v (%d uids)", err, len(snap.UIDs))
	}
	uid := snap.UIDs[len(snap.UIDs)-1]

	_ = src.c.Terminate() // the connection dies while voicemails are being sent

	if err := src.MarkRead(ctx, snap.UIDValidity, []uint32{uid}); err != nil {
		t.Fatalf("MarkRead on a dead connection: %v (want a reconnect and success)", err)
	}
	if !seenFlags(t, addr)[uid] {
		t.Errorf("uid %d not marked read after the reconnect", uid)
	}
}
