package app

import (
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// unreadableRetry is how long a message whose fetch failed permanently waits
// before it is tried again.
//
// Why retry at all: "Permanent" means retrying right away will not help (no
// audio attachment, audio in a format we cannot convert), not that nothing
// will ever change; a server fix or a re-recorded greeting can. Why not every
// cycle: that logged the same error every POLL_SECONDS forever.
const unreadableRetry = time.Hour

// unreadable tracks messages whose fetch failed permanently, so each is logged
// once, shown in one banner, and retried hourly instead of every cycle. It is
// in memory only: after a restart each is tried, and logged, once more.
//
// Only the cycle touches it, and cycles never overlap, so it needs no lock.
type unreadable struct {
	items map[string]unreadableItem // keyed by external_id
}

type unreadableItem struct {
	source   string // "<kind>:<label>", to forget items that left that mailbox
	uid      uint32
	reason   string
	retryAt  time.Time
	failures int
}

func newUnreadable() *unreadable { return &unreadable{items: map[string]unreadableItem{}} }

func sourceKey(src Source) string { return string(src.Kind) + ":" + src.Label }

// skip reports whether id is waiting out its retry delay.
func (u *unreadable) skip(id string, now time.Time) bool {
	it, ok := u.items[id]
	return ok && now.Before(it.retryAt)
}

// failed records a permanent fetch failure and reports whether it is the first
// one for this message (the caller logs only the first at error level).
func (u *unreadable) failed(src Source, id string, uid uint32, reason string, now time.Time) (first bool) {
	it, seen := u.items[id]
	it.source, it.uid, it.reason = sourceKey(src), uid, reason
	it.retryAt = now.Add(unreadableRetry)
	it.failures++
	u.items[id] = it
	return !seen
}

// recovered forgets id, reporting whether it had been failing.
func (u *unreadable) recovered(id string) bool {
	_, ok := u.items[id]
	delete(u.items, id)
	return ok
}

// forgetMissing drops this source's items whose message is no longer in the
// mailbox (deleted, or moved by someone).
func (u *unreadable) forgetMissing(src Source, present map[string]bool) {
	key := sourceKey(src)
	for id, it := range u.items {
		if it.source == key && !present[id] {
			delete(u.items, id)
		}
	}
}

// refreshAlert shows one banner while anything is unreadable.
func (u *unreadable) refreshAlert(alerts *AlertSet) {
	if len(u.items) == 0 {
		alerts.Clear(AlertKeyUnreadable)
		return
	}
	var parts []string
	for id, it := range u.items {
		parts = append(parts, fmt.Sprintf("%s (%s)", id, it.reason))
		if len(parts) == 3 {
			break
		}
	}
	more := ""
	if len(u.items) > len(parts) {
		more = fmt.Sprintf(" and %d more", len(u.items)-len(parts))
	}
	alerts.Raise(AlertKeyUnreadable, AlertWarn, fmt.Sprintf(
		"%d voicemail(s) could not be read and are retried hourly: %s%s. See the log for the full error.",
		len(u.items), strings.Join(parts, "; "), more))
}

// logRetry notes a repeat failure quietly; the first was already an error.
func logRetry(log *slog.Logger, uid uint32, id string, err error) {
	log.Debug("still unreadable; next try in an hour", "uid", uid, "external_id", id, "err", err.Error())
}
