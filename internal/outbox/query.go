package outbox

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
)

// Filter narrows a message list for the UI Messages page.
type Filter struct {
	State  app.State // empty means any
	From   time.Time // received_at >= From, if set
	To     time.Time // received_at <= To, if set
	Number string    // substring match on caller_number, if set
	Limit  int       // 0 means a default cap
}

// List returns messages matching the filter, newest received first.
func (s *Store) List(ctx context.Context, f Filter) ([]app.Voicemail, error) {
	var where []string
	var args []any
	if f.State != "" {
		where = append(where, "state=?")
		args = append(args, string(f.State))
	}
	if !f.From.IsZero() {
		where = append(where, "received_at>=?")
		args = append(args, fmtTime(f.From))
	}
	if !f.To.IsZero() {
		where = append(where, "received_at<=?")
		args = append(args, fmtTime(f.To))
	}
	if f.Number != "" {
		where = append(where, "caller_number LIKE ?")
		args = append(args, "%"+f.Number+"%")
	}
	limit := f.Limit
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	q := `SELECT ` + messageColumns + ` FROM messages`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY received_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, apperr.New(apperr.Integrity, "outbox.List", err)
	}
	return collect(rows)
}

// CountsSince returns the number of messages in each state whose received_at is
// at or after since. States with no rows are present with a zero count.
func (s *Store) CountsSince(ctx context.Context, since time.Time) (map[app.State]int, error) {
	counts := map[app.State]int{
		app.StateNew: 0, app.StateDelivered: 0, app.StateRetrying: 0,
		app.StateFailed: 0, app.StateSkipped: 0,
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT state, COUNT(*) FROM messages WHERE received_at>=? GROUP BY state`, fmtTime(since))
	if err != nil {
		return nil, apperr.New(apperr.Integrity, "outbox.CountsSince", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, apperr.New(apperr.Integrity, "outbox.CountsSince", fmt.Errorf("scan: %w", err))
		}
		counts[app.State(state)] = n
	}
	return counts, rowsErr(rows)
}

// Attempts returns the delivery attempts for one message, newest first.
func (s *Store) Attempts(ctx context.Context, id string) ([]app.Attempt, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT at, http_status, duration_ms, err, new_state, next_retry
		   FROM attempts WHERE external_id=? ORDER BY at DESC, id DESC`, id)
	if err != nil {
		return nil, apperr.New(apperr.Integrity, "outbox.Attempts", err)
	}
	defer func() { _ = rows.Close() }()
	var out []app.Attempt
	for rows.Next() {
		var a app.Attempt
		var at, newState, nextRetry string
		if err := rows.Scan(&at, &a.HTTPStatus, &a.DurationMS, &a.Err, &newState, &nextRetry); err != nil {
			return nil, apperr.New(apperr.Integrity, "outbox.Attempts", fmt.Errorf("scan: %w", err))
		}
		a.At = parseTime(at)
		a.NewState = app.State(newState)
		a.NextRetry = parseTime(nextRetry)
		out = append(out, a)
	}
	return out, rowsErr(rows)
}
