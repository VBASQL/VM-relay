package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const (
	sessionCookie = "vmr_session"
	sessionTTL    = 12 * time.Hour
)

// sessionStore holds valid session tokens in memory. The UI is a single local
// process, so in-memory sessions are enough; a restart simply requires logging in
// again.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time // token -> expiry
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: map[string]time.Time{}}
}

// create issues a new session. It first drops every expired one: an expired
// token is otherwise only removed when a browser presents it again, and the
// tray (whose cookie jar forgets the cookie at expiry) never does, so the map
// would grow by a couple of entries a day for as long as the service runs.
func (s *sessionStore) create() string {
	tok := randomToken()
	now := time.Now()
	s.mu.Lock()
	for t, exp := range s.sessions {
		if now.After(exp) {
			delete(s.sessions, t)
		}
	}
	s.sessions[tok] = now.Add(sessionTTL)
	s.mu.Unlock()
	return tok
}

func (s *sessionStore) valid(tok string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[tok]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.sessions, tok)
		return false
	}
	return true
}

func (s *sessionStore) remove(tok string) {
	s.mu.Lock()
	delete(s.sessions, tok)
	s.mu.Unlock()
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// require wraps a handler so it is only reached with a valid session. Otherwise
// it redirects to the login page.
func (s *Server) require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil || !s.sessions.valid(c.Value) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// checkPassword compares the submitted password with UI_PASSWORD in constant
// time, so a wrong guess cannot be timed character by character.
func (s *Server) checkPassword(given string) bool {
	want := s.cfg.UI.Password
	if want == "" {
		return false // an empty UI_PASSWORD means the UI is locked, not open
	}
	return subtle.ConstantTimeCompare([]byte(given), []byte(want)) == 1
}

// setSessionCookie issues the session cookie. It is HttpOnly and SameSite=Strict;
// Secure is omitted because the UI is plain HTTP on localhost by design.
func setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}
