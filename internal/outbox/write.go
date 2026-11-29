package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
)

// Add inserts a new row. INSERT OR IGNORE makes it idempotent on external_id, so
// re-adding after a crash is a no-op rather than a duplicate or an error.
func (s *Store) Add(ctx context.Context, v app.Voicemail) error {
	const q = `INSERT OR IGNORE INTO messages (
		external_id, mailbox, uidvalidity, uid, received_at, caller_name, caller_number,
		duration_seconds, audio_filename, audio_format, audio_bytes, raw_headers,
		state, attempts, next_retry_at, first_seen_at, updated_at, delivered_at, last_error
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	_, err := s.db.ExecContext(ctx, q,
		v.ExternalID, v.Mailbox, v.UIDValidity, v.UID, fmtTime(v.ReceivedAt),
		v.CallerName, v.CallerNumber, v.DurationSeconds, v.AudioFilename, v.AudioFormat,
		v.AudioBytes, v.RawHeaders, string(v.State), v.Attempts, fmtTime(v.NextRetryAt),
		fmtTime(v.FirstSeenAt), fmtTime(v.UpdatedAt), fmtTime(v.DeliveredAt), v.LastError,
	)
	if err != nil {
		return apperr.New(apperr.Integrity, "outbox.Add", fmt.Errorf("insert %s: %w", v.ExternalID, err))
	}
	return nil
}

// RecordAttempt appends an attempt and updates the message row in one
// transaction, so an observer never sees the attempt without the new state.
func (s *Store) RecordAttempt(ctx context.Context, id string, a app.Attempt) error {
	const op = "outbox.RecordAttempt"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return apperr.New(apperr.Integrity, op, fmt.Errorf("begin: %w", err))
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO attempts (external_id, at, http_status, duration_ms, err, new_state, next_retry)
		 VALUES (?,?,?,?,?,?,?)`,
		id, fmtTime(a.At), a.HTTPStatus, a.DurationMS, a.Err, string(a.NewState), fmtTime(a.NextRetry),
	); err != nil {
		return apperr.New(apperr.Integrity, op, fmt.Errorf("insert attempt %s: %w", id, err))
	}

	delivered := ""
	if a.NewState == app.StateDelivered {
		delivered = fmtTime(a.At)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE messages
		   SET state=?, attempts=attempts+1, next_retry_at=?, last_error=?, updated_at=?,
		       delivered_at=CASE WHEN ?<>'' THEN ? ELSE delivered_at END
		 WHERE external_id=?`,
		string(a.NewState), fmtTime(a.NextRetry), a.Err, fmtTime(a.At),
		delivered, delivered, id,
	); err != nil {
		return apperr.New(apperr.Integrity, op, fmt.Errorf("update %s: %w", id, err))
	}

	if err := tx.Commit(); err != nil {
		return apperr.New(apperr.Integrity, op, fmt.Errorf("commit %s: %w", id, err))
	}
	return nil
}

// ResumeRetrying sets next_retry_at to now for retrying rows still waiting,
// skipping rows whose latest attempt was a 429: the server asked those to slow
// down, and another message succeeding does not cancel that.
func (s *Store) ResumeRetrying(ctx context.Context, now time.Time) (int, error) {
	ts := fmtTime(now)
	res, err := s.db.ExecContext(ctx,
		`UPDATE messages SET next_retry_at=?
		  WHERE state=? AND next_retry_at>?
		    AND COALESCE((SELECT a.http_status FROM attempts a
		                   WHERE a.external_id = messages.external_id
		                   ORDER BY a.id DESC LIMIT 1), 0) <> 429`,
		ts, string(app.StateRetrying), ts)
	if err != nil {
		return 0, apperr.New(apperr.Integrity, "outbox.ResumeRetrying", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, apperr.New(apperr.Integrity, "outbox.ResumeRetrying", fmt.Errorf("rows affected: %w", err))
	}
	return int(n), nil
}

// RequeueAuthFailed moves failed rows whose latest attempt got 401/403 back to
// new, like Requeue does for one row. Their attempt history is kept.
func (s *Store) RequeueAuthFailed(ctx context.Context) (int, error) {
	const op = "outbox.RequeueAuthFailed"
	res, err := s.db.ExecContext(ctx,
		`UPDATE messages SET state=?, updated_at=?, next_retry_at='', last_error=''
		  WHERE state=?
		    AND COALESCE((SELECT a.http_status FROM attempts a
		                   WHERE a.external_id = messages.external_id
		                   ORDER BY a.id DESC LIMIT 1), 0) IN (401, 403)`,
		string(app.StateNew), fmtTime(time.Now()), string(app.StateFailed))
	if err != nil {
		return 0, apperr.New(apperr.Integrity, op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, apperr.New(apperr.Integrity, op, fmt.Errorf("rows affected: %w", err))
	}
	return int(n), nil
}

// Requeue moves a row back to new and clears its retry time so it sends next
// cycle. Used by the UI Resend action; it keeps the attempt history.
func (s *Store) Requeue(ctx context.Context, id string) error {
	return s.setState(ctx, "outbox.Requeue", id, app.StateNew, true)
}

// MarkSkipped sets a row to skipped so it is not sent automatically.
func (s *Store) MarkSkipped(ctx context.Context, id string) error {
	return s.setState(ctx, "outbox.MarkSkipped", id, app.StateSkipped, false)
}

func (s *Store) setState(ctx context.Context, op, id string, state app.State, clearRetry bool) error {
	q := `UPDATE messages SET state=?, updated_at=? WHERE external_id=?`
	args := []any{string(state), fmtTime(time.Now()), id}
	if clearRetry {
		q = `UPDATE messages SET state=?, updated_at=?, next_retry_at='', last_error='' WHERE external_id=?`
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return apperr.New(apperr.Integrity, op, fmt.Errorf("update %s: %w", id, err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.New(apperr.Permanent, op, fmt.Errorf("no such message %s", id))
	}
	return nil
}

// SetMeta writes a key/value pair.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	if err != nil {
		return apperr.New(apperr.Integrity, "outbox.SetMeta", fmt.Errorf("set %s: %w", key, err))
	}
	return nil
}

// DeleteMeta removes a key. Removing a missing key is not an error.
func (s *Store) DeleteMeta(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM meta WHERE key=?`, key); err != nil {
		return apperr.New(apperr.Integrity, "outbox.DeleteMeta", fmt.Errorf("delete %s: %w", key, err))
	}
	return nil
}

// PurgeHistory removes finished rows (delivered/failed/skipped) whose updated_at
// is older than before, and their attempts. Undelivered rows (new/retrying) are
// never purged. Returns how many messages were removed.
func (s *Store) PurgeHistory(ctx context.Context, before time.Time) (int, error) {
	const op = "outbox.PurgeHistory"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, apperr.New(apperr.Integrity, op, fmt.Errorf("begin: %w", err))
	}
	defer func() { _ = tx.Rollback() }()

	cutoff := fmtTime(before)
	const cond = `state IN ('delivered','failed','skipped') AND updated_at < ? AND updated_at <> ''`
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM attempts WHERE external_id IN (SELECT external_id FROM messages WHERE `+cond+`)`,
		cutoff); err != nil {
		return 0, apperr.New(apperr.Integrity, op, fmt.Errorf("delete attempts: %w", err))
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE `+cond, cutoff)
	if err != nil {
		return 0, apperr.New(apperr.Integrity, op, fmt.Errorf("delete messages: %w", err))
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, apperr.New(apperr.Integrity, op, fmt.Errorf("commit: %w", err))
	}
	return int(n), nil
}
