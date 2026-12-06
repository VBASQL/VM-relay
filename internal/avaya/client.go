package avaya

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/config"
)

// mailboxName is the UMS inbox. Avaya exposes voicemails in INBOX.
const mailboxName = "INBOX"

// dialer opens a TLS IMAP connection. Injected so tests can point at an
// in-memory server; production uses client.DialTLS.
type dialer func(addr string, tc *tls.Config) (*client.Client, error)

// IMAPSource is the read-only Avaya mail source. It implements app.MailSource.
type IMAPSource struct {
	cfg  config.IMAP
	log  *slog.Logger
	tls  *tls.Config
	dial dialer

	mu       sync.Mutex
	c        *client.Client
	validity uint32
	selected bool
}

// Option customises an IMAPSource, used mainly by tests.
type Option func(*IMAPSource)

// WithDialer overrides how the TLS connection is made (tests).
func WithDialer(d dialer) Option { return func(s *IMAPSource) { s.dial = d } }

// WithTLSConfig overrides the TLS config (tests).
func WithTLSConfig(tc *tls.Config) Option { return func(s *IMAPSource) { s.tls = tc } }

// NewIMAPSource builds the source. The IP Office root certificate is loaded
// lazily on the first connection (not here), so read-only commands like `status`
// and `version` work even when the certificate is absent. TLS verification
// cannot be disabled. RequireRuntime checks the certificate is present before
// `check`/`run`/the service start.
func NewIMAPSource(cfg config.IMAP, log *slog.Logger, opts ...Option) (*IMAPSource, error) {
	s := &IMAPSource{cfg: cfg, log: log, dial: dialWithTimeout(cfg.Timeout)}
	for _, o := range opts {
		o(s)
	}
	return s, nil
}

// defaultConnectTimeout applies when the config carries no timeout.
const defaultConnectTimeout = 30 * time.Second

// dialWithTimeout returns the production dialer: TCP connect, TLS handshake and
// the server greeting must all finish within timeout.
//
// Why not client.DialTLS: it dials with no timeout at all, so a server that
// accepts the connection and then says nothing (Voicemail Pro busy or hung)
// blocks the handshake forever. The cycle never returns, nothing is logged and
// no alert can fire. That stopped vm-relay from 2026-12-05 02:14 until the PC
// was reset 36 hours later. With a net.Dialer that has a Timeout, go-imap also
// puts that deadline on the handshake and greeting.
func dialWithTimeout(timeout time.Duration) dialer {
	if timeout <= 0 {
		timeout = defaultConnectTimeout
	}
	return func(addr string, tc *tls.Config) (*client.Client, error) {
		return client.DialWithDialerTLS(&net.Dialer{Timeout: timeout}, addr, tc)
	}
}

// ensureTLS builds the TLS config once, loading the CA file. Called on connect.
func (s *IMAPSource) ensureTLS() error {
	if s.tls != nil {
		return nil
	}
	tc, err := buildTLS(s.cfg)
	if err != nil {
		return err
	}
	s.tls = tc
	return nil
}

// buildTLS loads the CA file into a root pool and sets the verification name.
func buildTLS(cfg config.IMAP) (*tls.Config, error) {
	serverName := cfg.ServerName
	if serverName == "" {
		serverName = cfg.Host
	}
	tc := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, apperr.New(apperr.Config, "avaya.buildTLS", fmt.Errorf("read CA %s: %w", cfg.CAFile, err))
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, apperr.New(apperr.Config, "avaya.buildTLS",
				fmt.Errorf("no certificates found in %s", cfg.CAFile))
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// Snapshot opens the mailbox read-only and returns its UIDVALIDITY and all UIDs.
// It reconnects fresh each cycle, bounding connection age and recovering from a
// server that dropped an idle connection between cycles.
func (s *IMAPSource) Snapshot(ctx context.Context) (app.Snapshot, error) {
	const op = "avaya.Snapshot"
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closeLocked()
	if err := s.connectLocked(ctx); err != nil {
		return app.Snapshot{}, err
	}
	if err := s.selectLocked(); err != nil {
		return app.Snapshot{}, err
	}

	// NewSearchCriteria with no fields matches ALL (RFC 3501 §6.4.4).
	uids, err := s.c.UidSearch(imap.NewSearchCriteria())
	if err != nil {
		return app.Snapshot{}, apperr.New(apperr.Retryable, op, fmt.Errorf("UID SEARCH: %w", err))
	}
	s.log.Debug("mailbox examined", "mailbox", mailboxName, "uidvalidity", s.validity, "messages", len(uids))
	return app.Snapshot{UIDValidity: s.validity, UIDs: uids}, nil
}

// Fetch downloads one message by UID with BODY.PEEK and parses it.
func (s *IMAPSource) Fetch(ctx context.Context, uid uint32) (app.RawMessage, error) {
	const op = "avaya.Fetch"
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.c == nil || !s.selected {
		if err := s.connectLocked(ctx); err != nil {
			return app.RawMessage{}, err
		}
		if err := s.selectLocked(); err != nil {
			return app.RawMessage{}, err
		}
	}

	seqset := new(imap.SeqSet)
	seqset.AddNum(uid)
	// Peek: true => BODY.PEEK[], which does not set \Seen.
	section := &imap.BodySectionName{Peek: true}
	items := []imap.FetchItem{section.FetchItem(), imap.FetchInternalDate}

	messages := make(chan *imap.Message, 1)
	done := make(chan error, 1)
	go func() { done <- s.c.UidFetch(seqset, items, messages) }()

	var msg *imap.Message
	for m := range messages {
		msg = m
	}
	if err := <-done; err != nil {
		return app.RawMessage{}, apperr.New(apperr.Retryable, op, fmt.Errorf("UID FETCH %d: %w", uid, err))
	}
	if msg == nil {
		return app.RawMessage{}, apperr.New(apperr.Retryable, op, fmt.Errorf("uid %d not returned", uid))
	}

	lit := msg.GetBody(section)
	if lit == nil {
		return app.RawMessage{}, apperr.New(apperr.Permanent, op, fmt.Errorf("uid %d has no body", uid))
	}
	raw, err := io.ReadAll(lit)
	if err != nil {
		return app.RawMessage{}, apperr.New(apperr.Retryable, op, fmt.Errorf("read body uid %d: %w", uid, err))
	}

	parsed, err := parseMessage(raw)
	if err != nil {
		return app.RawMessage{}, apperr.Wrap(fmt.Sprintf("%s: uid %d", op, uid), err)
	}
	parsed.UID = uid
	// Fall back to the server's INTERNALDATE if the message had no usable Date.
	if parsed.ReceivedAt.IsZero() && !msg.InternalDate.IsZero() {
		parsed.ReceivedAt = msg.InternalDate
	}
	return parsed, nil
}

// MarkRead sets \Seen on the given UIDs, after the API accepted them, so
// Voicemail Pro housekeeping (which deletes only read messages) can clear them.
//
// It SELECTs the mailbox read-write for this one command, refuses if the
// UIDVALIDITY is not the one the UIDs belong to, issues a silent UID STORE
// +FLAGS (\Seen), and leaves the mailbox to be re-EXAMINEd read-only by the
// next Fetch. It never deletes, moves or expunges.
// Ref: RFC 3501 §6.3.1 (SELECT), §6.4.6 (STORE), §2.3.1.1 (UIDVALIDITY).
func (s *IMAPSource) MarkRead(ctx context.Context, validity uint32, uids []uint32) error {
	const op = "avaya.MarkRead"
	if len(uids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.c == nil {
		if err := s.connectLocked(ctx); err != nil {
			return err
		}
	}
	// The next Fetch must re-EXAMINE, whatever happens below.
	s.selected = false
	status, err := s.c.Select(mailboxName, false)
	if err != nil {
		// The connection from this cycle's snapshot is often dead by now: go-imap
		// drops an idle connection after Timeout, and sending voicemails between
		// the snapshot and this call can take longer. Reconnect once and retry.
		s.closeLocked()
		if cerr := s.connectLocked(ctx); cerr != nil {
			return cerr
		}
		status, err = s.c.Select(mailboxName, false)
		if err != nil {
			return apperr.New(apperr.Retryable, op, fmt.Errorf("SELECT %s: %w", mailboxName, err))
		}
	}
	if status.UidValidity != validity {
		return apperr.New(apperr.Integrity, op, fmt.Errorf(
			"UIDVALIDITY is %d, expected %d: mailbox rebuilt, nothing marked", status.UidValidity, validity))
	}
	seqset := new(imap.SeqSet)
	seqset.AddNum(uids...)
	item := imap.FormatFlagsOp(imap.AddFlags, true) // +FLAGS.SILENT
	if err := s.c.UidStore(seqset, item, []interface{}{imap.SeenFlag}, nil); err != nil {
		return apperr.New(apperr.Retryable, op, fmt.Errorf("UID STORE %d message(s) +FLAGS (\\Seen): %w", len(uids), err))
	}
	s.log.Debug("imap marked read", "mailbox", mailboxName, "messages", len(uids))
	return nil
}

// Close logs out and drops the connection.
func (s *IMAPSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
	return nil
}

func (s *IMAPSource) connectLocked(ctx context.Context) error {
	const op = "avaya.connect"
	if err := s.ensureTLS(); err != nil {
		return err
	}
	c, err := s.dial(s.cfg.Addr(), s.tls)
	if err != nil {
		return apperr.New(apperr.Retryable, op, fmt.Errorf("dial %s: %w", s.cfg.Addr(), err))
	}
	c.Timeout = s.cfg.Timeout
	if err := c.Login(s.cfg.User, s.cfg.Password); err != nil {
		_ = c.Logout()
		// A refused login is an auth problem: every cycle will fail the same way.
		return apperr.New(apperr.Auth, op, fmt.Errorf("login as %s: %w", s.cfg.User, err))
	}
	s.c = c
	s.selected = false
	s.log.Debug("imap login ok", "host", s.cfg.Host, "user", s.cfg.User)
	if ctx.Err() != nil {
		s.closeLocked()
		return apperr.New(apperr.Retryable, op, ctx.Err())
	}
	return nil
}

func (s *IMAPSource) selectLocked() error {
	const op = "avaya.select"
	// readOnly=true issues EXAMINE, so nothing is ever marked \Seen.
	status, err := s.c.Select(mailboxName, true)
	if err != nil {
		return apperr.New(apperr.Retryable, op, fmt.Errorf("EXAMINE %s: %w", mailboxName, err))
	}
	s.validity = status.UidValidity
	s.selected = true
	return nil
}

func (s *IMAPSource) closeLocked() {
	if s.c == nil {
		return
	}
	if err := s.c.Logout(); err != nil {
		s.log.Debug("imap logout error", "err", err.Error())
	}
	// Close the socket whatever LOGOUT did: a server that never answers with
	// BYE would otherwise leave it open until the garbage collector finds it.
	_ = s.c.Terminate()
	s.c = nil
	s.selected = false
}

// ensure IMAPSource satisfies the port.
var _ app.MailSource = (*IMAPSource)(nil)
