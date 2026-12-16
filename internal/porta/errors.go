package porta

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// maxSnippet is how much of an unexpected response body is kept in an error.
const maxSnippet = 300

// Fault is a PortaBilling API fault: HTTP 500 with a JSON body
// {"faultcode": "...", "faultstring": "..."}.
type Fault struct {
	Code    string `json:"faultcode"`
	Message string `json:"faultstring"`
}

// Error renders the code and the human-readable text.
func (f *Fault) Error() string {
	if f.Message == "" {
		return "fault " + f.Code
	}
	return fmt.Sprintf("fault %s: %s", f.Code, f.Message)
}

// authWords mark a fault as a credential or session problem. The docs do not
// list fault codes; real ones look like "Server.Session.auth_failed" or
// "Client.Session.check_auth.auth_failed".
var authWords = []string{"auth", "login", "session", "password", "token", "credential", "access_denied", "forbidden"}

// faultKind decides what the relay does about a fault.
func faultKind(code string) apperr.Kind {
	lc := strings.ToLower(code)
	for _, w := range authWords {
		if strings.Contains(lc, w) {
			return apperr.Auth
		}
	}
	if strings.HasPrefix(lc, "client.") {
		// The request itself was rejected; repeating it will not help.
		return apperr.Permanent
	}
	// Server.* and anything unrecognised: assume transient and retry next cycle.
	return apperr.Retryable
}

// passwordExpired reports whether a login fault means the password must be
// changed before the account can sign in. Seen on Telinta, 2026-12-15:
// "Server.Session.alert_You_must_change_password".
func passwordExpired(code string) bool {
	return strings.Contains(strings.ToLower(code), "must_change_password")
}

// lockedOut reports whether a login fault means the server has locked the
// login for a while after too many attempts. Seen on Telinta, 2026-12-15:
// "Server.Session.cannot_login_brute_force_activity".
func lockedOut(code string) bool {
	return strings.Contains(strings.ToLower(code), "brute_force")
}

// parseFault reads a fault body, reporting false when it is not one.
func parseFault(body []byte) (*Fault, bool) {
	var f Fault
	if err := json.Unmarshal(body, &f); err != nil || f.Code == "" {
		return nil, false
	}
	return &f, true
}

// classify maps a non-2xx HTTP response to an apperr with a kind. op names the
// API method so the log says which call failed.
func classify(op string, resp *http.Response, body []byte) error {
	status := resp.StatusCode
	if f, ok := parseFault(body); ok {
		return apperr.New(faultKind(f.Code), op, fmt.Errorf("HTTP %d: %w", status, f))
	}
	snippet := snip(body)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return apperr.New(apperr.Auth, op, fmt.Errorf("HTTP %d: %s", status, snippet))
	case status == http.StatusNotFound:
		return apperr.New(apperr.Config, op,
			fmt.Errorf("HTTP 404: no such API endpoint; check PORTA_URL (the account API base, e.g. https://mybilling.telinta.com:8445)"))
	case status >= 300 && status < 400:
		// Redirects are never followed: the password or token must not reach
		// another host. Usually PORTA_URL has the wrong scheme, host or port.
		return apperr.New(apperr.Config, op,
			fmt.Errorf("HTTP %d redirect to %q refused; check PORTA_URL", status, resp.Header.Get("Location")))
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		return apperr.New(apperr.Retryable, op, fmt.Errorf("HTTP %d: %s", status, snippet))
	default:
		return apperr.New(apperr.Permanent, op, fmt.Errorf("HTTP %d: %s", status, snippet))
	}
}

// snip shortens a body for an error message and keeps it on one line.
func snip(body []byte) string {
	s := strings.Join(strings.Fields(string(body)), " ")
	if len(s) > maxSnippet {
		s = s[:maxSnippet] + "…"
	}
	if s == "" {
		return "(empty body)"
	}
	return s
}
