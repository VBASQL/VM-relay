package app

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/vbasql/vm-relay/internal/apperr"
)

// Control is the set of operator actions the UI invokes. The Relay implements it
// so the web package depends on a small interface, not the whole Relay.
type Control interface {
	Pause(ctx context.Context, sourceIP string) error
	Resume(ctx context.Context, sourceIP string) error
	AcknowledgeMailboxChange(ctx context.Context, sourceIP string) error
	Resend(ctx context.Context, id, sourceIP string) error
	MarkSkipped(ctx context.Context, id, sourceIP string) error
	Paused(ctx context.Context) (bool, string)
}

// Pause stops sending until Resume. Safe to call when already paused.
func (r *Relay) Pause(ctx context.Context, sourceIP string) error {
	if err := r.box.SetMeta(ctx, metaSendPaused, "manual"); err != nil {
		return apperr.Wrap("app.Pause", err)
	}
	r.log.Info("sending paused", "action", "pause", "source_ip", sourceIP)
	return nil
}

// Resume clears a manual or auth pause and the auth alert, and puts messages
// that failed on 401/403 back in the queue.
//
// Why requeue them: a 401/403 says the token was wrong, not the message. Resume
// is the operator saying the token is fixed, so those messages should go out
// without a Resend each. Other failures (bad data, give-up) stay failed.
func (r *Relay) Resume(ctx context.Context, sourceIP string) error {
	if err := r.box.DeleteMeta(ctx, metaSendPaused); err != nil {
		return apperr.Wrap("app.Resume", err)
	}
	r.alerts.Clear(AlertKeyAuth)
	n, err := r.box.RequeueAuthFailed(ctx)
	if err != nil {
		return apperr.Wrap("app.Resume: requeue auth failures", err)
	}
	r.log.Info("sending resumed", "action", "resume", "source_ip", sourceIP, "requeued_auth_failed", n)
	return nil
}

// Paused reports whether sending is paused and why.
func (r *Relay) Paused(ctx context.Context) (bool, string) {
	reason, ok, err := r.box.Meta(ctx, metaSendPaused)
	if err != nil || !ok || reason == "" {
		return false, ""
	}
	return true, reason
}

// AcknowledgeMailboxChange re-baselines UIDVALIDITY to the mailbox's current
// value and clears the alert, after the operator has checked for real new
// messages. It takes a fresh snapshot so the baseline matches what is live now.
func (r *Relay) AcknowledgeMailboxChange(ctx context.Context, sourceIP string) error {
	snap, err := r.src.Snapshot(ctx)
	if err != nil {
		return apperr.Wrap("app.AcknowledgeMailboxChange: snapshot", err)
	}
	key := "uidvalidity:" + r.cfg.Mailbox
	if err := r.box.SetMeta(ctx, key, strconv.FormatUint(uint64(snap.UIDValidity), 10)); err != nil {
		return apperr.Wrap("app.AcknowledgeMailboxChange: set baseline", err)
	}
	r.alerts.Clear(AlertKeyUIDValidity)
	r.log.Info("mailbox change acknowledged", "action", "ack_uidvalidity",
		"uidvalidity", snap.UIDValidity, "source_ip", sourceIP)
	return nil
}

// Resend queues a message to be sent again, reusing its external_id so Lustigman
// updates the same record (03-Lustigman-Answers.md).
func (r *Relay) Resend(ctx context.Context, id, sourceIP string) error {
	if _, ok, err := r.box.Get(ctx, id); err != nil {
		return apperr.Wrap("app.Resend: get", err)
	} else if !ok {
		return apperr.New(apperr.Permanent, "app.Resend", fmt.Errorf("unknown external_id %q", id))
	}
	if err := r.box.Requeue(ctx, id); err != nil {
		return apperr.Wrap("app.Resend: requeue", err)
	}
	r.log.Info("message requeued", "action", "resend", "external_id", id, "source_ip", sourceIP)
	return nil
}

// MarkSkipped marks a message skipped so it is not sent automatically.
func (r *Relay) MarkSkipped(ctx context.Context, id, sourceIP string) error {
	if err := r.box.MarkSkipped(ctx, id); err != nil {
		return apperr.Wrap("app.MarkSkipped", err)
	}
	r.log.Info("message marked skipped", "action", "mark_skipped", "external_id", id, "source_ip", sourceIP)
	return nil
}

// Log exposes the logger for callers that share it (e.g. the UI action log).
func (r *Relay) Log() *slog.Logger { return r.log }
