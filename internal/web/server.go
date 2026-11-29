package web

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/config"
	"github.com/vbasql/vm-relay/internal/logx"
	"github.com/vbasql/vm-relay/internal/outbox"
)

// Store is the read surface the UI needs from the outbox.
type Store interface {
	List(ctx context.Context, f outbox.Filter) ([]app.Voicemail, error)
	Get(ctx context.Context, id string) (app.Voicemail, bool, error)
	Attempts(ctx context.Context, id string) ([]app.Attempt, error)
	CountsSince(ctx context.Context, since time.Time) (map[app.State]int, error)
	LastSuccess(ctx context.Context) (time.Time, bool, error)
	Meta(ctx context.Context, key string) (string, bool, error)
}

// AudioLoader loads a stored WAV for playback/download and reports folder size.
type AudioLoader interface {
	Load(id string) ([]byte, error)
	FolderBytes() (int64, error)
}

// Disk reports free space for the dashboard.
type Disk interface {
	FreeBytes(path string) (int64, error)
}

// Trigger lets the UI request a cycle now.
type Trigger interface{ TriggerNow() }

// Tester runs the connectivity checks behind the Settings buttons. It may be nil,
// in which case the buttons are disabled.
type Tester interface {
	TestAvaya(ctx context.Context) error
	TestAPI(ctx context.Context) error
}

// Server is the UI HTTP server.
type Server struct {
	cfg     *config.Config
	store   Store
	audio   AudioLoader
	disk    Disk
	ctrl    app.Control
	trigger Trigger
	alerts  *app.AlertSet
	ring    *logx.Ring
	tester  Tester
	log     *slog.Logger

	mux      *http.ServeMux
	sessions *sessionStore
}

// New builds the server and its routes.
func New(cfg *config.Config, store Store, audio AudioLoader, disk Disk, ctrl app.Control,
	trigger Trigger, alerts *app.AlertSet, ring *logx.Ring, tester Tester, log *slog.Logger) *Server {
	s := &Server{
		cfg: cfg, store: store, audio: audio, disk: disk, ctrl: ctrl, trigger: trigger,
		alerts: alerts, ring: ring, tester: tester, log: log,
		sessions: newSessionStore(),
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	mux := http.NewServeMux()

	// Public (no session required).
	mux.HandleFunc("GET /login", s.handleLoginForm)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /static/style.css", s.handleCSS)

	// Protected.
	mux.HandleFunc("POST /logout", s.require(s.handleLogout))
	mux.HandleFunc("GET /{$}", s.require(s.handleDashboard))
	mux.HandleFunc("GET /messages", s.require(s.handleMessages))
	mux.HandleFunc("GET /messages/{id}", s.require(s.handleMessageDetail))
	mux.HandleFunc("GET /messages/{id}/audio", s.require(s.handleAudio))
	mux.HandleFunc("POST /messages/{id}/resend", s.require(s.handleResend))
	mux.HandleFunc("POST /messages/{id}/skip", s.require(s.handleSkip))
	mux.HandleFunc("GET /api/status", s.require(s.handleAPIStatus))
	mux.HandleFunc("GET /logs", s.require(s.handleLogs))
	mux.HandleFunc("GET /logs/download", s.require(s.handleLogDownload))
	mux.HandleFunc("GET /settings", s.require(s.handleSettings))
	mux.HandleFunc("POST /settings/test-avaya", s.require(s.handleTestAvaya))
	mux.HandleFunc("POST /settings/test-api", s.require(s.handleTestAPI))
	mux.HandleFunc("POST /control/pause", s.require(s.handlePause))
	mux.HandleFunc("POST /control/resume", s.require(s.handleResume))
	mux.HandleFunc("POST /control/run-now", s.require(s.handleRunNow))
	mux.HandleFunc("POST /control/ack-mailbox", s.require(s.handleAckMailbox))

	s.mux = mux
}

// Handler returns the HTTP handler (exposed for tests).
func (s *Server) Handler() http.Handler { return s.securityHeaders(s.mux) }

// Serve runs the UI server until ctx is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.cfg.UI.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := net.Listen("tcp", s.cfg.UI.Listen)
	if err != nil {
		return fmt.Errorf("web: listen %s: %w", s.cfg.UI.Listen, err)
	}
	s.log.Info("ui listening", "addr", s.cfg.UI.Listen)

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("web: serve: %w", err)
	}
	return nil
}

// securityHeaders sets conservative headers on every response. The UI loads only
// its own inline resources, so a tight CSP is safe and blocks any injected script.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy",
			"default-src 'none'; style-src 'self'; media-src 'self'; form-action 'self'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}
