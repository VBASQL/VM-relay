package app

import (
	"context"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

func TestNextRetryDelayLadder(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute,
		15 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, w := range want {
		if got := nextRetryDelay(i + 1); got != w {
			t.Errorf("after %d failures: %s, want %s", i+1, got, w)
		}
	}
}

func TestRetryDecisionHonoursRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		retryAfter time.Duration
		want       time.Duration
	}{
		{"none uses ladder", 0, time.Minute},
		{"shorter than ladder uses ladder", 10 * time.Second, time.Minute},
		{"longer than ladder is honoured", 30 * time.Minute, 30 * time.Minute},
		{"absurd value is capped", 72 * time.Hour, maxRetryAfter},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			state, next := retryDecision(now, now, 1, 24*time.Hour, c.retryAfter)
			if state != StateRetrying {
				t.Fatalf("state = %s, want retrying", state)
			}
			if got := next.Sub(now); got != c.want {
				t.Errorf("wait = %s, want %s", got, c.want)
			}
		})
	}
}

// catchUpHarness: uid 5 fails once with failStatus, then uid 6 arrives and is
// delivered in a later cycle before uid 5's retry is due.
func catchUpHarness(t *testing.T, failStatus int) (*harness, string) {
	t.Helper()
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	h.addMessage(5, h.clock.Now())
	failing := true
	h.up.script = func(v Voicemail, _ int) (Result, error) {
		if failing && v.UID == 5 {
			return Result{HTTPStatus: failStatus}, apperr.New(apperr.Retryable, "up", context.DeadlineExceeded)
		}
		return Result{HTTPStatus: 201}, nil
	}
	_ = h.relay.RunCycle(context.Background(), 1)
	id5 := ExternalID(SourceAvaya, "hf", "202", 100, 5)
	if vm, _, _ := h.box.Get(context.Background(), id5); vm.State != StateRetrying {
		t.Fatalf("uid 5 state = %s, want retrying", vm.State)
	}

	failing = false
	h.clock.advance(10 * time.Second) // uid 5 not due yet (1 min backoff)
	h.addMessage(6, h.clock.Now())
	_ = h.relay.RunCycle(context.Background(), 2)
	if vm, _, _ := h.box.Get(context.Background(), ExternalID(SourceAvaya, "hf", "202", 100, 6)); vm.State != StateDelivered {
		t.Fatalf("uid 6 state = %s, want delivered", vm.State)
	}
	return h, id5
}

func TestCatchUpBringsRetriesForwardAfterSuccess(t *testing.T) {
	h, id5 := catchUpHarness(t, 500)
	vm, _, _ := h.box.Get(context.Background(), id5)
	if vm.NextRetryAt.After(h.clock.Now()) {
		t.Fatalf("uid 5 next retry %s is still after now %s; catch-up did not run", vm.NextRetryAt, h.clock.Now())
	}

	// Next cycle, with no time passing, delivers it.
	_ = h.relay.RunCycle(context.Background(), 3)
	vm, _, _ = h.box.Get(context.Background(), id5)
	if vm.State != StateDelivered {
		t.Errorf("uid 5 state = %s, want delivered on the cycle after catch-up", vm.State)
	}
	if vm.Attempts != 2 {
		t.Errorf("uid 5 attempts = %d, want 2 (no duplicate sends)", vm.Attempts)
	}
}

func TestCatchUpLeavesRateLimitedMessagesWaiting(t *testing.T) {
	h, id5 := catchUpHarness(t, 429)
	vm, _, _ := h.box.Get(context.Background(), id5)
	if !vm.NextRetryAt.After(h.clock.Now()) {
		t.Errorf("uid 5 (last answer 429) was brought forward; it should keep its backoff")
	}
}
