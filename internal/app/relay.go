package app

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// Relay runs one cycle at a time. Every dependency is passed in, never created
// here, so a test can run a full cycle against fakes in milliseconds.
type Relay struct {
	src     MailSource
	box     Outbox
	up      Uploader
	audio   AudioStore
	disk    Disk
	clock   Clock
	alerts  *AlertSet
	log     *slog.Logger
	cfg     Settings
	dataDir string

	throttle     *throttle
	sleep        func(ctx context.Context, d time.Duration) error
	lastCleanup  time.Time
	serviceStart time.Time
}

// NewRelay wires the cycle. dataDir is the volume checked for free space.
func NewRelay(src MailSource, box Outbox, up Uploader, audio AudioStore, disk Disk,
	clock Clock, alerts *AlertSet, log *slog.Logger, cfg Settings, dataDir string) *Relay {
	return &Relay{
		src: src, box: box, up: up, audio: audio, disk: disk, clock: clock,
		alerts: alerts, log: log, cfg: cfg, dataDir: dataDir,
		throttle:     newThrottle(cfg.MaxSendsPerMin),
		sleep:        sleepCtx,
		serviceStart: clock.Now(),
	}
}

// sleepCtx waits for d or until ctx is cancelled. It is the real sleeper; tests
// inject a no-op so throttle pacing can be asserted without wall-clock delay.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// cycleResult holds the per-cycle counts for the "cycle done" log line.
type cycleResult struct {
	found, added, skipped, sent, retried, failed int
}

// RunCycle runs one full cycle. It returns an error only for a cycle-wide
// failure (e.g. the mailbox could not be opened). Per-message failures are
// recorded on their rows and logged, and do not fail the cycle, so one bad
// message cannot stop the service.
func (r *Relay) RunCycle(ctx context.Context, cycle int64) (err error) {
	log := r.log.With("cycle", cycle)
	start := r.clock.Now()

	// Rule: recover panics at the cycle boundary so one bad message cannot crash
	// the service (02-Build-Guide.md §Errors rule 4).
	defer func() {
		if p := recover(); p != nil {
			err = apperr.New(apperr.Internal, "app.RunCycle",
				fmt.Errorf("panic: %v\n%s", p, debug.Stack()))
		}
	}()

	log.Debug("cycle start")

	snap, err := r.src.Snapshot(ctx)
	if err != nil {
		// Auth means every attempt will fail the same way: pause and alert.
		if apperr.Is(err, apperr.Auth) {
			r.alerts.Raise(AlertKeyAuth, AlertError, "Avaya login refused; sending paused")
		}
		return apperr.Wrap("app.RunCycle: snapshot", err)
	}
	r.alerts.Clear(AlertKeyAuth)
	// Heartbeat for the dashboard (ignore write errors: it is only a display aid).
	_ = r.box.SetMeta(ctx, MetaLastAvayaLogin, fmt.Sprint(r.clock.Now().UnixMilli()))
	log.Info("mailbox snapshot", "uidvalidity", snap.UIDValidity, "messages", len(snap.UIDs))

	firstRun, err := r.checkIntegrity(ctx, log, snap)
	if err != nil {
		return err
	}
	if r.alerts.Has(AlertKeyUIDValidity) {
		// Paused on an unacknowledged mailbox rebuild. Harvest nothing, send
		// nothing, until the operator acknowledges it in the UI.
		log.Warn("sending paused: UIDVALIDITY change not acknowledged")
		return nil
	}

	res := cycleResult{}
	r.harvest(ctx, log, snap, firstRun, &res)

	if r.sendingEnabled(ctx) {
		r.sendDue(ctx, log, &res)
	} else {
		log.Debug("sending disabled (dry run or paused)")
	}

	r.maybeCleanup(ctx, log)
	r.refreshAlerts(ctx, log)

	_ = r.box.SetMeta(ctx, MetaLastCycleOK, fmt.Sprint(r.clock.Now().UnixMilli()))
	log.Info("cycle done",
		"found", res.found, "added", res.added, "skipped", res.skipped,
		"sent", res.sent, "retried", res.retried, "failed", res.failed,
		"duration_ms", r.clock.Now().Sub(start).Milliseconds())
	return nil
}

// checkIntegrity compares the mailbox's UIDVALIDITY with the stored baseline.
// Returns firstRun=true when no baseline existed yet (so harvest applies the
// cutover policy). A changed baseline raises an Integrity alert and pauses.
// Ref: RFC 3501 §2.3.1.1 — a changed UIDVALIDITY means UIDs were reassigned, so
// our stored UIDs no longer identify the same messages.
func (r *Relay) checkIntegrity(ctx context.Context, log *slog.Logger, snap Snapshot) (firstRun bool, err error) {
	key := "uidvalidity:" + r.cfg.Mailbox
	stored, ok, err := r.box.Meta(ctx, key)
	if err != nil {
		return false, apperr.Wrap("app.checkIntegrity: read baseline", err)
	}
	if !ok {
		// First run for this mailbox: record the baseline now. Harvest will apply
		// the cutover policy to the messages already present.
		if err := r.box.SetMeta(ctx, key, fmt.Sprint(snap.UIDValidity)); err != nil {
			return false, apperr.Wrap("app.checkIntegrity: set baseline", err)
		}
		log.Info("first run: baseline established", "uidvalidity", snap.UIDValidity)
		return true, nil
	}
	if stored != fmt.Sprint(snap.UIDValidity) {
		r.alerts.Raise(AlertKeyUIDValidity, AlertError,
			fmt.Sprintf("Mailbox changed (UIDVALIDITY %s→%d): sending paused. Acknowledge in the UI after checking for real new messages.",
				stored, snap.UIDValidity))
		log.Error("UIDVALIDITY changed", "old", stored, "new", snap.UIDValidity)
		return false, nil
	}
	r.alerts.Clear(AlertKeyUIDValidity)
	return false, nil
}

// harvest records every UID not already in the outbox.
func (r *Relay) harvest(ctx context.Context, log *slog.Logger, snap Snapshot, firstRun bool, res *cycleResult) {
	for _, uid := range snap.UIDs {
		res.found++
		known, err := r.box.Known(ctx, r.cfg.Mailbox, snap.UIDValidity, uid)
		if err != nil {
			// A read failure on one UID must not skip the rest silently.
			log.Error("outbox lookup failed", "uid", uid, "err", apperr.Wrap("Known", err).Error())
			continue
		}
		if known {
			continue
		}
		if err := r.harvestOne(ctx, log, snap, uid, firstRun, res); err != nil {
			// Logged here with full chain; the message is retried next cycle because
			// it is still not in the outbox.
			log.Error("harvest failed", "uid", uid, "kind", apperr.KindOf(err).String(),
				"err", err.Error())
		}
	}
}

func (r *Relay) harvestOne(ctx context.Context, log *slog.Logger, snap Snapshot, uid uint32, firstRun bool, res *cycleResult) error {
	msg, err := r.src.Fetch(ctx, uid)
	if err != nil {
		return apperr.Wrap(fmt.Sprintf("app.harvestOne: fetch uid %d", uid), err)
	}

	id := ExternalID(r.cfg.SiteName, r.cfg.Mailbox, snap.UIDValidity, uid)
	if err := r.audio.Save(id, msg.WAV); err != nil {
		return apperr.New(apperr.Internal, "app.harvestOne: save audio", err)
	}

	state := StateNew
	reason := "new"
	if firstRun {
		if skip, why := r.cutoverSkips(msg.ReceivedAt); skip {
			state = StateSkipped
			reason = why
		}
	}

	v := Voicemail{
		ExternalID:      id,
		Mailbox:         r.cfg.Mailbox,
		UIDValidity:     snap.UIDValidity,
		UID:             uid,
		ReceivedAt:      msg.ReceivedAt,
		CallerName:      msg.CallerName,
		CallerNumber:    msg.CallerNumber,
		DurationSeconds: msg.DurationSeconds,
		AudioFilename:   msg.AudioFilename,
		AudioFormat:     msg.AudioFormat,
		AudioBytes:      int64(len(msg.WAV)),
		RawHeaders:      msg.RawHeaders,
		State:           state,
		FirstSeenAt:     r.clock.Now(),
		UpdatedAt:       r.clock.Now(),
	}
	if err := r.box.Add(ctx, v); err != nil {
		return apperr.Wrap("app.harvestOne: add to outbox", err)
	}

	if state == StateSkipped {
		res.skipped++
		log.Info("message skipped at cutover", "uid", uid, "external_id", id, "reason", reason)
	} else {
		res.added++
		log.Info("new message found", "uid", uid, "external_id", id,
			"received", msg.ReceivedAt.Format(time.RFC3339),
			"caller_number", msg.CallerNumber, // masked by the log handler
			"duration_s", msg.DurationSeconds, "audio_format", msg.AudioFormat)
	}
	return nil
}

// cutoverSkips reports whether a message present at first run should be skipped.
func (r *Relay) cutoverSkips(received time.Time) (skip bool, reason string) {
	switch r.cfg.Cutover.Mode {
	case CutoverAll:
		return false, ""
	case CutoverSince:
		if received.Before(r.cfg.Cutover.Since) {
			return true, "before cutover date"
		}
		return false, ""
	default: // CutoverNewOnly
		return true, "baseline"
	}
}
