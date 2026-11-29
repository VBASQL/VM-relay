package logx

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestRedactAttrMasksSecrets(t *testing.T) {
	for _, key := range []string{"token", "password", "code", "authorization", "Token"} {
		got := RedactAttr(slog.String(key, "super-secret"))
		if got.Value.String() != redacted {
			t.Errorf("%s not redacted: %q", key, got.Value.String())
		}
	}
}

func TestRedactAttrMasksCallerNumber(t *testing.T) {
	got := RedactAttr(slog.String("caller_number", "8455350244"))
	if got.Value.String() != "***0244" {
		t.Errorf("caller_number = %q, want ***0244", got.Value.String())
	}
	if MaskNumber("") != "(none)" {
		t.Errorf("empty number should mask to (none)")
	}
}

func TestRingCapturesAndRedacts(t *testing.T) {
	ring := NewRing(10, slog.LevelDebug)
	logger := slog.New(ring)
	logger.Info("delivery", "token", "abc123", "caller_number", "18005551234")

	lines := ring.Lines()
	if len(lines) != 1 {
		t.Fatalf("captured %d lines, want 1", len(lines))
	}
	attrs := lines[0].Attrs
	if strings.Contains(attrs, "abc123") {
		t.Errorf("token leaked into ring: %q", attrs)
	}
	if !strings.Contains(attrs, "***1234") {
		t.Errorf("caller_number not masked in ring: %q", attrs)
	}
}

func TestRingRingBufferWraps(t *testing.T) {
	ring := NewRing(3, slog.LevelDebug)
	h := slog.Handler(ring)
	for i := 0; i < 5; i++ {
		rec := slog.NewRecord(time.Now(), slog.LevelInfo, "msg", 0)
		rec.AddAttrs(slog.Int("i", i))
		_ = h.Handle(context.Background(), rec)
	}
	lines := ring.Lines()
	if len(lines) != 3 {
		t.Fatalf("ring kept %d, want 3", len(lines))
	}
	// Oldest kept should be i=2.
	if !strings.Contains(lines[0].Attrs, "i=2") {
		t.Errorf("oldest line = %q, want i=2", lines[0].Attrs)
	}
}
