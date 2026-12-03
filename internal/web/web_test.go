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
	for _, path := range []string{"/", "/messages", "/messages?state=failed&number=555", "/messages?q=558810", "/logs", "/logs?level=ERROR", "/settings", "/api/status"} {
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

// newServerWithRows serves a real outbox holding n Avaya rows (UIDs 1..n, newest
// last) plus one PortaSwitch row, logged in.
func newServerWithRows(t *testing.T, n int) (*httptest.Server, *http.Client) {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".env")
	_ = os.WriteFile(p, []byte("UI_PASSWORD=sekret\nIMAP_PASSWORD=x\nAPI_TOKEN=y\n"), 0o600)
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	box, err := outbox.Open(t.TempDir(), log)
	if err != nil {
		t.Fatalf("outbox: %v", err)
	}
	t.Cleanup(func() { _ = box.Close() })
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	add := func(id, mailbox, number string, uid uint32, at time.Time) {
		v := app.Voicemail{ExternalID: id, Mailbox: mailbox, UIDValidity: 1, UID: uid, ReceivedAt: at,
			CallerNumber: number, State: app.StateSkipped, FirstSeenAt: at, UpdatedAt: at}
		if uid == 63317199 {
			v.CallerName = "Montreal PQ"
		}
		if err := box.Add(ctx, v); err != nil {
			t.Fatalf("add: %v", err)
		}
	}
	for i := 1; i <= n; i++ {
		add(app.ExternalID(app.SourceAvaya, "hf-main", "200", 1, uint32(558000+i)), "200", "12125550100",
			uint32(558000+i), base.Add(time.Duration(i)*time.Minute))
	}
	add(app.ExternalID(app.SourcePorta, "hf-main", "softswitch-managed", 0, 63317199), "softswitch-managed",
		"12633826458", 63317199, base.Add(-time.Hour))

	s := New(cfg, box, fakeAudio{}, fakeDisk{}, &fakeControl{}, &fakeTrigger{}, app.NewAlertSet(app.SystemClock{}, nil),
		logx.NewRing(10, slog.LevelDebug), nil, log)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	r, _ := client.PostForm(ts.URL+"/login", url.Values{"password": {"sekret"}})
	_ = r.Body.Close()
	return ts, client
}

func getBody(t *testing.T, c *http.Client, u string) string {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", u, resp.StatusCode)
	}
	return string(b)
}

func TestMessagesShowsSourceUIDAndCutOffNotice(t *testing.T) {
	ts, c := newServerWithRows(t, 505)
	body := getBody(t, c, ts.URL+"/messages")
	if !strings.Contains(body, "<th>UID</th>") || !strings.Contains(body, "<th>Source</th>") {
		t.Error("UID and Source columns missing")
	}
	if !strings.Contains(body, ">558505</a>") {
		t.Error("newest UID not shown")
	}
	if !strings.Contains(body, "Showing the newest 500 matches") {
		t.Error("cut-off notice missing with 506 rows")
	}
	if strings.Contains(body, ">558001</a>") {
		t.Error("the oldest row should be past the 500-row cut-off")
	}
}

func TestMessagesSearchByUIDIDAndNumber(t *testing.T) {
	ts, c := newServerWithRows(t, 505)
	cases := map[string]struct{ want, notWant string }{
		"558001":                     {">558001</a>", ">558002</a>"}, // exact UID, even past the cut-off
		"avaya:hf-main:200:1:558002": {">558002</a>", ">558003</a>"},
		"porta:":                     {">Softswitch<", ">Avaya<"},
		"2633826458":                 {">63317199</a>", ">558001</a>"},
	}
	for q, tc := range cases {
		body := getBody(t, c, ts.URL+"/messages?q="+url.QueryEscape(q))
		if !strings.Contains(body, tc.want) {
			t.Errorf("q=%q: missing %q", q, tc.want)
		}
		if strings.Contains(body, tc.notWant) {
			t.Errorf("q=%q: should not show %q", q, tc.notWant)
		}
		if strings.Contains(body, "Showing the newest") {
			t.Errorf("q=%q: no cut-off notice expected for a narrow search", q)
		}
	}
	// LIKE wildcards are literal: "%" matches nothing here.
	if body := getBody(t, c, ts.URL+"/messages?q=%25"); !strings.Contains(body, "No messages match.") {
		t.Error(`q="%" should match nothing`)
	}
}

func TestMessagesLoadMore(t *testing.T) {
	ts, c := newServerWithRows(t, 1005) // 1006 rows
	body := getBody(t, c, ts.URL+"/messages")
	if !strings.Contains(body, "Load 500 more") || !strings.Contains(body, "show=1000") {
		t.Fatal("Load more link missing")
	}
	body = getBody(t, c, ts.URL+"/messages?show=1000")
	if strings.Count(body, `<td class="nowrap">`) != 1000 {
		t.Errorf("rows with show=1000 = %d, want 1000", strings.Count(body, `<td class="nowrap">`))
	}
	if !strings.Contains(body, "show=1500") {
		t.Error("second Load more should ask for 1500")
	}
	body = getBody(t, c, ts.URL+"/messages?show=1500")
	if strings.Contains(body, "Load 500 more") || strings.Contains(body, "Showing the newest") {
		t.Error("all 1006 rows shown: no Load more and no notice expected")
	}
	// The search is kept when loading more.
	body = getBody(t, c, ts.URL+"/messages?q=1212555")
	if !strings.Contains(body, "q=1212555") {
		t.Error("Load more link should keep the search")
	}
}

func TestMessagesNameSearchAndPhoneFormat(t *testing.T) {
	ts, c := newServerWithRows(t, 3)
	body := getBody(t, c, ts.URL+"/messages?q=montreal")
	if !strings.Contains(body, ">63317199</a>") || strings.Contains(body, ">558001</a>") {
		t.Error("name search (case-insensitive) should find only the Montreal caller")
	}
	// html/template writes "+" as "&#43;"; the browser shows "+1 (263) 382-6458".
	if !strings.Contains(body, "&#43;1 (263) 382-6458") {
		t.Error("number not shown as +1 (263) 382-6458")
	}
	// Searching the number as shown on screen finds it too.
	body = getBody(t, c, ts.URL+"/messages?q="+url.QueryEscape("+1 (263) 382-6458"))
	if !strings.Contains(body, ">63317199</a>") {
		t.Error("formatted-number search failed")
	}
}

func TestFormatPhone(t *testing.T) {
	for in, want := range map[string]string{
		"18457747771":   "+1 (845) 774-7771",
		"8457747771":    "+1 (845) 774-7771",
		"+18457747771":  "+1 (845) 774-7771",
		"202":           "202",
		"+442071234567": "+442071234567",
		"0457747771":    "0457747771",
		"":              "",
	} {
		if got := formatPhone(in); got != want {
			t.Errorf("formatPhone(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDashboardStorageBarUsesNoInlineStyle(t *testing.T) {
	var b strings.Builder
	if err := templates.ExecuteTemplate(&b, "dashboard.html", dashboardData{AudioUsed: 600 << 20, AudioCap: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	html := b.String()
	if strings.Contains(html, "style=") {
		t.Error("inline style attributes are blocked by the page's CSP (style-src 'self'); the bar would stay empty")
	}
	if !strings.Contains(html, `<progress class="meter" max="100" value="58">`) {
		t.Errorf("storage bar not rendered as <progress value=58>:\n%s", html)
	}
}
