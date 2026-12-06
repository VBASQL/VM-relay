package app

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// metaSendPaused is the runtime pause flag, set by an auth failure or a manual
// pause in the UI, and cleared by Resume. It is separate from SEND_ENABLED (the
// config dry-run switch) so a pause survives restarts without editing .env.
const metaSendPaused = "send_paused"

// sendingEnabled reports whether this cycle may upload: configured on, not
// manually/auth paused, and no unacknowledged mailbox change (handled earlier).
func (r *Relay) sendingEnabled(ctx context.Context) bool {
	if !r.cfg.SendEnabled {
		return false
	}
	if paused, _, err := r.box.Meta(ctx, metaSendPaused); err == nil && paused != "" {
		return false
	}
	return true
}

// sendDue uploads due messages, one at a time, within the rate limit.
func (r *Relay) sendDue(ctx context.Context, log *slog.Logger, res *cycleResult) {
	due, err := r.box.Due(ctx, r.clock.Now(), r.cfg.MaxSendsPerMin)
	if err != nil {
		log.Error("list due failed", "err", apperr.Wrap("Due", err).Error())
		return
	}
	for _, v := range due {
		r.touch()
		if ctx.Err() != nil {
			return // shutting down; the rest stay due for next time
		}
		if r.sendOne(ctx, log, v, res) == stopSending {
			return
		}
	}
	if res.sent > 0 {
		r.catchUp(ctx, log)
	}
}

// catchUp makes every message waiting on a retry due now, after an upload in
// this cycle succeeded.
//
// Why: a success means the API is reachable again, so the messages still
// sitting out their backoff would only wait for nothing. They go out next cycle,
// still one at a time under MAX_SENDS_PER_MINUTE. If the API is still unhealthy
// they simply fail again and get a fresh backoff. Messages last answered with
// 429 keep their wait: the server asked for it, and one success elsewhere does
// not cancel that (outbox.ResumeRetrying skips them).
func (r *Relay) catchUp(ctx context.Context, log *slog.Logger) {
	n, err := r.box.ResumeRetrying(ctx, r.clock.Now())
	if err != nil {
		log.Error("catch-up failed", "err", apperr.Wrap("ResumeRetrying", err).Error())
		return
	}
	if n > 0 {
		log.Info("API reachable again: waiting retries brought forward", "count", n)
	}
}

type sendOutcome int

const (
	keepSending sendOutcome = iota
	stopSending             // auth failure paused sending for the rest of the cycle
)

func (r *Relay) sendOne(ctx context.Context, log *slog.Logger, v Voicemail, res *cycleResult) sendOutcome {
	// Honour the rate limit before loading anything.
	if wait := r.throttle.wait(r.clock.Now()); wait > 0 {
		log.Debug("throttle wait", "wait_ms", wait.Milliseconds())
		if err := r.sleep(ctx, wait); err != nil {
			return stopSending // context cancelled
		}
	}
	now := r.clock.Now()

	wav, err := r.audio.Load(v.ExternalID)
	if err != nil {
		// Undelivered audio is never deleted, so a missing copy is unrecoverable
		// for this row: fail it with a clear cause rather than retry forever.
		r.recordFinalFailure(ctx, log, v, Result{}, apperr.New(apperr.Permanent,
			"app.sendOne: load audio", err), res)
		return keepSending
	}

	result, uerr := r.up.Upload(ctx, v, wav)
	r.throttle.record(r.clock.Now())

	if uerr == nil {
		a := Attempt{At: now, HTTPStatus: result.HTTPStatus, DurationMS: result.DurationMS, NewState: StateDelivered}
		if err := r.box.RecordAttempt(ctx, v.ExternalID, a); err != nil {
			log.Error("record delivered failed", "external_id", v.ExternalID, "err", apperr.Wrap("RecordAttempt", err).Error())
			return keepSending
		}
		res.sent++
		log.Info("delivered", "external_id", v.ExternalID, "http_status", result.HTTPStatus,
			"duration_ms", result.DurationMS, "attempt", v.Attempts+1)
		return keepSending
	}

	// Classify the failure to decide the next state.
	switch {
	case apperr.Is(uerr, apperr.Auth):
		// Every message would fail the same way; pause and alert.
		if err := r.box.SetMeta(ctx, metaSendPaused, "auth"); err != nil {
			log.Error("set pause flag failed", "err", apperr.Wrap("SetMeta", err).Error())
		}
		r.alerts.Raise(AlertKeyAuth, AlertError,
			"API rejected the token (401/403): sending paused. Fix API_TOKEN, then Resume in the UI.")
		r.recordFinalFailure(ctx, log, v, result, uerr, res)
		return stopSending
	case apperr.Is(uerr, apperr.Permanent):
		r.recordFinalFailure(ctx, log, v, result, uerr, res)
		return keepSending
	default:
		// Retryable, Internal or Unknown: back off, or give up after the deadline.
		state, next := retryDecision(now, v.FirstSeenAt, v.Attempts+1, r.cfg.RetryGiveUp, result.RetryAfter)
		a := Attempt{At: now, HTTPStatus: result.HTTPStatus, DurationMS: result.DurationMS,
			Err: uerr.Error(), NewState: state, NextRetry: next}
		if err := r.box.RecordAttempt(ctx, v.ExternalID, a); err != nil {
			log.Error("record retry failed", "external_id", v.ExternalID, "err", apperr.Wrap("RecordAttempt", err).Error())
			return keepSending
		}
		if state == StateFailed {
			res.failed++
			log.Error("gave up", "external_id", v.ExternalID, "attempt", v.Attempts+1,
				"kind", apperr.KindOf(uerr).String(), "err", uerr.Error())
		} else {
			res.retried++
			log.Warn("retry scheduled", "external_id", v.ExternalID, "attempt", v.Attempts+1,
				"next_retry", next.Format(time.RFC3339), "kind", apperr.KindOf(uerr).String(), "err", uerr.Error())
		}
		return keepSending
	}
}

// recordFinalFailure writes a failed attempt and logs it once with the full chain.
func (r *Relay) recordFinalFailure(ctx context.Context, log *slog.Logger, v Voicemail, result Result, cause error, res *cycleResult) {
	a := Attempt{At: r.clock.Now(), HTTPStatus: result.HTTPStatus, DurationMS: result.DurationMS,
		Err: cause.Error(), NewState: StateFailed}
	if err := r.box.RecordAttempt(ctx, v.ExternalID, a); err != nil {
		log.Error("record failed failed", "external_id", v.ExternalID, "err", apperr.Wrap("RecordAttempt", err).Error())
		return
	}
	res.failed++
	log.Error("delivery failed", "external_id", v.ExternalID, "attempt", v.Attempts+1,
		"http_status", result.HTTPStatus, "kind", apperr.KindOf(cause).String(), "err", cause.Error())
}

// maybeCleanup runs storage and history cleanup at most hourly.
func (r *Relay) maybeCleanup(ctx context.Context, log *slog.Logger) {
	if r.clock.Now().Sub(r.lastCleanup) < time.Hour {
		return
	}
	if err := r.Cleanup(ctx); err != nil {
		log.Error("cleanup failed", "err", err.Error())
	}
}

// Cleanup deletes old/over-cap delivered audio, purges old history, and updates
// the undelivered-over-cap alert. It never deletes undelivered audio.
func (r *Relay) Cleanup(ctx context.Context) error {
	log := r.log
	r.lastCleanup = r.clock.Now()

	stored, err := r.audio.List()
	if err != nil {
		return apperr.Wrap("app.Cleanup: list audio", err)
	}
	ids := make([]string, len(stored))
	for i, s := range stored {
		ids[i] = s.ID
	}
	infos, err := r.box.DeliveryInfo(ctx, ids)
	if err != nil {
		return apperr.Wrap("app.Cleanup: delivery info", err)
	}

	now := r.clock.Now()
	var report CleanupReport
	// delivered holds copies eligible for deletion, oldest first.
	type item struct {
		id    string
		bytes int64
		mod   time.Time
	}
	var delivered []item
	for _, s := range stored {
		report.FolderBytes += s.Bytes
		info, ok := infos[s.ID]
		if !ok || info.State != StateDelivered {
			report.UndeliveredKept++
			report.UndeliveredBytes += s.Bytes
			continue
		}
		delivered = append(delivered, item{s.ID, s.Bytes, s.ModTime})
	}
	sort.Slice(delivered, func(i, j int) bool { return delivered[i].mod.Before(delivered[j].mod) })

	del := func(it item) {
		if err := r.audio.Delete(it.id); err != nil {
			log.Error("delete audio failed", "external_id", it.id, "err", apperr.Wrap("Delete", err).Error())
			return
		}
		report.FilesDeleted++
		report.BytesFreed += it.bytes
		report.FolderBytes -= it.bytes
	}

	// 1. Age-based: delivered copies older than AudioKeep.
	keep := delivered[:0]
	for _, it := range delivered {
		if now.Sub(it.mod) > r.cfg.AudioKeep {
			del(it)
		} else {
			keep = append(keep, it)
		}
	}
	// 2. Cap-based: if still over the cap, delete oldest remaining delivered.
	for _, it := range keep {
		if report.FolderBytes <= r.cfg.AudioMaxBytes {
			break
		}
		del(it)
	}

	// 3. Undelivered alone over the cap: we won't delete them, so alert instead.
	if report.UndeliveredBytes > r.cfg.AudioMaxBytes {
		report.OverCapUndelivered = true
		r.alerts.Raise(AlertKeyUndeliveredCap, AlertWarn,
			fmt.Sprintf("Undelivered audio (%d MB) exceeds the %d MB cap and will not be deleted.",
				report.UndeliveredBytes/1024/1024, r.cfg.AudioMaxBytes/1024/1024))
	} else {
		r.alerts.Clear(AlertKeyUndeliveredCap)
	}

	purged, err := r.purgeHistory(ctx, now.Add(-r.cfg.HistoryKeep))
	if err != nil {
		return apperr.Wrap("app.Cleanup: purge history", err)
	}

	log.Info("cleanup done",
		"files_deleted", report.FilesDeleted, "bytes_freed", report.BytesFreed,
		"folder_bytes", report.FolderBytes, "undelivered_kept", report.UndeliveredKept,
		"history_purged", purged)
	return nil
}

// refreshAlerts updates the derived alerts (no-success, failed, low disk) at the
// end of each cycle.
func (r *Relay) refreshAlerts(ctx context.Context, log *slog.Logger) {
	now := r.clock.Now()

	// Low disk.
	if free, err := r.disk.FreeBytes(r.dataDir); err != nil {
		log.Warn("disk check failed", "err", apperr.Wrap("FreeBytes", err).Error())
	} else if free < r.cfg.DiskMinFreeBytes {
		r.alerts.Raise(AlertKeyLowDisk, AlertWarn,
			fmt.Sprintf("Low disk space: %d MB free, below the %d MB minimum.",
				free/1024/1024, r.cfg.DiskMinFreeBytes/1024/1024))
	} else {
		r.alerts.Clear(AlertKeyLowDisk)
	}

	// Failed messages.
	if failed, err := r.box.CountState(ctx, StateFailed); err != nil {
		log.Warn("count failed failed", "err", apperr.Wrap("CountState", err).Error())
	} else if failed > 0 {
		r.alerts.Raise(AlertKeyFailed, AlertWarn,
			fmt.Sprintf("%d message(s) failed. Fix the cause and Resend from the Messages page.", failed))
	} else {
		r.alerts.Clear(AlertKeyFailed)
	}

	// No success in the configured window, but only while there is work to send.
	if !r.cfg.SendEnabled {
		r.alerts.Clear(AlertKeyNoSuccess)
		r.alerts.Clear(AlertKeyBacklog) // a dry run piles up by design
		return
	}
	pending := 0
	for _, st := range []State{StateNew, StateRetrying} {
		if n, err := r.box.CountState(ctx, st); err == nil {
			pending += n
		}
	}
	// A backlog building up: voicemails arrive faster than they are delivered,
	// or delivery has stopped. Raised early, by count, so someone hears about it
	// while it is tens of voicemails rather than hundreds.
	if r.cfg.BacklogCount > 0 && pending >= r.cfg.BacklogCount {
		r.alerts.Raise(AlertKeyBacklog, AlertWarn, fmt.Sprintf(
			"%d voicemails are waiting to be delivered (alert level: %d). They go out at up to %d a minute; if the number keeps growing, run `vm-relay check`.",
			pending, r.cfg.BacklogCount, r.cfg.MaxSendsPerMin))
	} else {
		r.alerts.Clear(AlertKeyBacklog)
	}
	if pending == 0 {
		r.alerts.Clear(AlertKeyNoSuccess)
		return
	}
	last, ok, err := r.box.LastSuccess(ctx)
	if err != nil {
		log.Warn("last success check failed", "err", apperr.Wrap("LastSuccess", err).Error())
		return
	}
	since := r.serviceStart
	if ok && last.After(since) {
		since = last
	}
	if now.Sub(since) > r.cfg.AlertNoSuccess {
		r.alerts.Raise(AlertKeyNoSuccess, AlertWarn,
			fmt.Sprintf("Nothing delivered for over %d minutes with %d message(s) waiting. Run `vm-relay check`.",
				int(r.cfg.AlertNoSuccess.Minutes()), pending))
	} else {
		r.alerts.Clear(AlertKeyNoSuccess)
	}
}
