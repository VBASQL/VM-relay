package app

import (
	"context"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

const (
	// markBatch caps how many messages one source marks per cycle; a backlog
	// (e.g. the first cycle after turning the feature on) drains over cycles.
	markBatch = 200
	// markRetry is how long a source waits after a failed mark before trying
	// again, so a broken mailbox is logged every few minutes, not every cycle.
	markRetry = 10 * time.Minute
	// purgeBatch caps how many history rows one cleanup pass looks at.
	purgeBatch = 5000
)

// markRead marks this source's delivered voicemails read in the mailbox, so
// mailbox housekeeping (which deletes only read messages) can clear them.
//
// Only delivered rows are marked: the API has accepted them. Rows whose
// message has already left the mailbox are just recorded as done. A failure is
// logged once and retried after markRetry; the rows stay pending, so nothing
// is lost.
func (r *Relay) markRead(ctx context.Context, p polled) {
	r.touch()
	defer r.touch()
	prefix := r.idPrefix(p.src)
	now := r.clock.Now()
	if until, ok := r.markBackoff[prefix]; ok && now.Before(until) {
		return
	}
	rows, err := r.box.PendingRead(ctx, prefix, markBatch)
	if err != nil {
		p.log.Error("mark read: list pending failed", "err", apperr.Wrap("PendingRead", err).Error())
		return
	}
	if len(rows) == 0 {
		return
	}

	present := make(map[uint32]bool, len(p.snap.UIDs))
	for _, uid := range p.snap.UIDs {
		present[uid] = true
	}
	var gone, toMark []string
	var uids []uint32
	for _, v := range rows {
		// Same UID under an older UIDVALIDITY is a different message: never mark it.
		if v.UIDValidity != p.snap.UIDValidity || !present[v.UID] {
			gone = append(gone, v.ExternalID)
			continue
		}
		toMark = append(toMark, v.ExternalID)
		uids = append(uids, v.UID)
	}

	if len(uids) > 0 {
		if err := p.src.Mail.MarkRead(ctx, p.snap.UIDValidity, uids); err != nil {
			r.markBackoff[prefix] = now.Add(markRetry)
			p.log.Error("mark read failed; retrying in 10 minutes", "messages", len(uids),
				"kind", apperr.KindOf(err).String(), "err", err.Error())
			toMark = nil
		} else {
			delete(r.markBackoff, prefix)
		}
	}
	done := append(gone, toMark...)
	if len(done) == 0 {
		return
	}
	if err := r.box.SetMarkedRead(ctx, done, now); err != nil {
		p.log.Error("mark read: record failed", "err", apperr.Wrap("SetMarkedRead", err).Error())
		return
	}
	if len(toMark) > 0 {
		p.log.Info("marked read after delivery", "messages", len(toMark))
	}
}

// presence is what each mailbox held at the latest cycle.
type presence struct {
	polled map[string]bool // id prefixes of sources that answered
	ids    map[string]bool // every external_id currently in a mailbox
}

func presenceOf(r *Relay, ready []polled) *presence {
	ps := &presence{polled: map[string]bool{}, ids: map[string]bool{}}
	for _, p := range ready {
		ps.polled[r.idPrefix(p.src)] = true
		for _, uid := range p.snap.UIDs {
			ps.ids[ExternalID(p.src.Kind, r.cfg.SiteName, p.src.Label, p.snap.UIDValidity, uid)] = true
		}
	}
	return ps
}

// purgeHistory deletes finished rows older than before, but only those whose
// message has left its mailbox.
//
// Why: the outbox row is the only record that a message was already seen. vm-
// relay leaves messages in the mailbox, so deleting the row of a message that
// is still there would make the next cycle treat it as new and send it again
// (a skipped one for the first time). So a row is deleted only when its
// mailbox is configured, answered this cycle, and no longer holds the message.
// Rows of a mailbox no longer configured (e.g. after switching 202 to 200) are
// kept, so switching back never re-sends its old messages.
func (r *Relay) purgeHistory(ctx context.Context, before time.Time) (int, error) {
	ps := r.present
	if ps == nil {
		return 0, nil // no cycle yet: cannot tell what is still in a mailbox
	}
	candidates, err := r.box.PurgeCandidates(ctx, before, purgeBatch)
	if err != nil {
		return 0, err
	}
	var del []string
	for _, id := range candidates {
		prefix, ok := sourcePrefix(id)
		if !ok || !ps.polled[prefix] {
			continue // mailbox not configured or did not answer: cannot tell, keep
		}
		if ps.ids[id] {
			continue // still in its mailbox: keep, or it would be re-sent
		}
		del = append(del, id)
	}
	if len(del) == 0 {
		return 0, nil
	}
	return r.box.DeleteHistory(ctx, del)
}

// sourcePrefix cuts "<kind>:<site>:<label>:" off an external_id
// "<kind>:<site>:<label>:<uidvalidity>:<uid>".
func sourcePrefix(id string) (string, bool) {
	i := strings.LastIndexByte(id, ':')
	if i <= 0 {
		return "", false
	}
	j := strings.LastIndexByte(id[:i], ':')
	if j <= 0 {
		return "", false
	}
	return id[:j+1], true
}
