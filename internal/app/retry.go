package app

import "time"

// retryDelays is the backoff ladder; after it every retry waits retryCeiling
// (01-Plan.md §Message states: "Retried after 1, 2, 5, 10, then every 15 min").
//
// Why a 15-minute ceiling rather than hourly: once the API is back, a message
// waits for its next slot, so the ceiling is the worst-case delay after
// recovery. Catch-up on success (Relay.catchUp) shortens it further in practice.
var retryDelays = []time.Duration{
	1 * time.Minute,
	2 * time.Minute,
	5 * time.Minute,
	10 * time.Minute,
}

// retryCeiling is the wait once the ladder is exhausted.
const retryCeiling = 15 * time.Minute

// maxRetryAfter bounds a server's Retry-After so a bad header cannot park a
// message for days; RETRY_GIVE_UP_HOURS still applies on top.
const maxRetryAfter = time.Hour

// nextRetryDelay returns the wait before the next attempt, given how many
// attempts have already failed (>= 1). After the ladder it is retryCeiling.
func nextRetryDelay(failedAttempts int) time.Duration {
	if failedAttempts >= 1 && failedAttempts <= len(retryDelays) {
		return retryDelays[failedAttempts-1]
	}
	return retryCeiling
}

// retryDecision computes the next state and retry time after a retryable failure.
// It gives up (StateFailed) once the message has been retrying for longer than
// giveUp, measured from when it was first seen, so a persistently unreachable API
// does not retry forever.
//
// retryAfter is the server's Retry-After (0 when absent). It is honoured when it
// asks for a longer wait than the ladder, capped at maxRetryAfter.
func retryDecision(now, firstSeen time.Time, failedAttempts int, giveUp, retryAfter time.Duration) (State, time.Time) {
	if now.Sub(firstSeen) >= giveUp {
		return StateFailed, time.Time{}
	}
	wait := nextRetryDelay(failedAttempts)
	if retryAfter > maxRetryAfter {
		retryAfter = maxRetryAfter
	}
	if retryAfter > wait {
		wait = retryAfter
	}
	return StateRetrying, now.Add(wait)
}
