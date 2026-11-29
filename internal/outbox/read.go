package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
)

// Known reports whether this mailbox/validity/uid is already recorded.
func (s *Store) Known(ctx context.Context, mailbox string, validity, uid uint32) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM messages WHERE mailbox=? AND uidvalidity=? AND uid=?`,
		mailbox, validity, uid).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, apperr.New(apperr.Integrity, "outbox.Known", err)
	default:
		return true, nil
	}
}

// Due returns rows ready to send now: state new, or retrying with next_retry_at
// at or before now. Oldest received first, up to limit.
func (s *Store) Due(ctx context.Context, now time.Time, limit int) ([]app.Voicemail, error) {
	q := `SELECT ` + messageColumns + ` FROM messages
	      WHERE state=? OR (state=? AND next_retry_at<>'' AND next_retry_at<=?)
	      ORDER BY received_at ASC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, app.StateNew, app.StateRetrying, fmtTime(now), limit)
	if err != nil {
		return nil, apperr.New(apperr.Integrity, "outbox.Due", err)
	}
	return collect(rows)
}

// Get returns one row by external_id.
func (s *Store) Get(ctx context.Context, id string) (app.Voicemail, bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE external_id=?`, id)
	v, err := scanMessage(row)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return app.Voicemail{}, false, nil
	case err != nil:
		return app.Voicemail{}, false, apperr.New(apperr.Integrity, "outbox.Get", err)
	default:
		return v, true, nil
	}
}

// LastSuccess returns the most recent delivery time.
func (s *Store) LastSuccess(ctx context.Context) (time.Time, bool, error) {
	var val sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT MAX(delivered_at) FROM messages WHERE state=? AND delivered_at<>''`,
		app.StateDelivered).Scan(&val)
	if err != nil {
		return time.Time{}, false, apperr.New(apperr.Integrity, "outbox.LastSuccess", err)
	}
	if !val.Valid || val.String == "" {
		return time.Time{}, false, nil
	}
	return parseTime(val.String), true, nil
}

// CountState returns how many rows are in the given state.
func (s *Store) CountState(ctx context.Context, state app.State) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE state=?`, string(state)).Scan(&n); err != nil {
		return 0, apperr.New(apperr.Integrity, "outbox.CountState", err)
	}
	return n, nil
}

// DeliveryInfo returns state and delivered time for the given ids. Ids are
// chunked to stay within SQLite's parameter limit.
func (s *Store) DeliveryInfo(ctx context.Context, ids []string) (map[string]app.DeliveryInfo, error) {
	out := make(map[string]app.DeliveryInfo, len(ids))
	const chunk = 400
	for start := 0; start < len(ids); start += chunk {
		end := min(start+chunk, len(ids))
		batch := ids[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx,
			`SELECT external_id, state, delivered_at FROM messages WHERE external_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, apperr.New(apperr.Integrity, "outbox.DeliveryInfo", err)
		}
		if err := scanDeliveryInfo(rows, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func scanDeliveryInfo(rows *sql.Rows, out map[string]app.DeliveryInfo) error {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, state, delivered string
		if err := rows.Scan(&id, &state, &delivered); err != nil {
			return apperr.New(apperr.Integrity, "outbox.DeliveryInfo", fmt.Errorf("scan: %w", err))
		}
		out[id] = app.DeliveryInfo{State: app.State(state), DeliveredAt: parseTime(delivered)}
	}
	return rowsErr(rows)
}

// Meta reads a key; ok is false if absent.
func (s *Store) Meta(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&val)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, apperr.New(apperr.Integrity, "outbox.Meta", err)
	default:
		return val, true, nil
	}
}

func collect(rows *sql.Rows) ([]app.Voicemail, error) {
	defer func() { _ = rows.Close() }()
	var out []app.Voicemail
	for rows.Next() {
		v, err := scanMessage(rows)
		if err != nil {
			return nil, apperr.New(apperr.Integrity, "outbox.collect", err)
		}
		out = append(out, v)
	}
	return out, rowsErr(rows)
}

func rowsErr(rows *sql.Rows) error {
	if err := rows.Err(); err != nil {
		return apperr.New(apperr.Integrity, "outbox.rows", err)
	}
	return nil
}
