package app

import "time"

// throttle enforces "at most N sends per rolling minute", one request at a time.
//
// Why a rolling window rather than a fixed per-cycle cap: POLL_SECONDS can be
// shorter than 60, so capping per cycle would not bound the real rate. We keep
// the timestamps of recent sends and, before each send, report how long to wait
// for a slot. Lustigman has no hard limit, but his host might; being gentle is
// the agreement (03-Lustigman-Answers.md).
type throttle struct {
	max    int
	window time.Duration
	sends  []time.Time
}

func newThrottle(maxPerMinute int) *throttle {
	if maxPerMinute < 1 {
		maxPerMinute = 1
	}
	return &throttle{max: maxPerMinute, window: time.Minute}
}

// wait returns how long to pause before the next send is allowed at time now.
// Zero means send immediately. It does not record the send; call record after.
func (t *throttle) wait(now time.Time) time.Duration {
	t.prune(now)
	if len(t.sends) < t.max {
		return 0
	}
	// The oldest send in the window frees a slot once it ages out.
	oldest := t.sends[0]
	return t.window - now.Sub(oldest)
}

// record marks that a send happened at now.
func (t *throttle) record(now time.Time) {
	t.prune(now)
	t.sends = append(t.sends, now)
}

func (t *throttle) prune(now time.Time) {
	cutoff := now.Add(-t.window)
	i := 0
	for i < len(t.sends) && !t.sends[i].After(cutoff) {
		i++
	}
	t.sends = t.sends[i:]
}
