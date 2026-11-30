package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

type harness struct {
	src    *fakeSource
	box    *fakeOutbox
	up     *fakeUploader
	audio  *fakeAudio
	clock  *fakeClock
	alerts *AlertSet
	relay  *Relay
}

func newHarness(t *testing.T, cfg Settings) *harness {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	box := newFakeOutbox()
	up := &fakeUploader{}
	audio := newFakeAudio()
	src := &fakeSource{messages: map[uint32]RawMessage{}}
	alerts := NewAlertSet(clock, nil)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := NewRelay([]Source{{Kind: SourceAvaya, Label: "202", Mail: src}}, box, up, audio, fakeDisk{free: 100 << 30}, clock, alerts, log, cfg, t.TempDir())
	r.sleep = func(context.Context, time.Duration) error { return nil } // no real delays
	return &harness{src: src, box: box, up: up, audio: audio, clock: clock, alerts: alerts, relay: r}
}

func baseCfg() Settings {
	return Settings{
		SiteName: "hf", MaxSendsPerMin: 10, SendEnabled: true,
		Cutover: CutoverPolicy{Mode: CutoverAll}, RetryGiveUp: 24 * time.Hour,
		AudioKeep: 7 * 24 * time.Hour, AudioMaxBytes: 1 << 30,
		HistoryKeep: 90 * 24 * time.Hour, DiskMinFreeBytes: 5 << 30, AlertNoSuccess: 15 * time.Minute,
	}
}

func (h *harness) addMessage(uid uint32, received time.Time) {
	h.src.snap.UIDs = append(h.src.snap.UIDs, uid)
	h.src.messages[uid] = RawMessage{UID: uid, ReceivedAt: received, CallerNumber: "8455550000", WAV: []byte("RIFFwav")}
}

func TestCycleFindSendDeliver(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())

	if err := h.relay.RunCycle(context.Background(), 1); err != nil {
		t.Fatalf("RunCycle: %v", err)
	}
	id := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	vm, ok, _ := h.box.Get(context.Background(), id)
	if !ok || vm.State != StateDelivered {
		t.Fatalf("state = %s (ok=%v), want delivered", vm.State, ok)
	}
	if h.up.callCount() != 1 {
		t.Errorf("upload calls = %d, want 1", h.up.callCount())
	}
}

func TestCycleRetryThenDeliverSameID(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	fail := true
	h.up.script = func(_ Voicemail, _ int) (Result, error) {
		if fail {
			return Result{HTTPStatus: 500}, apperr.New(apperr.Retryable, "up", context.DeadlineExceeded)
		}
		return Result{HTTPStatus: 200}, nil
	}

	// Cycle 1: upload fails → retrying.
	_ = h.relay.RunCycle(context.Background(), 1)
	id := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	if vm, _, _ := h.box.Get(context.Background(), id); vm.State != StateRetrying {
		t.Fatalf("after fail, state = %s, want retrying", vm.State)
	}

	// Move past the retry delay and let it succeed.
	fail = false
	h.clock.advance(2 * time.Minute)
	_ = h.relay.RunCycle(context.Background(), 2)
	vm, _, _ := h.box.Get(context.Background(), id)
	if vm.State != StateDelivered {
		t.Fatalf("after retry, state = %s, want delivered", vm.State)
	}
	if vm.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", vm.Attempts)
	}
	// The same external_id must be reused on every attempt.
	for _, seen := range h.up.seen {
		if seen != id {
			t.Errorf("upload used external_id %q, want %q", seen, id)
		}
	}
}

func TestCycleGivesUpAfterDeadline(t *testing.T) {
	cfg := baseCfg()
	cfg.RetryGiveUp = 30 * time.Minute
	h := newHarness(t, cfg)
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	h.up.script = func(_ Voicemail, _ int) (Result, error) {
		return Result{HTTPStatus: 500}, apperr.New(apperr.Retryable, "up", context.DeadlineExceeded)
	}

	_ = h.relay.RunCycle(context.Background(), 1) // retrying
	h.clock.advance(31 * time.Minute)
	// Make it due again and run.
	id := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	if vm, _, _ := h.box.Get(context.Background(), id); vm.State == StateRetrying {
		// Force next_retry into the past so Due picks it up.
		_ = h.box.RecordAttempt(context.Background(), id, Attempt{At: h.clock.Now(), NewState: StateRetrying, NextRetry: h.clock.Now().Add(-time.Minute)})
	}
	_ = h.relay.RunCycle(context.Background(), 2)
	vm, _, _ := h.box.Get(context.Background(), id)
	if vm.State != StateFailed {
		t.Errorf("state = %s, want failed after give-up deadline", vm.State)
	}
}

func TestCycleAuthPausesSending(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	h.up.script = func(_ Voicemail, _ int) (Result, error) {
		return Result{HTTPStatus: 401}, apperr.New(apperr.Auth, "up", context.Canceled)
	}
	_ = h.relay.RunCycle(context.Background(), 1)

	if !h.alerts.Has(AlertKeyAuth) {
		t.Error("expected an auth alert")
	}
	if paused, _ := h.relay.Paused(context.Background()); !paused {
		t.Error("expected sending to be paused after an auth failure")
	}
	// A second cycle must not attempt another upload while paused.
	before := h.up.callCount()
	_ = h.relay.RunCycle(context.Background(), 2)
	if h.up.callCount() != before {
		t.Errorf("uploaded while paused: calls went %d -> %d", before, h.up.callCount())
	}
}

// After the token is fixed, Resume alone must deliver the messages that failed
// on 401, with no Resend, and must leave other failures alone.
func TestResumeRequeuesAuthFailures(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now()) // will get 422: bad data, stays failed
	h.addMessage(6, h.clock.Now()) // will get 401: token, requeued on Resume
	badToken := true
	h.up.script = func(v Voicemail, _ int) (Result, error) {
		if v.UID == 5 {
			return Result{HTTPStatus: 422}, apperr.New(apperr.Permanent, "up", context.Canceled)
		}
		if badToken {
			return Result{HTTPStatus: 401}, apperr.New(apperr.Auth, "up", context.Canceled)
		}
		return Result{HTTPStatus: 201}, nil
	}
	_ = h.relay.RunCycle(context.Background(), 1)
	id5, id6 := ExternalID(SourceAvaya, "hf", "202", 100, 5), ExternalID(SourceAvaya, "hf", "202", 100, 6)
	if vm, _, _ := h.box.Get(context.Background(), id6); vm.State != StateFailed {
		t.Fatalf("uid 6 state = %s, want failed after 401", vm.State)
	}

	badToken = false
	if err := h.relay.Resume(context.Background(), "127.0.0.1"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	_ = h.relay.RunCycle(context.Background(), 2)

	if vm, _, _ := h.box.Get(context.Background(), id6); vm.State != StateDelivered {
		t.Errorf("uid 6 state = %s, want delivered after Resume with no Resend", vm.State)
	}
	if vm, _, _ := h.box.Get(context.Background(), id5); vm.State != StateFailed {
		t.Errorf("uid 5 state = %s, want still failed (422 is not a token problem)", vm.State)
	}
}

func TestCyclePermanentFails(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	h.up.script = func(_ Voicemail, _ int) (Result, error) {
		return Result{HTTPStatus: 422}, apperr.New(apperr.Permanent, "up", context.Canceled)
	}
	_ = h.relay.RunCycle(context.Background(), 1)
	id := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	if vm, _, _ := h.box.Get(context.Background(), id); vm.State != StateFailed {
		t.Errorf("state = %s, want failed for a permanent error", vm.State)
	}
}

func TestCutoverNewOnlySkipsExisting(t *testing.T) {
	cfg := baseCfg()
	cfg.Cutover = CutoverPolicy{Mode: CutoverNewOnly}
	h := newHarness(t, cfg)
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())

	_ = h.relay.RunCycle(context.Background(), 1)
	id := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	if vm, _, _ := h.box.Get(context.Background(), id); vm.State != StateSkipped {
		t.Errorf("state = %s, want skipped at cutover", vm.State)
	}
	if h.up.callCount() != 0 {
		t.Errorf("skipped message should not be uploaded; calls = %d", h.up.callCount())
	}
}

func TestUIDValidityChangePauses(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 1) // establishes baseline 100, delivers

	// The mailbox is rebuilt: UIDVALIDITY changes.
	h.src.snap.UIDValidity = 200
	_ = h.relay.RunCycle(context.Background(), 2)

	if !h.alerts.Has(AlertKeyUIDValidity) {
		t.Error("expected a UIDVALIDITY integrity alert")
	}
	callsBefore := h.up.callCount()
	_ = h.relay.RunCycle(context.Background(), 3)
	if h.up.callCount() != callsBefore {
		t.Error("sending should be paused after a UIDVALIDITY change")
	}
}

func TestCrashMidCycleNoDuplicate(t *testing.T) {
	// Cycle 1 runs as a dry run (SEND_ENABLED=false): the message is harvested and
	// saved but not sent. A restart (new Relay, same outbox/audio) with sending on
	// must deliver exactly once, not re-harvest a duplicate.
	cfg := baseCfg()
	cfg.SendEnabled = false
	h := newHarness(t, cfg)
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 1)

	id := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	if vm, ok, _ := h.box.Get(context.Background(), id); !ok || vm.State != StateNew {
		t.Fatalf("after dry run, state = %s ok=%v, want new", vm.State, ok)
	}

	// "Restart" with the same outbox and audio, now sending.
	cfg.SendEnabled = true
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r2 := NewRelay([]Source{{Kind: SourceAvaya, Label: "202", Mail: h.src}}, h.box, h.up, h.audio, fakeDisk{free: 100 << 30}, h.clock, h.alerts, log, cfg, t.TempDir())
	r2.sleep = func(context.Context, time.Duration) error { return nil }
	_ = r2.RunCycle(context.Background(), 2)

	if h.up.callCount() != 1 {
		t.Errorf("upload calls = %d, want exactly 1 (no duplicate across restart)", h.up.callCount())
	}
	if vm, _, _ := h.box.Get(context.Background(), id); vm.State != StateDelivered {
		t.Errorf("state = %s, want delivered after restart", vm.State)
	}
}
