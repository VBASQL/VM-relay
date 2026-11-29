package logx

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Line is one captured log record for the UI Logs page.
type Line struct {
	Time    time.Time
	Level   string
	Message string
	Attrs   string // "key=value key=value", already redacted
}

// ringCore is the shared, mutable store. Child loggers created with WithAttrs
// must all write into the same store, so it lives behind a pointer and the
// handler wrappers only copy their own pre-attached attributes.
type ringCore struct {
	mu   sync.Mutex
	buf  []Line
	size int
	next int
	full bool
}

func (c *ringCore) add(line Line) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf[c.next] = line
	c.next = (c.next + 1) % c.size
	if c.next == 0 {
		c.full = true
	}
}

func (c *ringCore) lines() []Line {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.full {
		out := make([]Line, c.next)
		copy(out, c.buf[:c.next])
		return out
	}
	out := make([]Line, 0, c.size)
	out = append(out, c.buf[c.next:]...)
	out = append(out, c.buf[:c.next]...)
	return out
}

// Ring is a slog.Handler that keeps the most recent N lines in memory for the UI.
// The same redacted records that go to the file land here too.
type Ring struct {
	core  *ringCore
	level slog.Leveler
	attrs []slog.Attr
}

// NewRing returns a Ring holding up to size lines at or above level.
func NewRing(size int, level slog.Leveler) *Ring {
	if size < 1 {
		size = 1
	}
	return &Ring{core: &ringCore{buf: make([]Line, size), size: size}, level: level}
}

// Enabled reports whether a level is captured.
func (r *Ring) Enabled(_ context.Context, l slog.Level) bool { return l >= r.level.Level() }

// Handle stores one redacted record.
func (r *Ring) Handle(_ context.Context, rec slog.Record) error {
	var sb strings.Builder
	writeAttr := func(a slog.Attr) {
		a = replaceAttr(nil, a)
		if a.Equal(slog.Attr{}) {
			return
		}
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		fmt.Fprintf(&sb, "%s=%v", a.Key, a.Value.Any())
	}
	for _, a := range r.attrs {
		writeAttr(a)
	}
	rec.Attrs(func(a slog.Attr) bool { writeAttr(a); return true })

	r.core.add(Line{Time: rec.Time, Level: rec.Level.String(), Message: rec.Message, Attrs: sb.String()})
	return nil
}

// WithAttrs returns a handler that prepends attrs to every line, sharing the
// same underlying store.
func (r *Ring) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &Ring{
		core:  r.core,
		level: r.level,
		attrs: append(append([]slog.Attr(nil), r.attrs...), attrs...),
	}
}

// WithGroup shares the store unchanged; the Ring flattens attributes.
func (r *Ring) WithGroup(string) slog.Handler { return r }

// Lines returns the captured lines, oldest first.
func (r *Ring) Lines() []Line { return r.core.lines() }
