package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

func markCfg() Settings {
	cfg := baseCfg()
	cfg.MarkRead = true
	cfg.HistoryKeep = 90 * 24 * time.Hour
	return cfg
}

func TestDeliveredVoicemailIsMarkedRead(t *testing.T) {
	h := newHarness(t, markCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 1)

	if len(h.src.marked) != 1 || h.src.marked[0] != 5 {
		t.Fatalf("marked = %v, want [5] after delivery", h.src.marked)
	}
	_ = h.relay.RunCycle(context.Background(), 2)
	if len(h.src.marked) != 1 {
		t.Errorf("marked again on the next cycle: %v", h.src.marked)
	}
}

func TestOnlyDeliveredAreMarked(t *testing.T) {
	cfg := markCfg()
	cfg.Cutover = CutoverPolicy{Mode: CutoverNewOnly} // 5 present at first run: skipped
	h := newHarness(t, cfg)
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 1)

	h.addMessage(6, h.clock.Now()) // new after baseline: delivered
	h.up.script = func(v Voicemail, _ int) (Result, error) {
		return Result{HTTPStatus: 500}, apperr.New(apperr.Retryable, "up", errors.New("500"))
	}
	_ = h.relay.RunCycle(context.Background(), 2) // 6 fails: retrying
	if len(h.src.marked) != 0 {
		t.Fatalf("marked = %v; skipped and undelivered must never be marked", h.src.marked)
	}

	h.up.script = nil
	h.clock.advance(2 * time.Minute)
	_ = h.relay.RunCycle(context.Background(), 3)
	if len(h.src.marked) != 1 || h.src.marked[0] != 6 {
		t.Errorf("marked = %v, want only the delivered 6", h.src.marked)
	}
}

func TestMarkReadOffByDefault(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 1)
	if len(h.src.marked) != 0 {
		t.Errorf("marked = %v with MARK_READ_AFTER_DELIVERY off", h.src.marked)
	}
}

func TestMarkReadFailureBacksOffAndRetries(t *testing.T) {
	h := newHarness(t, markCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	h.src.markErr = apperr.New(apperr.Retryable, "fake", errors.New("connection reset"))
	_ = h.relay.RunCycle(context.Background(), 1)

	h.src.markErr = nil
	h.clock.advance(30 * time.Second)
	_ = h.relay.RunCycle(context.Background(), 2)
	if len(h.src.marked) != 0 {
		t.Fatalf("retried within the back-off: %v", h.src.marked)
	}
	h.clock.advance(10 * time.Minute)
	_ = h.relay.RunCycle(context.Background(), 3)
	if len(h.src.marked) != 1 {
		t.Errorf("marked = %v, want the pending one marked after the back-off", h.src.marked)
	}
}

func TestGoneMessageNotMarkedButRecorded(t *testing.T) {
	h := newHarness(t, markCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	h.src.markErr = apperr.New(apperr.Retryable, "fake", errors.New("down"))
	_ = h.relay.RunCycle(context.Background(), 1) // delivered, mark failed

	h.src.markErr = nil
	h.src.snap.UIDs = nil // deleted from the mailbox meanwhile
	h.clock.advance(11 * time.Minute)
	_ = h.relay.RunCycle(context.Background(), 2)
	if len(h.src.marked) != 0 {
		t.Errorf("marked %v; a message no longer in the mailbox must not be marked", h.src.marked)
	}
	if rows, _ := h.box.PendingRead(context.Background(), "avaya:hf:202:", 10); len(rows) != 0 {
		t.Errorf("still pending: %d; a gone message needs no marking", len(rows))
	}
}

func TestHistoryKeptWhileMessageStillInMailbox(t *testing.T) {
	cfg := markCfg()
	cfg.Cutover = CutoverPolicy{Mode: CutoverNewOnly}
	h := newHarness(t, cfg)
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now()) // skipped at cutover, stays in the mailbox
	h.addMessage(7, h.clock.Now()) // skipped too, but will be deleted from the mailbox
	_ = h.relay.RunCycle(context.Background(), 1)

	h.src.snap.UIDs = []uint32{5}
	h.clock.advance(100 * 24 * time.Hour) // past HISTORY_KEEP_DAYS
	_ = h.relay.RunCycle(context.Background(), 2)

	id5 := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	id7 := ExternalID(SourceAvaya, "hf", "202", 100, 7)
	if _, ok, _ := h.box.Get(context.Background(), id5); !ok {
		t.Fatal("history of a message still in the mailbox was purged: it would be re-sent")
	}
	if _, ok, _ := h.box.Get(context.Background(), id7); ok {
		t.Error("history of a message that left the mailbox should be purged once old")
	}
	if h.up.callCount() != 0 {
		t.Errorf("upload calls = %d; a skipped message must never be sent", h.up.callCount())
	}
}

func TestHistoryKeptWhenMailboxDidNotAnswer(t *testing.T) {
	h := newHarness(t, markCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 1) // delivered

	h.src.snapErr = apperr.New(apperr.Retryable, "fake", errors.New("down"))
	h.clock.advance(100 * 24 * time.Hour)
	_ = h.relay.RunCycle(context.Background(), 2)
	if _, ok, _ := h.box.Get(context.Background(), ExternalID(SourceAvaya, "hf", "202", 100, 5)); !ok {
		t.Error("history purged while the mailbox could not be checked")
	}
}

func TestSourcePrefix(t *testing.T) {
	for id, want := range map[string]string{
		"avaya:hf-main:200:1700000000:42":             "avaya:hf-main:200:",
		"porta:hf-main:softswitch-managed:0:63317199": "porta:hf-main:softswitch-managed:",
	} {
		if got, ok := sourcePrefix(id); !ok || got != want {
			t.Errorf("sourcePrefix(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
	if _, ok := sourcePrefix("garbage"); ok {
		t.Error("sourcePrefix accepted an id without fields")
	}
}
