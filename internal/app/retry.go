package app

import "time"

// retryDelays is the backoff ladder before it flattens to hourly
// (01-Plan.md §Message states: "Retried after 1, 2, 5, 15, 30, then every 60 min").
var retryDelays = []time.Duration{
	1 * time.Minute,
	2 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
}

// nextRetryDelay returns the wait before the next attempt, given how many
// attempts have already failed (>= 1). After the ladder it is hourly.
func nextRetryDelay(failedAttempts int) time.Duration {
	if failedAttempts >= 1 && failedAttempts <= len(retryDelays) {
		return retryDelays[failedAttempts-1]
	}
	return time.Hour
}

// retryDecision computes the next state and retry time after a retryable failure.
// It gives up (StateFailed) once the message has been retrying for longer than
// giveUp, measured from when it was first seen, so a persistently unreachable API
// does not retry forever.
func retryDecision(now, firstSeen time.Time, failedAttempts int, giveUp time.Duration) (State, time.Time) {
	if now.Sub(firstSeen) >= giveUp {
		return StateFailed, time.Time{}
	}
	return StateRetrying, now.Add(nextRetryDelay(failedAttempts))
}
