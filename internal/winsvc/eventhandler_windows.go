//go:build windows

package winsvc

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"golang.org/x/sys/windows/svc/eventlog"

	"github.com/vbasql/vm-relay/internal/logx"
)

// eventHandler is a slog.Handler that writes warnings and errors to the Windows
// event log. INFO and DEBUG are dropped here (they go to the file and console);
// the event log is kept to "one entry per problem" (02-Build-Guide.md §Logging).
type eventHandler struct {
	elog  *eventlog.Log
	level slog.Leveler
	attrs []slog.Attr
}

// eventID is a fixed identifier; vm-relay does not use a message catalogue, so
// the full text is in the message body.
const eventID = 1

func (h *eventHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn && l >= h.level.Level()
}

func (h *eventHandler) Handle(_ context.Context, rec slog.Record) error {
	var sb strings.Builder
	sb.WriteString(rec.Message)
	write := func(a slog.Attr) {
		a = logx.RedactAttr(a) // mask caller numbers / any secret before it reaches the event log
		fmt.Fprintf(&sb, " %s=%v", a.Key, a.Value.Any())
	}
	for _, a := range h.attrs {
		write(a)
	}
	rec.Attrs(func(a slog.Attr) bool { write(a); return true })

	msg := sb.String()
	if rec.Level >= slog.LevelError {
		return h.elog.Error(eventID, msg)
	}
	return h.elog.Warning(eventID, msg)
}

func (h *eventHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &eventHandler{
		elog:  h.elog,
		level: h.level,
		attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...),
	}
}

func (h *eventHandler) WithGroup(string) slog.Handler { return h }
