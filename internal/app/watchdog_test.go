package app

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

// stuckSource blocks in Snapshot until released, like a server that accepts a
// connection and never answers.
type stuckSource struct {
	*fakeSource
	release chan struct{}
}

func (s *stuckSource) Snapshot(ctx context.Context) (Snapshot, error) {
	<-s.release
	return s.fakeSource.Snapshot(ctx)
}

// slowSource takes a while per message but keeps finishing them.
type slowSource struct {
	*fakeSource
	perFetch time.Duration
}

func (s *slowSource) Fetch(ctx context.Context, uid uint32) (RawMessage, error) {
	time.Sleep(s.perFetch)
	return s.fakeSource.Fetch(ctx, uid)
}

func watchedRunner(h *harness, limit time.Duration) (*Runner, *atomic.Int32) {
	var fired atomic.Int32
	r := NewRunner(h.relay, 20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.WatchStalls(limit, func(time.Duration) { fired.Add(1) })
	return r, &fired
}

func TestWatchdogFiresWhenACycleIsStuck(t *testing.T) {
	h := newHarness(t, baseCfg())
	stuck := &stuckSource{fakeSource: h.src, release: make(chan struct{})}
	h.relay.sources[0].Mail = stuck
	r, fired := watchedRunner(h, 100*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()

	deadline := time.After(5 * time.Second)
	for fired.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("watchdog did not fire for a cycle stuck in Snapshot")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(300 * time.Millisecond)
	if n := fired.Load(); n != 1 {
		t.Errorf("onStall called %d times, want exactly once", n)
	}
	close(stuck.release)
	cancel()
	<-done
}

func TestWatchdogQuietForHealthyAndSlowButProgressingCycles(t *testing.T) {
	h := newHarness(t, baseCfg())
	h.src.snap.UIDValidity = 100
	for uid := uint32(1); uid <= 12; uid++ {
		h.addMessage(uid, h.clock.Now())
	}
	// 12 messages at 60 ms each: the cycle takes about 0.7 s, longer than the
	// 0.5 s limit, but every message is progress. (Wide margins: CI is slow.)
	h.relay.sources[0].Mail = &slowSource{fakeSource: h.src, perFetch: 60 * time.Millisecond}
	r, fired := watchedRunner(h, 500*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	time.Sleep(1500 * time.Millisecond) // the slow cycle, then many idle ones and the waits between them
	cancel()
	<-done
	if n := fired.Load(); n != 0 {
		t.Errorf("onStall called %d times for cycles that were slow but progressing, or idle", n)
	}
}
