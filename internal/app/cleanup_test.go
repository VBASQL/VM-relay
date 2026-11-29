package app

import (
	"context"
	"testing"
	"time"
)

// seedAudio places a stored copy with a controlled size, mod time and outbox
// state, bypassing the cycle so cleanup rules can be tested directly.
func (h *harness) seedAudio(id string, size int, mod time.Time, state State) {
	h.audio.mu.Lock()
	h.audio.files[id] = make([]byte, size)
	h.audio.times[id] = mod
	h.audio.mu.Unlock()
	vm := Voicemail{ExternalID: id, Mailbox: "202", State: state, DeliveredAt: mod, FirstSeenAt: mod, UpdatedAt: mod}
	_ = h.box.Add(context.Background(), vm)
}

func TestCleanupDeletesOldAndOverCapDelivered(t *testing.T) {
	cfg := baseCfg()
	cfg.AudioKeep = 7 * 24 * time.Hour
	cfg.AudioMaxBytes = 1000
	h := newHarness(t, cfg)
	now := h.clock.Now()

	h.seedAudio("old-delivered", 100, now.Add(-8*24*time.Hour), StateDelivered) // too old → delete
	h.seedAudio("recent-delivered", 900, now.Add(-1*time.Hour), StateDelivered) // keep (recent)
	h.seedAudio("bulky-delivered", 800, now.Add(-2*time.Hour), StateDelivered)  // over cap → delete oldest

	if err := h.relay.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	exists := func(id string) bool { ok, _ := h.audio.Exists(id); return ok }
	if exists("old-delivered") {
		t.Error("delivered copy older than AudioKeep should be deleted")
	}
	total, _ := h.audio.FolderBytes()
	if total > cfg.AudioMaxBytes {
		t.Errorf("folder still over cap after cleanup: %d > %d", total, cfg.AudioMaxBytes)
	}
}

func TestCleanupNeverDeletesUndelivered(t *testing.T) {
	cfg := baseCfg()
	cfg.AudioMaxBytes = 500
	h := newHarness(t, cfg)
	now := h.clock.Now()

	// Undelivered copies that alone exceed the cap must be kept, with an alert.
	h.seedAudio("new-1", 400, now.Add(-10*24*time.Hour), StateNew)
	h.seedAudio("retry-1", 400, now.Add(-10*24*time.Hour), StateRetrying)

	if err := h.relay.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	for _, id := range []string{"new-1", "retry-1"} {
		if ok, _ := h.audio.Exists(id); !ok {
			t.Errorf("undelivered copy %s was deleted; it must never be", id)
		}
	}
	if !h.alerts.Has(AlertKeyUndeliveredCap) {
		t.Error("expected an undelivered-over-cap alert")
	}
}

func TestThrottleLimitsRate(t *testing.T) {
	th := newThrottle(2)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if w := th.wait(base); w != 0 {
		t.Errorf("first send wait = %v, want 0", w)
	}
	th.record(base)
	th.record(base)
	// Window is full; the next send must wait until the oldest ages out.
	if w := th.wait(base); w <= 0 {
		t.Errorf("third send should wait, got %v", w)
	}
	// After a minute, a slot frees up.
	if w := th.wait(base.Add(time.Minute)); w != 0 {
		t.Errorf("after a minute wait = %v, want 0", w)
	}
}
