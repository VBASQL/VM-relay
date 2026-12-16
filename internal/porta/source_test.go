package porta

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/config"
)

// pcmWAV builds a 1-second 8 kHz mono 16-bit PCM WAV.
func pcmWAV() []byte {
	data := make([]byte, 16000)
	var b bytes.Buffer
	w := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("RIFF")
	w(uint32(36 + len(data)))
	b.WriteString("WAVEfmt ")
	w(uint32(16))
	w(uint16(1))     // PCM
	w(uint16(1))     // mono
	w(uint32(8000))  // sample rate
	w(uint32(16000)) // byte rate
	w(uint16(2))     // block align
	w(uint16(16))    // bits
	b.WriteString("data")
	w(uint32(len(data)))
	b.Write(data)
	return b.Bytes()
}

// fakePorta is a scripted PortaBilling server. Handlers per method may be
// overridden; calls are recorded.
type fakePorta struct {
	srv *httptest.Server

	mu       sync.Mutex
	calls    []string
	bodies   map[string][]map[string]any
	auths    []string
	logins   int
	seenNow  bool // flags returned by details after a download
	override map[string]http.HandlerFunc
}

func newFakePorta(t *testing.T) *fakePorta {
	f := &fakePorta{bodies: map[string][]map[string]any{}, override: map[string]http.HandlerFunc{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePorta) source(t *testing.T, cfg config.Porta) *Source {
	t.Helper()
	cfg.URL = f.srv.URL
	if cfg.Login == "" {
		cfg.Login = "12125550100"
	}
	if cfg.Password == "" && cfg.Token == "" {
		cfg.Password = "pw"
	}
	cfg.Timeout = 5 * time.Second
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	clock := func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	return NewSource(cfg, log, WithTransport(f.srv.Client().Transport), WithClock(clock))
}

func jsonReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fault(w http.ResponseWriter, code, msg string) {
	jsonReply(w, http.StatusInternalServerError, map[string]string{"faultcode": code, "faultstring": msg})
}

// handle overrides one method's reply.
func (f *fakePorta) handle(method string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.override[method] = h
}

// loginCount is how many times Session/login was called.
func (f *fakePorta) loginCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logins
}

// params returns the "params" object of the n-th call to method.
func (f *fakePorta) params(method string, n int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, _ := f.bodies[method][n]["params"].(map[string]any)
	return p
}

// lastAuth is the Authorization header of the most recent call.
func (f *fakePorta) lastAuth() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.auths[len(f.auths)-1]
}

func (f *fakePorta) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.countLocked(method)
}

func (f *fakePorta) countLocked(method string) int {
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (f *fakePorta) serve(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/rest/")
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.calls = append(f.calls, method)
	f.bodies[method] = append(f.bodies[method], body)
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	h := f.override[method]
	f.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}

	switch method {
	case "Session/login":
		f.mu.Lock()
		f.logins++
		f.mu.Unlock()
		jsonReply(w, 200, map[string]any{"access_token": "tok-1", "session_id": "sid-1", "expires_in": 3600})
	case methodList:
		jsonReply(w, 200, map[string]any{"messages": []map[string]any{
			{"message_uid": 12, "from": `"John Smith" <12125550111@sip.example.net>`, "to": "12125550100",
				"delivery_date": "27-Nov-2026 10:15:00 +0200", "flags": []string{}, "size": 40, "voicemail_duration": 7.4},
			{"message_uid": 9, "from": "12125550122", "delivery_date": "27-Nov-2026 09:00:00 +0200",
				"flags": []string{`\Seen`}, "voicemail_duration": 3},
			{"message_uid": 10, "from": "fax", "delivery_date": "27-Nov-2026 09:30:00 +0200", "fax_pages": 2},
		}})
	case methodDetails:
		flags := []string{}
		if p, _ := body["params"].(map[string]any); p != nil && p["message_uid"] == float64(9) {
			flags = []string{`\Seen`} // matches the list: message 9 was already heard
		}
		f.mu.Lock()
		if f.seenNow && f.countLocked(methodAttachment) > 0 {
			flags = []string{`\Seen`}
		}
		f.mu.Unlock()
		jsonReply(w, 200, map[string]any{"subject": "Voice Message", "flags": flags,
			"body_structures": []map[string]any{
				{"bodytype": "text", "bodysubtype": "plain", "file_name": ""},
				{"bodytype": "audio", "bodysubtype": "x-wav", "file_name": "msg0012.au"},
			}})
	case methodAttachment:
		w.Header().Set("Content-Type", "audio/x-wav")
		_, _ = w.Write(pcmWAV())
	case methodSetFlag:
		jsonReply(w, 200, map[string]any{"success": 1})
	case "Session/logout":
		jsonReply(w, 200, map[string]any{"success": 1})
	default:
		fault(w, "Client.unknown_method", method)
	}
}

func TestSnapshotListsVoicemailsSortedAndSkipsFax(t *testing.T) {
	f := newFakePorta(t)
	s := f.source(t, config.Porta{})
	snap, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.UIDValidity != 0 || len(snap.UIDs) != 2 || snap.UIDs[0] != 9 || snap.UIDs[1] != 12 {
		t.Errorf("snapshot = %+v, want validity 0 and UIDs [9 12] (fax 10 skipped)", snap)
	}
	if n := f.loginCount(); n != 1 {
		t.Errorf("logins = %d, want 1", n)
	}
	if got := f.lastAuth(); got != "Bearer tok-1" {
		t.Errorf("Authorization = %q, want the access token as Bearer", got)
	}
	login := f.params("Session/login", 0)
	if login["login"] != "12125550100" || login["password"] != "pw" {
		t.Errorf("login params = %v", login)
	}
}

func TestFetchBuildsMessage(t *testing.T) {
	f := newFakePorta(t)
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	m, err := s.Fetch(context.Background(), 12)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if m.CallerName != "John Smith" || m.CallerNumber != "12125550111" {
		t.Errorf("caller = %q / %q", m.CallerName, m.CallerNumber)
	}
	want := time.Date(2026, 11, 27, 8, 15, 0, 0, time.UTC)
	if !m.ReceivedAt.Equal(want) {
		t.Errorf("ReceivedAt = %v, want %v", m.ReceivedAt, want)
	}
	if m.DurationSeconds != 7 || m.AudioFormat != "pcm" || m.AudioFilename != "msg0012.wav" {
		t.Errorf("duration=%d format=%s name=%s", m.DurationSeconds, m.AudioFormat, m.AudioFilename)
	}
	if !strings.Contains(m.RawHeaders, "Source: PortaSwitch") {
		t.Errorf("RawHeaders missing source line:\n%s", m.RawHeaders)
	}
	att := f.params(methodAttachment, 0)
	if att["file_name"] != "msg0012.au" || att["format"] != "wav" {
		t.Errorf("attachment params = %v", att)
	}
	if f.count(methodSetFlag) != 0 {
		t.Error("flags must not be touched when the download left the message unheard")
	}
}

func TestFetchRestoresUnheardWhenDownloadMarkedSeen(t *testing.T) {
	f := newFakePorta(t)
	f.seenNow = true // set before the server sees any request
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fetch(context.Background(), 12); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if f.count(methodSetFlag) != 1 {
		t.Fatalf("set_mailbox_messages_flag calls = %d, want 1", f.count(methodSetFlag))
	}
	p := f.params(methodSetFlag, 0)
	if p["action"] != "remove_flag" || p["flag"] != "Seen" {
		t.Errorf("set flag params = %v, want remove_flag Seen", p)
	}
}

func TestFetchLeavesAlreadyHeardMessageAlone(t *testing.T) {
	f := newFakePorta(t)
	f.seenNow = true // set before the server sees any request
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fetch(context.Background(), 9); err != nil { // already \Seen in the list
		t.Fatalf("Fetch: %v", err)
	}
	if f.count(methodSetFlag) != 0 || f.count(methodDetails) != 1 {
		t.Errorf("an already-heard message must not be re-checked or re-flagged")
	}
}

func TestExpiredSessionLogsInAgainOnce(t *testing.T) {
	f := newFakePorta(t)
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	var expired atomic.Bool
	expired.Store(true)
	f.handle(methodList, func(w http.ResponseWriter, _ *http.Request) {
		if expired.CompareAndSwap(true, false) {
			fault(w, "Server.Session.alert_You_must_be_logged_in", "You must be logged in")
			return
		}
		jsonReply(w, 200, map[string]any{"messages": []any{}})
	})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatalf("Snapshot after expiry: %v", err)
	}
	if n := f.loginCount(); n != 2 {
		t.Errorf("logins = %d, want 2 (one re-login)", n)
	}
}

func TestLoginRefusedIsAuth(t *testing.T) {
	f := newFakePorta(t)
	f.handle("Session/login", func(w http.ResponseWriter, _ *http.Request) {
		fault(w, "Server.Session.auth_failed", "Wrong login or password")
	})
	_, err := f.source(t, config.Porta{}).Snapshot(context.Background())
	if !apperr.Is(err, apperr.Auth) {
		t.Fatalf("err = %v (kind %s), want Auth", err, apperr.KindOf(err))
	}
	if !strings.Contains(err.Error(), "Wrong login or password") {
		t.Errorf("error should carry the faultstring: %v", err)
	}
}

func TestExpiredPasswordSaysWhereToChangeIt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cfg         config.Porta
		wantSetting string
	}{
		{"password login", config.Porta{}, "PORTA_PASSWORD"},
		{"token login", config.Porta{Token: "tok"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePorta(t)
			f.handle("Session/login", func(w http.ResponseWriter, _ *http.Request) {
				fault(w, "Server.Session.alert_You_must_change_password",
					"You must change your password in order to continue using the system.")
			})
			_, err := f.source(t, tc.cfg).Snapshot(context.Background())
			if !apperr.Is(err, apperr.Auth) {
				t.Fatalf("err = %v (kind %s), want Auth", err, apperr.KindOf(err))
			}
			var pe *app.PasswordExpiredError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want a PasswordExpiredError in the chain", err)
			}
			if pe.Account != "12125550100" || pe.Portal != f.srv.URL || pe.Setting != tc.wantSetting {
				t.Errorf("got account=%q portal=%q setting=%q, want 12125550100, %s, %q",
					pe.Account, pe.Portal, pe.Setting, f.srv.URL, tc.wantSetting)
			}
			if !strings.Contains(err.Error(), "You must change your password") {
				t.Errorf("error should carry the faultstring: %v", err)
			}
		})
	}
}

// refusingPorta is a fake whose login always answers with the given fault. It
// returns a source on a clock the test moves, and a counter of login attempts.
func refusingPorta(t *testing.T, code, msg string) (s *Source, advance func(time.Duration), attempts func() int64) {
	t.Helper()
	f := newFakePorta(t)
	var n atomic.Int64
	f.handle("Session/login", func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		fault(w, code, msg)
	})
	var mu sync.Mutex
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance = func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
	cfg := config.Porta{URL: f.srv.URL, Login: "12125550100", Password: "pw", Timeout: 5 * time.Second}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewSource(cfg, log, WithTransport(f.srv.Client().Transport), WithClock(clock)), advance, n.Load
}

func TestRefusedLoginIsNotRepeatedEveryPoll(t *testing.T) {
	s, advance, attempts := refusingPorta(t, "Server.Session.auth_failed", "Wrong login or password")
	snapshot := func() error {
		_, err := s.Snapshot(context.Background())
		if !apperr.Is(err, apperr.Auth) {
			t.Fatalf("err = %v (kind %s), want Auth", err, apperr.KindOf(err))
		}
		return err
	}

	_ = snapshot()
	// Polls inside the back-off answer with the same refusal and contact nothing.
	const polls = 5
	for range polls {
		advance(30 * time.Second)
		if err := snapshot(); !strings.Contains(err.Error(), "Wrong login or password") {
			t.Errorf("error during the back-off should carry the refusal: %v", err)
		}
	}
	if n := attempts(); n != 1 {
		t.Fatalf("login attempts = %d, want 1 while backing off", n)
	}

	// Each further refusal doubles the wait, up to the maximum. The wait runs
	// from the refused attempt, so the first one is already partly used up.
	elapsed := polls * 30 * time.Second
	for i, wait := range []time.Duration{loginBackoffMin, 2 * loginBackoffMin, 4 * loginBackoffMin,
		8 * loginBackoffMin, loginBackoffMax, loginBackoffMax} {
		advance(wait - elapsed - time.Second)
		elapsed = 0
		_ = snapshot()
		if n := attempts(); n != int64(i+1) {
			t.Fatalf("step %d: login attempts = %d just before the wait ends, want %d", i, n, i+1)
		}
		advance(time.Second)
		_ = snapshot()
		if n := attempts(); n != int64(i+2) {
			t.Fatalf("step %d: login attempts = %d once the wait has passed, want %d", i, n, i+2)
		}
	}
}

func TestLockedOutLoginWaitsTheLongestBackoff(t *testing.T) {
	s, advance, attempts := refusingPorta(t, "Server.Session.cannot_login_brute_force_activity",
		"You have tried to log in to the system too many times. Please try to log in later.")
	_, err := s.Snapshot(context.Background())
	var locked *app.LoginLockedError
	if !apperr.Is(err, apperr.Auth) || !errors.As(err, &locked) || locked.Account != "12125550100" {
		t.Fatalf("err = %v, want an Auth error carrying LoginLockedError for 12125550100", err)
	}
	advance(loginBackoffMax - time.Second)
	if _, err := s.Snapshot(context.Background()); !errors.As(err, &locked) {
		t.Errorf("error during the back-off should still say the login is locked: %v", err)
	}
	if n := attempts(); n != 1 {
		t.Fatalf("login attempts = %d, want 1 before the longest back-off has passed", n)
	}
	advance(time.Second)
	_, _ = s.Snapshot(context.Background())
	if n := attempts(); n != 2 {
		t.Errorf("login attempts = %d, want 2 once it has passed", n)
	}
}

func TestLoginBackoffEndsWhenTheLoginWorksAgain(t *testing.T) {
	f := newFakePorta(t)
	var refuse atomic.Bool
	refuse.Store(true)
	var attempts atomic.Int64
	f.handle("Session/login", func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		if refuse.Load() {
			fault(w, "Server.Session.auth_failed", "Wrong login or password")
			return
		}
		jsonReply(w, 200, map[string]any{"access_token": "tok-1", "expires_in": 3600})
	})
	var mu sync.Mutex
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	cfg := config.Porta{URL: f.srv.URL, Login: "12125550100", Password: "pw", Timeout: 5 * time.Second}
	s := NewSource(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithTransport(f.srv.Client().Transport), WithClock(clock))

	if _, err := s.Snapshot(context.Background()); !apperr.Is(err, apperr.Auth) {
		t.Fatalf("err = %v, want Auth", err)
	}
	refuse.Store(false) // e.g. the password was changed in the web self-care
	mu.Lock()
	now = now.Add(loginBackoffMin)
	mu.Unlock()
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatalf("Snapshot after the back-off: %v", err)
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("login attempts = %d, want 2", n)
	}
}

func TestMFAOnAccountIsAuth(t *testing.T) {
	f := newFakePorta(t)
	f.handle("Session/login", func(w http.ResponseWriter, _ *http.Request) {
		jsonReply(w, 200, map[string]any{"session_id": "s", "mfa_enabled": 1, "mfa_verified": 0})
	})
	_, err := f.source(t, config.Porta{}).Snapshot(context.Background())
	if !apperr.Is(err, apperr.Auth) || !strings.Contains(err.Error(), "PORTA_API_TOKEN") {
		t.Fatalf("err = %v, want an Auth error pointing at PORTA_API_TOKEN", err)
	}
}

func TestTokenLoginAndSessionIDFallback(t *testing.T) {
	f := newFakePorta(t)
	f.handle("Session/login", func(w http.ResponseWriter, _ *http.Request) {
		jsonReply(w, 200, map[string]any{"session_id": "sid-old"}) // older release: no access_token
	})
	s := f.source(t, config.Porta{Token: "api-tok"})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	login := f.params("Session/login", 0)
	if login["token"] != "api-tok" || login["password"] != nil {
		t.Errorf("login params = %v, want token and no password", login)
	}
	f.mu.Lock()
	ai, _ := f.bodies[methodList][0]["auth_info"].(map[string]any)
	f.mu.Unlock()
	if ai["session_id"] != "sid-old" {
		t.Errorf("auth_info = %v, want the session_id", ai)
	}
}

func TestHTTPStatusClassification(t *testing.T) {
	cases := []struct {
		name   string
		status int
		ctype  string
		body   string
		want   apperr.Kind
	}{
		{"not found", 404, "text/html", "<html>nope</html>", apperr.Config},
		{"unavailable", 503, "text/html", "busy", apperr.Retryable},
		{"rate limited", 429, "text/plain", "slow down", apperr.Retryable},
		{"forbidden", 403, "text/plain", "no", apperr.Auth},
		{"redirect", 302, "text/html", "", apperr.Config},
		{"bad request", 400, "text/plain", "bad", apperr.Permanent},
		{"client fault", 500, "application/json", `{"faultcode":"Client.Account.invalid_param","faultstring":"x"}`, apperr.Permanent},
		{"server fault", 500, "application/json", `{"faultcode":"Server.internal","faultstring":"db"}`, apperr.Retryable},
		{"html on 200", 200, "text/html", "<html>login page</html>", apperr.Config},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakePorta(t)
			f.handle(methodList, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", c.ctype)
				if c.status/100 == 3 {
					w.Header().Set("Location", "https://elsewhere.example/")
				}
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			})
			_, err := f.source(t, config.Porta{}).Snapshot(context.Background())
			if apperr.KindOf(err) != c.want {
				t.Errorf("kind = %s, want %s (err %v)", apperr.KindOf(err), c.want, err)
			}
		})
	}
}

func TestUnreachableIsRetryable(t *testing.T) {
	f := newFakePorta(t)
	s := f.source(t, config.Porta{})
	f.srv.Close()
	_, err := s.Snapshot(context.Background())
	if !apperr.Is(err, apperr.Retryable) {
		t.Fatalf("err = %v, want Retryable", err)
	}
}

func TestFetchErrors(t *testing.T) {
	t.Run("not in list", func(t *testing.T) {
		f := newFakePorta(t)
		_, err := f.source(t, config.Porta{}).Fetch(context.Background(), 12)
		if !apperr.Is(err, apperr.Retryable) {
			t.Errorf("err = %v, want Retryable before any snapshot", err)
		}
	})
	t.Run("no audio attachment", func(t *testing.T) {
		f := newFakePorta(t)
		f.handle(methodDetails, func(w http.ResponseWriter, _ *http.Request) {
			jsonReply(w, 200, map[string]any{"body_structures": []map[string]any{{"bodytype": "text", "file_name": "a.txt"}}})
		})
		s := f.source(t, config.Porta{})
		_, _ = s.Snapshot(context.Background())
		if _, err := s.Fetch(context.Background(), 12); !apperr.Is(err, apperr.Permanent) {
			t.Errorf("err = %v, want Permanent", err)
		}
	})
	t.Run("json instead of file", func(t *testing.T) {
		f := newFakePorta(t)
		f.handle(methodAttachment, func(w http.ResponseWriter, _ *http.Request) {
			jsonReply(w, 200, map[string]any{"success": 0})
		})
		s := f.source(t, config.Porta{})
		_, _ = s.Snapshot(context.Background())
		if _, err := s.Fetch(context.Background(), 12); !apperr.Is(err, apperr.Retryable) {
			t.Errorf("err = %v, want Retryable", err)
		}
	})
	t.Run("not a wav", func(t *testing.T) {
		f := newFakePorta(t)
		f.handle(methodAttachment, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("ID3 mp3 bytes"))
		})
		s := f.source(t, config.Porta{})
		_, _ = s.Snapshot(context.Background())
		if _, err := s.Fetch(context.Background(), 12); !apperr.Is(err, apperr.Permanent) {
			t.Errorf("err = %v, want Permanent", err)
		}
	})
}

func TestHasSeenShapes(t *testing.T) {
	for raw, want := range map[string]bool{
		`["\\Seen","\\Flagged"]`: true,
		`[]`:                     false,
		`"\\Seen \\Answered"`:    true,
		`"\\Answered"`:           false,
		`null`:                   false,
	} {
		if got := hasSeen(json.RawMessage(raw)); got != want {
			t.Errorf("hasSeen(%s) = %v, want %v", raw, got, want)
		}
	}
}

// auVoicemail is what the Telinta switch returned on 2026-11-30 for
// format=wav: Content-Type audio/basic, a Sun AU file of 8 kHz µ-law.
func auVoicemail() []byte {
	var b bytes.Buffer
	be := func(v uint32) { _ = binary.Write(&b, binary.BigEndian, v) }
	samples := bytes.Repeat([]byte{0xFF}, 16000) // 2 s
	b.WriteString(".snd")
	be(24)
	be(uint32(len(samples)))
	be(1) // µ-law
	be(8000)
	be(1)
	b.Write(samples)
	return b.Bytes()
}

func TestFetchAcceptsAUFromTelinta(t *testing.T) {
	f := newFakePorta(t)
	f.handle(methodAttachment, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/basic")
		_, _ = w.Write(auVoicemail())
	})
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	m, err := s.Fetch(context.Background(), 12)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if m.AudioFormat != "ulaw" || !bytes.HasPrefix(m.WAV, []byte("RIFF")) || m.AudioFilename != "msg0012.wav" {
		t.Errorf("format=%s name=%s riff=%v, want a ulaw WAV", m.AudioFormat, m.AudioFilename, bytes.HasPrefix(m.WAV, []byte("RIFF")))
	}
}

func TestHeardRestoredEvenWhenAudioUnusable(t *testing.T) {
	f := newFakePorta(t)
	f.seenNow = true
	f.handle(methodAttachment, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("ID3 mp3 bytes"))
	})
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fetch(context.Background(), 12); !apperr.Is(err, apperr.Permanent) {
		t.Fatalf("err = %v, want Permanent", err)
	}
	if f.count(methodSetFlag) != 1 {
		t.Errorf("a download that marked the message heard must be undone even when the audio is unusable")
	}
}

// telintaDetails is the get_mailbox_message_details reply the Telinta switch
// gave on 2026-11-30: no flags, a "Caller #" display name, .au and .g729.
func telintaDetails(w http.ResponseWriter, _ *http.Request) {
	jsonReply(w, 200, map[string]any{
		"delivery_date": "30-Nov-2026 19:56:24 +0000",
		"to":            "18454142619 <18454142619@um.example.com>",
		"from":          "Caller #2633826458 <2633826458@um.example.com>",
		"subject":       "Voice Message",
		"message_uid":   63314509,
		"size":          53,
		"body_structures": []map[string]any{
			{"file_name": "voice_message.g729", "bodysubtype": "G729", "bodytype": "audio"},
			{"file_name": "voice_message.au", "bodysubtype": "basic", "bodytype": "audio"},
		},
	})
}

func TestFetchTelintaShapedReplies(t *testing.T) {
	f := newFakePorta(t)
	f.handle(methodList, func(w http.ResponseWriter, _ *http.Request) {
		jsonReply(w, 200, map[string]any{"messages": []map[string]any{
			{"delivery_date": "30-Nov-2026 19:56:24 +0000", "size": 53, "message_uid": 63314509},
		}})
	})
	f.handle(methodDetails, telintaDetails)
	f.handle(methodAttachment, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/basic")
		_, _ = w.Write(auVoicemail())
	})
	s := f.source(t, config.Porta{})
	snap, err := s.Snapshot(context.Background())
	if err != nil || len(snap.UIDs) != 1 || snap.UIDs[0] != 63314509 {
		t.Fatalf("snapshot = %+v err = %v", snap, err)
	}
	m, err := s.Fetch(context.Background(), 63314509)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if m.CallerNumber != "12633826458" || m.CallerName != "" {
		t.Errorf("caller = %q / %q, want number 12633826458 (leading 1 added, as Avaya sends it) and no name", m.CallerName, m.CallerNumber)
	}
	if got := f.params(methodAttachment, 0)["file_name"]; got != "voice_message.au" {
		t.Errorf("downloaded %v, want the .au over the .g729", got)
	}
	if !m.ReceivedAt.Equal(time.Date(2026, 11, 30, 19, 56, 24, 0, time.UTC)) || m.DurationSeconds != 2 {
		t.Errorf("received=%v duration=%d", m.ReceivedAt, m.DurationSeconds)
	}
	if !strings.Contains(m.RawHeaders, "From: Caller #2633826458") {
		t.Errorf("RawHeaders should carry the From from details:\n%s", m.RawHeaders)
	}
	// No flags reported: flags are never touched and not re-read.
	if f.count(methodSetFlag) != 0 || f.count(methodDetails) != 1 {
		t.Errorf("set_flag=%d details=%d, want 0 and 1 when the server reports no flags",
			f.count(methodSetFlag), f.count(methodDetails))
	}
}

func TestFaxIsReportedOnceThenLeftOut(t *testing.T) {
	f := newFakePorta(t)
	f.handle(methodDetails, func(w http.ResponseWriter, _ *http.Request) {
		jsonReply(w, 200, map[string]any{"body_structures": []map[string]any{
			{"file_name": "fax.pdf", "bodytype": "application", "bodysubtype": "pdf"}}})
	})
	s := f.source(t, config.Porta{})
	if _, err := s.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fetch(context.Background(), 12); !apperr.Is(err, apperr.Permanent) || !strings.Contains(err.Error(), "fax") {
		t.Fatalf("err = %v, want a Permanent fax error", err)
	}
	snap, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range snap.UIDs {
		if uid == 12 {
			t.Error("the fax should be left out of later snapshots")
		}
	}
}

func TestWithCountryCode(t *testing.T) {
	for in, want := range map[string]string{
		"2633826458":    "12633826458", // Telinta's 10-digit NANP number
		"12633826458":   "12633826458", // already has the 1
		"0633826458":    "0633826458",  // not a NANP area code
		"1633826458":    "1633826458",  // not a NANP area code
		"+442071234567": "+442071234567",
		"202":           "202", // extension
		"":              "",    // withheld
	} {
		if got := withCountryCode(in); got != want {
			t.Errorf("withCountryCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMarkReadSetsSeenFlag(t *testing.T) {
	f := newFakePorta(t)
	s := f.source(t, config.Porta{})
	if err := s.MarkRead(context.Background(), 0, []uint32{12, 9}); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	p := f.params(methodSetFlag, 0)
	if p["action"] != "set_flag" || p["flag"] != "Seen" {
		t.Errorf("params = %v, want set_flag Seen", p)
	}
	if uids, _ := p["message_uids"].([]any); len(uids) != 2 {
		t.Errorf("message_uids = %v, want both", p["message_uids"])
	}
	if err := s.MarkRead(context.Background(), 5, []uint32{12}); !apperr.Is(err, apperr.Integrity) {
		t.Errorf("err = %v, want Integrity for a non-zero UIDVALIDITY", err)
	}
}
