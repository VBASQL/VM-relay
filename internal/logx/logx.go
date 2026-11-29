package logx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/vbasql/vm-relay/internal/config"
	lumberjack "gopkg.in/natefinch/lumberjack.v2"
)

// Logger bundles the slog.Logger with the pieces the rest of the program needs:
// the Ring for the UI Logs page and a Closer to flush the file on shutdown.
type Logger struct {
	*slog.Logger
	Ring  *Ring
	close io.Closer
}

// Close flushes and closes the log file.
func (l *Logger) Close() error {
	if l.close == nil {
		return nil
	}
	if err := l.close.Close(); err != nil {
		return fmt.Errorf("logx: close log file: %w", err)
	}
	return nil
}

// LogFile returns the path of the rotating JSON log, for the UI download link.
func LogFile(dir string) string { return filepath.Join(dir, "vm-relay.log") }

// New builds the logger from configuration. extra handlers (e.g. the Windows
// event log) are fanned out alongside the file, console and ring. version is
// attached to every line.
//
// Why a fanout rather than one handler: file wants JSON at the full level,
// console wants text, the event log wants only warnings and errors, and the ring
// wants everything for the UI. One Record, several destinations, one redaction
// pass each.
func New(cfg config.Log, version string, extra ...slog.Handler) (*Logger, error) {
	level := parseLevel(cfg.Level)

	if err := os.MkdirAll(cfg.Dir, 0o750); err != nil {
		return nil, fmt.Errorf("logx: create log dir %s: %w", cfg.Dir, err)
	}
	file := &lumberjack.Logger{
		Filename: LogFile(cfg.Dir),
		MaxSize:  10, // MB, then rotate (02-Build-Guide.md §Logging)
		MaxAge:   30, // days
		Compress: true,
	}

	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: replaceAttr}
	handlers := []slog.Handler{slog.NewJSONHandler(file, opts)}

	if cfg.Console {
		// Readable text to stderr during run --once and check.
		handlers = append(handlers, slog.NewTextHandler(os.Stderr, opts))
	}

	ring := NewRing(1000, level)
	handlers = append(handlers, ring)
	handlers = append(handlers, extra...)

	logger := slog.New(&fanout{handlers: handlers}).With("version", version)
	return &Logger{Logger: logger, Ring: ring, close: file}, nil
}

func parseLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// fanout sends each record to every sub-handler that accepts its level.
type fanout struct{ handlers []slog.Handler }

// Enabled reports whether any sub-handler accepts the level.
func (f *fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f.handlers {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

// Handle delivers the record to every sub-handler that accepts its level.
func (f *fanout) Handle(ctx context.Context, rec slog.Record) error {
	var firstErr error
	for _, h := range f.handlers {
		if !h.Enabled(ctx, rec.Level) {
			continue
		}
		// One failing sink must not stop the others; keep the first error so the
		// caller can notice, but deliver everywhere we can.
		if err := h.Handle(ctx, rec.Clone()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// WithAttrs returns a fanout whose sub-handlers all carry the extra attributes.
func (f *fanout) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Handler, len(f.handlers))
	for i, h := range f.handlers {
		out[i] = h.WithAttrs(attrs)
	}
	return &fanout{handlers: out}
}

// WithGroup returns a fanout whose sub-handlers all open the named group.
func (f *fanout) WithGroup(name string) slog.Handler {
	out := make([]slog.Handler, len(f.handlers))
	for i, h := range f.handlers {
		out[i] = h.WithGroup(name)
	}
	return &fanout{handlers: out}
}
