// Package notify e-mails vm-relay's alerts over SMTP, so a problem reaches a
// person without anyone opening the UI.
//
// What it can and cannot report: it runs inside the service, so it reports
// anything the service notices (a backlog building, the API or a mailbox login
// refusing, a stalled cycle before the restart). It cannot report the PC being
// off or frozen; that needs a check from outside the PC.
//
// Security: the password is only ever sent over TLS (implicit on port 465,
// STARTTLS otherwise). A server that offers no STARTTLS is refused, unless it
// is on this machine (a local relay) or ALERT_SMTP_ALLOW_PLAIN names it as a
// relay that takes no password; then only the alert text crosses the network
// unencrypted, never a credential. Ref: RFC 5321 (SMTP), RFC 3207 (STARTTLS),
// RFC 5322.
package notify

import (
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/config"
)

// sendTimeout bounds one whole delivery: connect, TLS, login and the message.
// Every step shares it through the connection deadline, so a server that
// accepts the connection and then says nothing cannot hang the caller.
const sendTimeout = 30 * time.Second

// Mailer sends plain-text e-mails through one SMTP server.
type Mailer struct {
	cfg     config.SMTP
	timeout time.Duration
	tls     *tls.Config // nil = verify against the system roots with ServerName = host
	now     func() time.Time
}

// NewMailer returns a Mailer for cfg. Nothing is contacted until Send.
func NewMailer(cfg config.SMTP) *Mailer {
	return &Mailer{cfg: cfg, timeout: sendTimeout, now: time.Now}
}

// Send delivers one message to every configured recipient.
func (m *Mailer) Send(ctx context.Context, subject, body string) error {
	const op = "notify.Send"
	addr := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	deadline := m.now().Add(m.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	d := &net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("%s: connect %s: %w", op, addr, err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}

	tc := m.tls
	if tc == nil {
		tc = &tls.Config{ServerName: m.cfg.Host, MinVersion: tls.VersionTLS12}
	}
	secure := false
	if m.cfg.Port == 465 { // implicit TLS
		tconn := tls.Client(conn, tc)
		if err := tconn.Handshake(); err != nil {
			return fmt.Errorf("%s: TLS with %s: %w", op, addr, err)
		}
		conn, secure = tconn, true
	}

	c, err := smtp.NewClient(conn, m.cfg.Host)
	if err != nil {
		return fmt.Errorf("%s: greeting from %s: %w", op, addr, err)
	}
	defer func() { _ = c.Close() }()

	if !secure {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tc); err != nil {
				return fmt.Errorf("%s: STARTTLS with %s: %w", op, addr, err)
			}
			secure = true
		} else if !plainAllowed(m.cfg) {
			return fmt.Errorf("%s: %s offers no STARTTLS; refusing to send over an unencrypted connection (for a relay that needs no password, set ALERT_SMTP_ALLOW_PLAIN=true)", op, addr)
		}
	}
	if m.cfg.User != "" {
		if !secure && !isLoopback(m.cfg.Host) {
			return fmt.Errorf("%s: refusing to send the password without TLS", op)
		}
		if err := c.Auth(smtp.PlainAuth("", m.cfg.User, m.cfg.Password, m.cfg.Host)); err != nil {
			return fmt.Errorf("%s: login to %s as %s: %w", op, addr, m.cfg.User, err)
		}
	}

	if err := c.Mail(m.cfg.From); err != nil {
		return fmt.Errorf("%s: sender %s refused: %w", op, m.cfg.From, err)
	}
	for _, to := range m.cfg.To {
		if err := c.Rcpt(to); err != nil {
			return fmt.Errorf("%s: recipient %s refused: %w", op, to, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("%s: DATA: %w", op, err)
	}
	if _, err := w.Write(m.message(subject, body)); err != nil {
		return fmt.Errorf("%s: write message: %w", op, err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("%s: message not accepted: %w", op, err)
	}
	// The message is accepted at this point; a failed QUIT changes nothing.
	_ = c.Quit()
	return nil
}

// message renders the RFC 5322 text. Header values are stripped of line breaks
// so nothing in an alert's text can add a header.
func (m *Mailer) message(subject, body string) []byte {
	var b strings.Builder
	now := m.now()
	h := func(k, v string) { b.WriteString(k + ": " + oneLine(v) + "\r\n") }
	h("From", m.cfg.From)
	h("To", strings.Join(m.cfg.To, ", "))
	h("Subject", mime.QEncoding.Encode("utf-8", oneLine(subject)))
	h("Date", now.Format(time.RFC1123Z))
	h("Message-ID", fmt.Sprintf("<%d.vm-relay@%s>", now.UnixNano(), domainOf(m.cfg.From)))
	h("MIME-Version", "1.0")
	h("Content-Type", "text/plain; charset=utf-8")
	h("Content-Transfer-Encoding", "8bit")
	h("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"))
	b.WriteString("\r\n")
	return []byte(b.String())
}

func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }), " ")
}

func domainOf(addr string) string {
	if i := strings.LastIndexByte(addr, '@'); i >= 0 && i+1 < len(addr) {
		return strings.Trim(addr[i+1:], "> ")
	}
	return "localhost"
}

// plainAllowed reports whether a message may be sent to cfg's server without
// encryption: it is this machine, or the operator said the relay offers none.
func plainAllowed(cfg config.SMTP) bool { return cfg.AllowPlain || isLoopback(cfg.Host) }

// isLoopback reports whether host is this machine.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
