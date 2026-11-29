package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/config"
	"github.com/vbasql/vm-relay/internal/logx"
	"github.com/vbasql/vm-relay/internal/outbox"
)

type fakeStore struct{}

func (fakeStore) List(context.Context, outbox.Filter) ([]app.Voicemail, error) { return nil, nil }
func (fakeStore) Get(context.Context, string) (app.Voicemail, bool, error) {
	return app.Voicemail{}, false, nil
}
func (fakeStore) Attempts(context.Context, string) ([]app.Attempt, error) { return nil, nil }
func (fakeStore) CountsSince(context.Context, time.Time) (map[app.State]int, error) {
	return map[app.State]int{}, nil
}
func (fakeStore) LastSuccess(context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}
func (fakeStore) Meta(context.Context, string) (string, bool, error) { return "", false, nil }

type fakeAudio struct{}

func (fakeAudio) Load(string) ([]byte, error) { return nil, os.ErrNotExist }
func (fakeAudio) FolderBytes() (int64, error) { return 0, nil }

type fakeDisk struct{}

func (fakeDisk) FreeBytes(string) (int64, error) { return 50 << 30, nil }

type fakeControl struct{ paused bool }

func (f *fakeControl) Pause(context.Context, string) error                    { f.paused = true; return nil }
func (f *fakeControl) Resume(context.Context, string) error                   { f.paused = false; return nil }
func (f *fakeControl) AcknowledgeMailboxChange(context.Context, string) error { return nil }
func (f *fakeControl) Resend(context.Context, string, string) error           { return nil }
func (f *fakeControl) MarkSkipped(context.Context, string, string) error      { return nil }
func (f *fakeControl) Paused(context.Context) (bool, string)                  { return f.paused, "" }

type fakeTrigger struct{ fired bool }

func (f *fakeTrigger) TriggerNow() { f.fired = true }

func newTestServer(t *testing.T) (*Server, *fakeControl, *fakeTrigger) {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".env")
	_ = os.WriteFile(p, []byte("UI_PASSWORD=sekret\nIMAP_PASSWORD=x\nAPI_TOKEN=y\n"), 0o600)
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	cfg.UI.Version = "test"
	ctrl := &fakeControl{}
	trig := &fakeTrigger{}
	ring := logx.NewRing(10, slog.LevelDebug)
	alerts := app.NewAlertSet(app.SystemClock{}, nil)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(cfg, fakeStore{}, fakeAudio{}, fakeDisk{}, ctrl, trig, alerts, ring, nil, log)
	return s, ctrl, trig
}

func TestUIRequiresLogin(t *testing.T) {
	s, _, _ := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("GET / without login = %d, want 303 redirect", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login" {
		t.Errorf("redirect to %q, want /login", loc)
	}
}

func TestWrongPasswordRejected(t *testing.T) {
	s, _, _ := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.PostForm(ts.URL+"/login", url.Values{"password": {"wrong"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password = %d, want 401", resp.StatusCode)
	}
}

func TestLoginThenDashboardAndSettingsMasked(t *testing.T) {
	s, _, _ := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// Log in.
	resp, err := client.PostForm(ts.URL+"/login", url.Values{"password": {"sekret"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	// Dashboard renders.
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), "Dashboard") {
		t.Error("dashboard did not render")
	}

	// Settings masks the secret.
	resp, err = client.Get(ts.URL + "/settings")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(body), "sekret") {
		t.Error("settings page leaked the raw UI password")
	}
	if !strings.Contains(string(body), "********") {
		t.Error("settings page should show masked secrets")
	}
}

func TestAllPagesRender(t *testing.T) {
	s, _, _ := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	r, _ := client.PostForm(ts.URL+"/login", url.Values{"password": {"sekret"}})
	_ = r.Body.Close()

	// Each template must execute without error against empty data.
	for _, path := range []string{"/", "/messages", "/messages?state=failed&number=555", "/logs", "/logs?level=ERROR", "/settings", "/api/status"} {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d\n%s", path, resp.StatusCode, string(body))
		}
	}
}

func TestControlActionsRequireLoginButWorkAfter(t *testing.T) {
	s, ctrl, trig := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Unauthenticated control POST redirects to login (does not act).
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, _ := noRedirect.Post(ts.URL+"/control/pause", "", nil)
	_ = resp.Body.Close()
	if ctrl.paused {
		t.Error("pause acted without authentication")
	}

	// After login, actions work.
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	r, _ := client.PostForm(ts.URL+"/login", url.Values{"password": {"sekret"}})
	_ = r.Body.Close()

	r, _ = client.Post(ts.URL+"/control/pause", "", nil)
	_ = r.Body.Close()
	if !ctrl.paused {
		t.Error("pause did not act after login")
	}
	r, _ = client.Post(ts.URL+"/control/run-now", "", nil)
	_ = r.Body.Close()
	if !trig.fired {
		t.Error("run-now did not trigger a cycle")
	}
}
