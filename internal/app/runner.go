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
	if err := r.relay.RunCycle(ctx, n); err != nil {
		// The one boundary: log the whole chain once, with its kind. The event log
		// sink (added in logx) records warnings and errors.
		r.log.Error("cycle failed", "cycle", n, "kind", kindString(err), "err", err.Error())
	}
}
