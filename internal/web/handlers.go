package web

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/logx"
	"github.com/vbasql/vm-relay/internal/outbox"
)

// clientIP returns the source address for the action log.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) paused() bool {
	p, _ := s.ctrl.Paused(context.Background())
	return p
}

// startOfDay returns midnight local time for t, for "today" counts.
func startOfDay(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// stateCounts converts a State-keyed count map to string keys so templates can
// index it with plain string literals ({{index .Today "new"}}).
func stateCounts(in map[app.State]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[string(k)] = v
	}
	return out
}

// parseMillis reads a Unix-milliseconds string stored in meta.
func parseMillis(v string) time.Time {
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// --- Login ---

func (s *Server) handleLoginForm(w http.ResponseWriter, _ *http.Request) {
	s.render(w, "login.html", map[string]any{"Title": "Sign in", "Version": s.cfg.UI.Version})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if !s.checkPassword(r.PostFormValue("password")) {
		s.log.Warn("ui login failed", "source_ip", clientIP(r))
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, "login.html", map[string]any{
			"Title": "Sign in", "Version": s.cfg.UI.Version, "Error": "Incorrect password.",
		})
		return
	}
	setSessionCookie(w, s.sessions.create())
	s.log.Info("ui login ok", "source_ip", clientIP(r))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.remove(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// --- Dashboard ---

type dashboardData struct {
	pageBase
	ServiceOK      bool
	SendEnabled    bool
	LastCycle      time.Time
	LastAvayaLogin time.Time
	LastSuccess    time.Time
	Today          map[string]int
	Week           map[string]int
	AudioUsed      int64
	AudioCap       int64
	DiskFree       int64
	DiskMin        int64
	Mailbox        string
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	todayCounts, _ := s.store.CountsSince(ctx, startOfDay(time.Now()))
	weekCounts, _ := s.store.CountsSince(ctx, time.Now().Add(-7*24*time.Hour))
	last, _, _ := s.store.LastSuccess(ctx)
	audioUsed, _ := s.audio.FolderBytes()
	diskFree, _ := s.disk.FreeBytes(s.cfg.DataDir)

	d := dashboardData{
		pageBase:       s.base("Dashboard", "dashboard", s.paused()),
		ServiceOK:      true,
		SendEnabled:    s.cfg.SendEnabled,
		LastCycle:      s.metaTime(ctx, app.MetaLastCycleOK),
		LastAvayaLogin: s.metaTime(ctx, app.MetaLastAvayaLogin),
		LastSuccess:    last,
		Today:          stateCounts(todayCounts),
		Week:           stateCounts(weekCounts),
		AudioUsed:      audioUsed,
		AudioCap:       s.cfg.AudioMaxBytes,
		DiskFree:       diskFree,
		DiskMin:        s.cfg.DiskMinFreeGB * 1024 * 1024 * 1024,
		Mailbox:        s.cfg.MailboxLabel,
	}
	s.render(w, "dashboard.html", d)
}

// --- Messages ---

type messagesData struct {
	pageBase
	Messages    []app.Voicemail
	State       string
	Number      string // kept for links from older versions (?number=)
	Search      string
	States      []app.State
	Truncated   bool // more rows matched than are shown
	Limit       int  // rows shown at most this time
	Step        int  // rows Load more adds
	LoadMoreURL string
	CanLoadMore bool // false at MaxListLimit: then only narrowing helps
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	show := outbox.DefaultListLimit
	if n, err := strconv.Atoi(q.Get("show")); err == nil && n > show {
		show = min(n, outbox.MaxListLimit)
	}
	f := outbox.Filter{
		Number: strings.TrimSpace(q.Get("number")),
		Search: strings.TrimSpace(q.Get("q")),
		// One more than shown, to tell the operator when the list is cut off.
		Limit: show + 1,
	}
	if st := app.State(q.Get("state")); st.Valid() {
		f.State = st
	}
	msgs, err := s.store.List(r.Context(), f)
	if err != nil {
		s.fail(w, "list messages", err)
		return
	}
	truncated := len(msgs) > show
	if truncated {
		msgs = msgs[:show]
	}
	more := url.Values{}
	for _, k := range []string{"q", "state", "number"} {
		if v := q.Get(k); v != "" {
			more.Set(k, v)
		}
	}
	more.Set("show", strconv.Itoa(min(show+outbox.DefaultListLimit, outbox.MaxListLimit)))
	s.render(w, "messages.html", messagesData{
		pageBase: s.base("Messages", "messages", s.paused()),
		Messages: msgs, State: q.Get("state"), Number: f.Number, Search: f.Search,
		States:    []app.State{app.StateNew, app.StateDelivered, app.StateRetrying, app.StateFailed, app.StateSkipped},
		Truncated: truncated, Limit: show, Step: outbox.DefaultListLimit,
		LoadMoreURL: "/messages?" + more.Encode(),
		CanLoadMore: truncated && show < outbox.MaxListLimit,
	})
}

type detailData struct {
	pageBase
	M        app.Voicemail
	Attempts []app.Attempt
}

func (s *Server) handleMessageDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, ok, err := s.store.Get(r.Context(), id)
	if err != nil {
		s.fail(w, "get message", err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	attempts, _ := s.store.Attempts(r.Context(), id)
	s.render(w, "detail.html", detailData{
		pageBase: s.base("Message", "messages", s.paused()),
		M:        m, Attempts: attempts,
	})
}

func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	wav, err := s.audio.Load(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Content-Disposition", "inline; filename=\"voicemail.wav\"")
	http.ServeContent(w, r, "voicemail.wav", time.Time{}, bytes.NewReader(wav))
}

func (s *Server) handleResend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.ctrl.Resend(r.Context(), id, clientIP(r)); err != nil {
		s.fail(w, "resend", err)
		return
	}
	http.Redirect(w, r, "/messages/"+id, http.StatusSeeOther)
}

func (s *Server) handleSkip(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.ctrl.MarkSkipped(r.Context(), id, clientIP(r)); err != nil {
		s.fail(w, "mark skipped", err)
		return
	}
	http.Redirect(w, r, "/messages/"+id, http.StatusSeeOther)
}

// --- Logs ---

type logsData struct {
	pageBase
	Lines []logx.Line
	Level string
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	level := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("level")))
	all := s.ring.Lines()
	// Newest first, optionally filtered by minimum level name.
	var out []logx.Line
	for i := len(all) - 1; i >= 0; i-- {
		if level == "" || strings.EqualFold(all[i].Level, level) {
			out = append(out, all[i])
		}
	}
	s.render(w, "logs.html", logsData{
		pageBase: s.base("Logs", "logs", s.paused()), Lines: out, Level: level,
	})
}

func (s *Server) handleLogDownload(w http.ResponseWriter, _ *http.Request) {
	lines := s.ring.Lines()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"vm-relay-recent.log\"")
	for _, ln := range lines {
		_, _ = w.Write([]byte(ln.Time.Format(time.RFC3339) + " " + ln.Level + " " + ln.Message + " " + ln.Attrs + "\n"))
	}
}

// --- Settings ---

type settingsData struct {
	pageBase
	Settings   []settingRow
	HasTester  bool
	TestResult string
	TestOK     bool
}

type settingRow struct {
	Key, Value string
	Secret     bool
}

func (s *Server) handleSettings(w http.ResponseWriter, _ *http.Request) {
	s.renderSettings(w, "", false)
}

func (s *Server) renderSettings(w http.ResponseWriter, testResult string, testOK bool) {
	rows := make([]settingRow, 0)
	for _, r := range s.cfg.Redacted() {
		rows = append(rows, settingRow{Key: r.Key, Value: r.Value, Secret: r.Secret})
	}
	s.render(w, "settings.html", settingsData{
		pageBase:   s.base("Settings", "settings", s.paused()),
		Settings:   rows,
		HasTester:  s.tester != nil,
		TestResult: testResult,
		TestOK:     testOK,
	})
}

func (s *Server) handleTestAvaya(w http.ResponseWriter, r *http.Request) {
	if s.tester == nil {
		s.renderSettings(w, "Testing is unavailable.", false)
		return
	}
	if err := s.tester.TestAvaya(r.Context()); err != nil {
		s.renderSettings(w, "Avaya test failed: "+err.Error(), false)
		return
	}
	s.renderSettings(w, "Avaya login OK.", true)
}

func (s *Server) handleTestAPI(w http.ResponseWriter, r *http.Request) {
	if s.tester == nil {
		s.renderSettings(w, "Testing is unavailable.", false)
		return
	}
	if err := s.tester.TestAPI(r.Context()); err != nil {
		s.renderSettings(w, "API test failed: "+err.Error(), false)
		return
	}
	s.renderSettings(w, "API reachable (nothing was sent).", true)
}

// --- Control actions ---

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	if err := s.ctrl.Pause(r.Context(), clientIP(r)); err != nil {
		s.fail(w, "pause", err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	if err := s.ctrl.Resume(r.Context(), clientIP(r)); err != nil {
		s.fail(w, "resume", err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleRunNow(w http.ResponseWriter, r *http.Request) {
	s.trigger.TriggerNow()
	s.log.Info("ui run-now", "source_ip", clientIP(r))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleAckMailbox(w http.ResponseWriter, r *http.Request) {
	if err := s.ctrl.AcknowledgeMailboxChange(r.Context(), clientIP(r)); err != nil {
		s.fail(w, "acknowledge mailbox change", err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- helpers ---

func (s *Server) handleCSS(w http.ResponseWriter, r *http.Request) {
	b, err := assets.ReadFile("static/style.css")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "max-age=3600")
	http.ServeContent(w, r, "style.css", time.Time{}, bytes.NewReader(b))
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	s.log.Error("ui action failed", "what", what, "err", err.Error())
	http.Error(w, what+": "+err.Error(), http.StatusInternalServerError)
}

func (s *Server) metaTime(ctx context.Context, key string) time.Time {
	v, ok, err := s.store.Meta(ctx, key)
	if err != nil || !ok {
		return time.Time{}
	}
	return parseMillis(v)
}
