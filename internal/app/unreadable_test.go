package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// failingSource makes Fetch of one uid fail permanently until ok is set.
type failingSource struct {
	*fakeSource
	bad   uint32
	ok    bool
	calls int
}

func (f *failingSource) Fetch(ctx context.Context, uid uint32) (RawMessage, error) {
	if uid == f.bad {
		f.calls++
		if !f.ok {
			return RawMessage{}, apperr.New(apperr.Permanent, "fake.Fetch", errors.New("no audio attachment"))
		}
	}
	return f.fakeSource.Fetch(ctx, uid)
}

func TestPermanentHarvestFailureRetriedHourlyNotEveryCycle(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(7, h.clock.Now())
	src := &failingSource{fakeSource: h.src, bad: 7}
	h.relay.sources[0].Mail = src

	_ = h.relay.RunCycle(context.Background(), 1)
	if src.calls != 1 || !h.alerts.Has(AlertKeyUnreadable) {
		t.Fatalf("calls=%d alert=%v, want one try and the unreadable banner", src.calls, h.alerts.Has(AlertKeyUnreadable))
	}

	// Next cycles within the hour: not tried again.
	h.clock.advance(30 * time.Second)
	_ = h.relay.RunCycle(context.Background(), 2)
	h.clock.advance(30 * time.Minute)
	_ = h.relay.RunCycle(context.Background(), 3)
	if src.calls != 1 {
		t.Errorf("calls = %d within the hour, want 1", src.calls)
	}

	// After an hour it is tried again; now it reads fine and is delivered.
	src.ok = true
	h.clock.advance(31 * time.Minute)
	_ = h.relay.RunCycle(context.Background(), 4)
	if src.calls != 2 {
		t.Errorf("calls = %d after an hour, want 2", src.calls)
	}
	if vm, ok, _ := h.box.Get(context.Background(), ExternalID(SourceAvaya, "hf", "202", 100, 7)); !ok || vm.State != StateDelivered {
		t.Errorf("state = %s ok=%v, want delivered once readable", vm.State, ok)
	}
	if h.alerts.Has(AlertKeyUnreadable) {
		t.Error("banner should clear once nothing is unreadable")
	}
}

func TestUnreadableForgottenWhenMessageLeavesMailbox(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(7, h.clock.Now())
	h.relay.sources[0].Mail = &failingSource{fakeSource: h.src, bad: 7}

	_ = h.relay.RunCycle(context.Background(), 1)
	h.src.snap.UIDs = nil // someone deleted it on the server
	_ = h.relay.RunCycle(context.Background(), 2)
	if h.alerts.Has(AlertKeyUnreadable) {
		t.Error("banner should clear when the unreadable message is gone")
	}
}

func TestTransientHarvestFailureStillRetriedNextCycle(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(7, h.clock.Now())
	h.src.fetchErr = apperr.New(apperr.Retryable, "fake.Fetch", errors.New("connection reset"))
	_ = h.relay.RunCycle(context.Background(), 1)

	h.src.fetchErr = nil
	h.clock.advance(30 * time.Second)
	_ = h.relay.RunCycle(context.Background(), 2)
	if vm, ok, _ := h.box.Get(context.Background(), ExternalID(SourceAvaya, "hf", "202", 100, 7)); !ok || vm.State != StateDelivered {
		t.Errorf("state = %s ok=%v, want delivered on the next cycle", vm.State, ok)
	}
	if h.alerts.Has(AlertKeyUnreadable) {
		t.Error("a transient failure must not raise the unreadable banner")
	}
}
