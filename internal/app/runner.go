package app

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// Runner drives the Relay on a fixed interval and on demand. It owns the cycle
// counter and is the single place a cycle's top-level error is logged (rule 2:
// log once, at the boundary).
type Runner struct {
	relay    *Relay
	interval time.Duration
	log      *slog.Logger
	trigger  chan struct{}
	cycle    atomic.Int64

	inCycle    atomic.Bool
	stallLimit time.Duration
	onStall    func(stalled time.Duration)
}

// WatchStalls arms the watchdog: if a cycle makes no progress for limit, the
// Runner logs it once and calls onStall, which in the service exits the process
// so Windows restarts it (the service is registered restart-on-failure).
//
// Why: every network call has its own timeout, but one that turns out not to
// (as the IMAP connect did) leaves the cycle waiting forever, silently: no log
// line, no alert, the service still "running". A restart is the one recovery
// that does not depend on knowing where it is stuck. Call before Run.
func (r *Runner) WatchStalls(limit time.Duration, onStall func(stalled time.Duration)) {
	r.stallLimit, r.onStall = limit, onStall
}

// watch checks for a stalled cycle until ctx is cancelled or it fires once.
func (r *Runner) watch(ctx context.Context) {
	every := r.stallLimit / 10
	if every < 10*time.Millisecond {
		every = 10 * time.Millisecond
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !r.inCycle.Load() {
				continue
			}
			if stalled := time.Since(r.relay.LastProgress()); stalled > r.stallLimit {
				r.log.Error("cycle stalled: no progress; restarting the service",
					"cycle", r.cycle.Load(), "stalled_s", int(stalled.Seconds()), "limit_s", int(r.stallLimit.Seconds()))
				r.onStall(stalled)
				return
			}
		}
	}
}

// NewRunner returns a Runner that polls every interval.
func NewRunner(relay *Relay, interval time.Duration, log *slog.Logger) *Runner {
	return &Runner{
		relay:    relay,
		interval: interval,
		log:      log,
		trigger:  make(chan struct{}, 1),
	}
}

// TriggerNow asks for a cycle as soon as the current one finishes. Extra calls
// while one is already queued are dropped, so the UI button cannot pile up work.
func (r *Runner) TriggerNow() {
	select {
	case r.trigger <- struct{}{}:
	default:
	}
}

// Run loops until ctx is cancelled, running a cycle immediately, then every
// interval, and whenever TriggerNow fires.
func (r *Runner) Run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	if r.onStall != nil && r.stallLimit > 0 {
		go r.watch(ctx)
	}

	r.runOne(ctx) // run at once so a fresh start does not wait a full interval
	for {
		select {
		case <-ctx.Done():
			r.log.Info("runner stopping", "reason", ctx.Err().Error())
			return
		case <-ticker.C:
			r.runOne(ctx)
		case <-r.trigger:
			r.log.Info("manual cycle triggered")
			r.runOne(ctx)
		}
	}
}

// RunOnce runs exactly one cycle and returns its error, for `run --once`.
func (r *Runner) RunOnce(ctx context.Context) error {
	n := r.cycle.Add(1)
	return r.relay.RunCycle(ctx, n)
}

func (r *Runner) runOne(ctx context.Context) {
	n := r.cycle.Add(1)
	r.relay.touch()
	r.inCycle.Store(true)
	defer r.inCycle.Store(false)
	if err := r.relay.RunCycle(ctx, n); err != nil {
		// The one boundary: log the whole chain once, with its kind. The event log
		// sink (added in logx) records warnings and errors.
		r.log.Error("cycle failed", "cycle", n, "kind", kindString(err), "err", err.Error())
	}
}
