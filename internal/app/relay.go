package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// Relay runs one cycle at a time. Every dependency is passed in, never created
// here, so a test can run a full cycle against fakes in milliseconds.
type Relay struct {
	sources []Source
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
	unreadable   *unreadable
	progress     atomic.Int64         // wall-clock UnixNano of the last step that finished; see touch
	markBackoff  map[string]time.Time // source idPrefix -> no marking before this
	present      *presence            // mailboxes as of the latest cycle; nil before one
	sleep        func(ctx context.Context, d time.Duration) error
	lastCleanup  time.Time
	serviceStart time.Time
}

// NewRelay wires the cycle over one or more sources, polled in the given order.
// dataDir is the volume checked for free space.
func NewRelay(sources []Source, box Outbox, up Uploader, audio AudioStore, disk Disk,
	clock Clock, alerts *AlertSet, log *slog.Logger, cfg Settings, dataDir string) *Relay {
	return &Relay{
		sources: sources, box: box, up: up, audio: audio, disk: disk, clock: clock,
		alerts: alerts, log: log, cfg: cfg, dataDir: dataDir,
		throttle:     newThrottle(cfg.MaxSendsPerMin),
		unreadable:   newUnreadable(),
		markBackoff:  map[string]time.Time{},
		sleep:        sleepCtx,
		serviceStart: clock.Now(),
	}
}

// touch records that the cycle just made progress. The Runner's watchdog reads
// it to tell a slow cycle (still touching) from a stuck one.
//
// Why wall-clock time, not the injected Clock: it measures how long the process
// has really been stuck, which a test clock cannot tell.
func (r *Relay) touch() { r.progress.Store(time.Now().UnixNano()) }

// LastProgress is when the relay last finished a step of a cycle.
func (r *Relay) LastProgress() time.Time { return time.Unix(0, r.progress.Load()) }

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

// polled is one source that answered this cycle's snapshot.
type polled struct {
	src      Source
	log      *slog.Logger
	snap     Snapshot
	firstRun bool
	changed  bool // UIDVALIDITY differs from the stored baseline
}

// idPrefix is the external_id prefix shared by every message of a source,
// whatever its UIDVALIDITY: "<kind>:<site>:<label>:".
func (r *Relay) idPrefix(src Source) string {
	return fmt.Sprintf("%s:%s:%s:", src.Kind, r.cfg.SiteName, src.Label)
}

// RunCycle runs one full cycle. Every source is polled in turn; one that cannot
// be reached is reported and skipped while the others carry on, so a PortaSwitch
// outage never stops Avaya voicemails (or the reverse). It returns each failed
// source's error (joined), or nil. Per-message failures are recorded on their
// rows and logged, and do not fail the cycle, so one bad message cannot stop
// the service.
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
	r.touch()
	defer r.touch()

	var ready []polled
	var srcErrs []error
	for _, src := range r.sources {
		p, perr := r.poll(ctx, log, src)
		if perr != nil {
			srcErrs = append(srcErrs, perr)
			continue
		}
		ready = append(ready, p)
	}
	if len(ready) == 0 {
		// No mailbox answered: nothing new to record, and sending waits until a
		// source is back, as it did with a single source.
		return joinErrs(srcErrs)
	}
	r.updateIntegrityAlert(ready)
	if r.alerts.Has(AlertKeyUIDValidity) {
		// Paused on an unacknowledged mailbox rebuild. Harvest nothing, send
		// nothing, until the operator acknowledges it in the UI.
		log.Warn("sending paused: UIDVALIDITY change not acknowledged")
		return joinErrs(srcErrs)
	}

	res := cycleResult{}
	for _, p := range ready {
		r.harvest(ctx, p, &res)
	}

	if r.sendingEnabled(ctx) {
		r.sendDue(ctx, log, &res)
	} else {
		log.Debug("sending disabled (dry run or paused)")
	}
	if r.cfg.MarkRead {
		for _, p := range ready {
			r.markRead(ctx, p)
		}
	}

	// What is in each mailbox right now, so cleanup only forgets messages that
	// have left their mailbox (see Cleanup).
	r.present = presenceOf(r, ready)
	r.maybeCleanup(ctx, log)
	r.refreshAlerts(ctx, log)

	if len(srcErrs) == 0 {
		_ = r.box.SetMeta(ctx, MetaLastCycleOK, fmt.Sprint(r.clock.Now().UnixMilli()))
	}
	log.Info("cycle done",
		"found", res.found, "added", res.added, "skipped", res.skipped,
		"sent", res.sent, "retried", res.retried, "failed", res.failed,
		"sources_failed", len(srcErrs),
		"duration_ms", r.clock.Now().Sub(start).Milliseconds())
	return joinErrs(srcErrs)
}

// joinErrs returns nil, the single error unchanged, or all of them joined.
func joinErrs(errs []error) error {
	if len(errs) == 1 {
		return errs[0]
	}
	return errors.Join(errs...)
}

// poll takes one source's snapshot and checks its baseline. A refused login
// raises that source's login alert and any other failure its not-answering
// alert, each cleared by the next good snapshot; the failure is returned
// wrapped with the source and label, for the Runner to log once.
func (r *Relay) poll(ctx context.Context, cycleLog *slog.Logger, src Source) (polled, error) {
	log := cycleLog.With("source", string(src.Kind), "mailbox", src.Label)
	authKey, downKey := SourceAuthAlertKey(src.Kind), SourceDownAlertKey(src.Kind)

	r.touch()
	snap, err := src.Mail.Snapshot(ctx)
	r.touch()
	if err != nil {
		// Auth means every attempt will fail the same way until the credential
		// is fixed: alert, so it is not only in the log.
		switch {
		case apperr.Is(err, apperr.Auth):
			r.alerts.Clear(downKey) // it answered; the login is the problem
			r.alerts.Raise(authKey, AlertError, loginAlertMessage(src, err))
		case ctx.Err() == nil: // not our own shutdown
			r.alerts.Raise(downKey, AlertWarn, fmt.Sprintf(
				"%s is not answering for mailbox %s: its voicemails are not collected until it is back. Run `vm-relay check` if this lasts.",
				src.Kind.Display(), src.Label))
		}
		return polled{}, apperr.Wrap(fmt.Sprintf("app.RunCycle: snapshot %s mailbox %s", src.Kind, src.Label), err)
	}
	r.alerts.Clear(authKey)
	r.alerts.Clear(downKey)
	// Heartbeat for the dashboard (ignore write errors: it is only a display aid).
	if key := loginMetaKey(src.Kind); key != "" {
		_ = r.box.SetMeta(ctx, key, fmt.Sprint(r.clock.Now().UnixMilli()))
	}
	log.Info("mailbox snapshot", "uidvalidity", snap.UIDValidity, "messages", len(snap.UIDs))

	firstRun, changed, err := r.checkIntegrity(ctx, log, src, snap)
	if err != nil {
		return polled{}, err
	}
	return polled{src: src, log: log, snap: snap, firstRun: firstRun, changed: changed}, nil
}

// loginAlertMessage is the banner for a refused login. An expired password gets
// its own wording, because the fix is not in .env: the office has to set a new
// password in the account's web self-care first.
func loginAlertMessage(src Source, err error) string {
	var locked *LoginLockedError
	if errors.As(err, &locked) {
		return fmt.Sprintf(
			"%s has locked the login of account %s (mailbox %s) after too many attempts: its voicemails are not being collected. "+
				"vm-relay tries again by itself, at most once an hour. If it lasts, ask the provider to unlock the account.",
			src.Kind.Display(), locked.Account, src.Label)
	}
	var expired *PasswordExpiredError
	if !errors.As(err, &expired) {
		return fmt.Sprintf(
			"%s login refused for mailbox %s: its voicemails are not being collected. Fix the credentials in .env.",
			src.Kind.Display(), src.Label)
	}
	msg := fmt.Sprintf(
		"%s password has expired for mailbox %s: its voicemails are not being collected. "+
			"Sign in to the web self-care for account %s at %s and set a new password.",
		src.Kind.Display(), src.Label, expired.Account, expired.Portal)
	if expired.Setting != "" {
		msg += fmt.Sprintf(" Then put the new password in %s in .env and restart the service.", expired.Setting)
	}
	return msg
}

// loginMetaKey is the dashboard heartbeat key for a source.
func loginMetaKey(kind SourceKind) string {
	switch kind {
	case SourceAvaya:
		return MetaLastAvayaLogin
	case SourcePorta:
		return MetaLastPortaLogin
	default:
		return ""
	}
}

// baselineKey is the meta key holding a source's UIDVALIDITY baseline. Avaya
// keeps the original key so existing installs keep their baseline.
func baselineKey(src Source) string {
	if src.Kind == SourceAvaya {
		return "uidvalidity:" + src.Label
	}
	return "uidvalidity:" + string(src.Kind) + ":" + src.Label
}

// checkIntegrity compares the mailbox's UIDVALIDITY with the stored baseline.
// Returns firstRun=true when no baseline existed yet (so harvest applies the
// cutover policy), and changed=true when the baseline differs; the caller then
// raises the Integrity alert and pauses.
// Ref: RFC 3501 §2.3.1.1 — a changed UIDVALIDITY means UIDs were reassigned, so
// our stored UIDs no longer identify the same messages.
func (r *Relay) checkIntegrity(ctx context.Context, log *slog.Logger, src Source, snap Snapshot) (firstRun, changed bool, err error) {
	key := baselineKey(src)
	stored, ok, err := r.box.Meta(ctx, key)
	if err != nil {
		return false, false, apperr.Wrap("app.checkIntegrity: read baseline", err)
	}
	if !ok {
		// First run for this mailbox: record the baseline now. Harvest will apply
		// the cutover policy to the messages already present.
		if err := r.box.SetMeta(ctx, key, fmt.Sprint(snap.UIDValidity)); err != nil {
			return false, false, apperr.Wrap("app.checkIntegrity: set baseline", err)
		}
		log.Info("first run: baseline established", "uidvalidity", snap.UIDValidity)
		return true, false, nil
	}
	if stored != fmt.Sprint(snap.UIDValidity) {
		log.Error("UIDVALIDITY changed", "old", stored, "new", snap.UIDValidity)
		r.alerts.Raise(AlertKeyUIDValidity, AlertError,
			fmt.Sprintf("%s mailbox %s changed (UIDVALIDITY %s→%d): sending paused. Acknowledge in the UI after checking for real new messages.",
				src.Kind.Display(), src.Label, stored, snap.UIDValidity))
		return false, true, nil
	}
	return false, false, nil
}

// updateIntegrityAlert clears the mailbox-changed alert once every source that
// answered matches its baseline again.
//
// Why only then: with several sources, one that always matches (PortaSwitch has
// no UIDVALIDITY) must not clear the alert another source just raised.
func (r *Relay) updateIntegrityAlert(ready []polled) {
	for _, p := range ready {
		if p.changed {
			return
		}
	}
	r.alerts.Clear(AlertKeyUIDValidity)
}

// harvest records every UID of one source not already in the outbox.
func (r *Relay) harvest(ctx context.Context, p polled, res *cycleResult) {
	now := r.clock.Now()
	present := make(map[string]bool, len(p.snap.UIDs))
	for _, uid := range p.snap.UIDs {
		r.touch()
		res.found++
		id := ExternalID(p.src.Kind, r.cfg.SiteName, p.src.Label, p.snap.UIDValidity, uid)
		present[id] = true
		known, err := r.box.Known(ctx, p.src.Label, p.snap.UIDValidity, uid)
		if err != nil {
			// A read failure on one UID must not skip the rest silently.
			p.log.Error("outbox lookup failed", "uid", uid, "err", apperr.Wrap("Known", err).Error())
			continue
		}
		if known || r.unreadable.skip(id, now) {
			continue
		}
		err = r.harvestOne(ctx, p, uid, res)
		switch {
		case err == nil:
			if r.unreadable.recovered(id) {
				p.log.Info("previously unreadable message read", "uid", uid, "external_id", id)
			}
		case apperr.Is(err, apperr.Permanent):
			// Retrying next cycle cannot help: log it once, show it in the UI, and
			// try again hourly in case the cause is fixed on the server.
			if r.unreadable.failed(p.src, id, uid, permanentReason(err), now) {
				p.log.Error("harvest failed; retrying hourly", "uid", uid, "external_id", id,
					"kind", apperr.KindOf(err).String(), "err", err.Error())
			} else {
				logRetry(p.log, uid, id, err)
			}
		default:
			// Transient: logged with the full chain and retried next cycle, because
			// the message is still not in the outbox.
			p.log.Error("harvest failed", "uid", uid, "kind", apperr.KindOf(err).String(),
				"err", err.Error())
		}
	}
	r.unreadable.forgetMissing(p.src, present)
	r.unreadable.refreshAlert(r.alerts)
}

// permanentReason is the innermost cause of err, short enough for a banner.
func permanentReason(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && i+2 < len(msg) {
		msg = msg[i+2:]
	}
	if len(msg) > 120 {
		msg = msg[:120] + "…"
	}
	return msg
}

func (r *Relay) harvestOne(ctx context.Context, p polled, uid uint32, res *cycleResult) error {
	msg, err := p.src.Mail.Fetch(ctx, uid)
	if err != nil {
		return apperr.Wrap(fmt.Sprintf("app.harvestOne: fetch uid %d", uid), err)
	}

	id := ExternalID(p.src.Kind, r.cfg.SiteName, p.src.Label, p.snap.UIDValidity, uid)
	if err := r.audio.Save(id, msg.WAV); err != nil {
		return apperr.New(apperr.Internal, "app.harvestOne: save audio", err)
	}

	state := StateNew
	reason := "new"
	if p.firstRun {
		if skip, why := r.cutoverSkips(msg.ReceivedAt); skip {
			state = StateSkipped
			reason = why
		}
	}

	v := Voicemail{
		ExternalID:      id,
		Mailbox:         p.src.Label,
		UIDValidity:     p.snap.UIDValidity,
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
		p.log.Info("message skipped at cutover", "uid", uid, "external_id", id, "reason", reason)
	} else {
		res.added++
		p.log.Info("new message found", "uid", uid, "external_id", id,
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
