package porta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/config"
)

const (
	maxJSONBytes  = 16 << 20 // a long message list is still far below this
	maxAudioBytes = 64 << 20 // anything larger is not a voicemail
	// tokenMargin renews the access token this long before it expires, so a
	// call never races the expiry.
	tokenMargin = time.Minute
	// After a refused login the next attempt waits loginBackoffMin, doubling per
	// further refusal up to loginBackoffMax. Why: the relay polls every few
	// seconds, and a refused login repeated at that pace gets the account locked
	// for "brute force activity" (Telinta, 2026-12-15), which then also blocks
	// the person trying to fix the password.
	loginBackoffMin = 5 * time.Minute
	loginBackoffMax = time.Hour
)

// client is a minimal PortaBilling JSON API client. It holds one session,
// logs in lazily and once more when the server says the session is gone.
type client struct {
	cfg  config.Porta
	http *http.Client
	now  func() time.Time

	mu        sync.Mutex
	token     string    // access_token (Bearer), preferred
	sessionID string    // session_id, used in auth_info when no access_token is issued
	expires   time.Time // zero when the server gave no lifetime

	refused  error     // the last login refusal; nil once a login succeeds
	refusals int       // refusals in a row, which set the wait
	retryAt  time.Time // no login is attempted before this while refused is set
}

func newClient(cfg config.Porta, rt http.RoundTripper, now func() time.Time) *client {
	return &client{
		cfg: cfg,
		now: now,
		http: &http.Client{
			Transport: rt,
			Timeout:   cfg.Timeout,
			// Never follow a redirect: the password or token must not reach
			// another host. classify reports the 3xx as a Config problem.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// loginResponse is the subset of Session/login's reply we use.
type loginResponse struct {
	AccessToken string `json:"access_token"`
	SessionID   string `json:"session_id"`
	ExpiresIn   int64  `json:"expires_in"`
	MFAEnabled  int    `json:"mfa_enabled"`
	MFAVerified int    `json:"mfa_verified"`
}

// loginLocked opens a session, unless a login was refused recently: then it
// answers with that refusal again, without contacting the server, until the
// back-off has passed. Only a refusal (Auth) backs off; a network failure is
// retried at the normal pace. Caller holds c.mu.
func (c *client) loginLocked(ctx context.Context) error {
	if c.refused != nil && c.now().Before(c.retryAt) {
		return apperr.Wrap(fmt.Sprintf("porta.login: not tried again until %s after a refusal",
			c.retryAt.Format("15:04")), c.refused)
	}
	err := c.attemptLoginLocked(ctx)
	switch {
	case err == nil:
		c.refused, c.refusals = nil, 0
	case apperr.Is(err, apperr.Auth):
		c.refusals++
		wait := loginBackoff(c.refusals)
		var locked *app.LoginLockedError
		if errors.As(err, &locked) {
			// Already locked out: every further attempt may keep the lock alive.
			wait = loginBackoffMax
		}
		c.refused, c.retryAt = err, c.now().Add(wait)
	}
	return err
}

// loginBackoff is the wait after the n-th refusal in a row (n >= 1).
func loginBackoff(n int) time.Duration {
	d := loginBackoffMin
	for i := 1; i < n && d < loginBackoffMax; i++ {
		d *= 2
	}
	return min(d, loginBackoffMax)
}

// attemptLoginLocked sends one Session/login. Caller holds c.mu.
func (c *client) attemptLoginLocked(ctx context.Context) error {
	const op = "porta.login"
	params := map[string]string{"login": c.cfg.Login}
	if c.cfg.Token != "" {
		params["token"] = c.cfg.Token
	} else {
		params["password"] = c.cfg.Password
	}
	resp, body, err := c.post(ctx, op, "Session/login", map[string]any{"params": params}, "")
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		if f, ok := parseFault(body); ok && passwordExpired(f.Code) {
			// The password is right but must be replaced before any session is
			// opened: say so, with where to change it, instead of "login refused".
			pe := &app.PasswordExpiredError{Account: c.cfg.Login, Portal: c.cfg.URL,
				Err: fmt.Errorf("HTTP %d: %w", resp.StatusCode, f)}
			if c.cfg.Token == "" {
				pe.Setting = "PORTA_PASSWORD"
			}
			return apperr.New(apperr.Auth, op, pe)
		}
		if f, ok := parseFault(body); ok && lockedOut(f.Code) {
			return apperr.New(apperr.Auth, op, &app.LoginLockedError{Account: c.cfg.Login,
				Err: fmt.Errorf("HTTP %d: %w", resp.StatusCode, f)})
		}
		return classify(op, resp, body)
	}
	var lr loginResponse
	if err := decodeJSON(resp, body, &lr); err != nil {
		return apperr.New(apperr.Config, op, err)
	}
	if lr.MFAEnabled == 1 && lr.MFAVerified == 0 {
		return apperr.New(apperr.Auth, op, fmt.Errorf(
			"multi-factor authentication is on for %s; use PORTA_API_TOKEN or turn MFA off for this account", c.cfg.Login))
	}
	if lr.AccessToken == "" && lr.SessionID == "" {
		return apperr.New(apperr.Auth, op, errors.New("login answered without an access_token or session_id"))
	}
	c.token, c.sessionID = lr.AccessToken, lr.SessionID
	c.expires = time.Time{}
	if lr.ExpiresIn > 0 {
		c.expires = c.now().Add(time.Duration(lr.ExpiresIn)*time.Second - tokenMargin)
	}
	return nil
}

// ensureSessionLocked logs in when there is no session or it is about to expire.
func (c *client) ensureSessionLocked(ctx context.Context) error {
	if c.token == "" && c.sessionID == "" {
		return c.loginLocked(ctx)
	}
	if !c.expires.IsZero() && !c.now().Before(c.expires) {
		return c.loginLocked(ctx)
	}
	return nil
}

// forgetSessionLocked drops the session so the next call logs in again.
func (c *client) forgetSessionLocked() { c.token, c.sessionID, c.expires = "", "", time.Time{} }

// call invokes Service/method with params and decodes the JSON reply into out
// (which may be nil). An auth fault on a live session triggers one fresh login
// and one retry, which covers a session the server expired early.
func (c *client) call(ctx context.Context, method string, params any, out any) error {
	resp, body, err := c.do(ctx, method, params)
	if err != nil {
		return err
	}
	if err := decodeJSON(resp, body, out); err != nil {
		return apperr.New(apperr.Config, "porta."+method, err)
	}
	return nil
}

// download invokes a method whose 2xx reply is a file, not JSON. It returns the
// body and its Content-Type. A JSON 2xx reply means no file came back.
func (c *client) download(ctx context.Context, method string, params any) ([]byte, string, error) {
	op := "porta." + method
	resp, body, err := c.do(ctx, method, params)
	if err != nil {
		return nil, "", err
	}
	ct := resp.Header.Get("Content-Type")
	if isJSON(ct) {
		// Documented reply when the file is not available: {"success": 0}.
		return nil, ct, apperr.New(apperr.Retryable, op, fmt.Errorf("no file returned: %s", snip(body)))
	}
	return body, ct, nil
}

// do runs one authenticated call with the single re-login retry. It returns
// only 2xx responses; anything else is classified into an apperr.
func (c *client) do(ctx context.Context, method string, params any) (*http.Response, []byte, error) {
	op := "porta." + method
	c.mu.Lock()
	defer c.mu.Unlock()

	for attempt := 0; ; attempt++ {
		if err := c.ensureSessionLocked(ctx); err != nil {
			return nil, nil, err
		}
		req := map[string]any{"params": params}
		if c.token == "" {
			// Older releases issue only a session_id, passed in auth_info.
			req["auth_info"] = map[string]string{"session_id": c.sessionID}
		}
		resp, body, err := c.post(ctx, op, method, req, c.token)
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode/100 == 2 {
			return resp, body, nil
		}
		cerr := classify(op, resp, body)
		if attempt == 0 && apperr.Is(cerr, apperr.Auth) {
			// The session may simply have expired: log in once more and retry.
			// If the fresh login is refused, that error is returned instead.
			c.forgetSessionLocked()
			continue
		}
		return nil, nil, cerr
	}
}

// post sends one JSON request to /rest/<method>. Transport failures are
// Retryable. The body is read in full, capped by the expected content.
func (c *client) post(ctx context.Context, op, method string, payload any, bearer string) (*http.Response, []byte, error) {
	buf, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, apperr.New(apperr.Internal, op, fmt.Errorf("encode request: %w", err))
	}
	endpoint := c.cfg.URL + "/rest/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(buf))
	if err != nil {
		return nil, nil, apperr.New(apperr.Config, op, fmt.Errorf("build request for %s: %w", hostOf(endpoint), err))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, audio/*, */*")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Timeout, refused connection, TLS failure, DNS: all may clear up. The
		// error names the host only; the URL path and body carry no secrets but
		// stay out of the log anyway.
		return nil, nil, apperr.New(apperr.Retryable, op, fmt.Errorf("POST %s: %w", hostOf(endpoint), err))
	}
	defer func() { _ = resp.Body.Close() }()

	limit := int64(maxJSONBytes)
	if !isJSON(resp.Header.Get("Content-Type")) {
		limit = maxAudioBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, nil, apperr.New(apperr.Retryable, op, fmt.Errorf("read reply from %s: %w", hostOf(endpoint), err))
	}
	if int64(len(body)) > limit {
		return nil, nil, apperr.New(apperr.Permanent, op, fmt.Errorf("reply larger than %d bytes", limit))
	}
	return resp, body, nil
}

// logout ends the session, best effort. Caller ignores the error.
func (c *client) logout(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" && c.sessionID == "" {
		return nil
	}
	req := map[string]any{"params": map[string]string{}}
	if c.token == "" {
		req["auth_info"] = map[string]string{"session_id": c.sessionID}
	}
	resp, body, err := c.post(ctx, "porta.logout", "Session/logout", req, c.token)
	c.forgetSessionLocked()
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return classify("porta.logout", resp, body)
	}
	return nil
}

// decodeJSON parses a 2xx JSON reply into out. A non-JSON 2xx reply usually
// means PORTA_URL points at a web page rather than the API.
func decodeJSON(resp *http.Response, body []byte, out any) error {
	if !isJSON(resp.Header.Get("Content-Type")) {
		return fmt.Errorf("expected JSON, got %q (%s); check PORTA_URL", resp.Header.Get("Content-Type"), snip(body))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode reply: %w (%s)", err, snip(body))
	}
	return nil
}

func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.Contains(strings.ToLower(contentType), "json")
	}
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return "(invalid URL)"
}
