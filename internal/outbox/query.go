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
	// Search matches a caller number, caller name or external_id substring
	// (case-insensitive), or an exact UID (all digits). One box in the UI, so an
	// operator can paste whatever they have: "558810",
	// "avaya:hf-main:200:1:558810", "porta:", a phone number or a name.
	Search string
	Limit  int // 0 means DefaultListLimit
}

// DefaultListLimit is how many rows the Messages page shows at first; Load more
// adds as many again, up to MaxListLimit.
const (
	DefaultListLimit = 500
	MaxListLimit     = 20000
)

// digitsOnly keeps the digits of s, for matching a formatted phone number.
func digitsOnly(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// likeEscape makes s a literal LIKE pattern fragment (escape char \).
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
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
		where = append(where, `caller_number LIKE ? ESCAPE '\'`)
		args = append(args, "%"+likeEscape(f.Number)+"%")
	}
	if f.Search != "" {
		pat := "%" + likeEscape(f.Search) + "%"
		cond := `(caller_number LIKE ? ESCAPE '\' OR external_id LIKE ? ESCAPE '\' OR caller_name LIKE ? ESCAPE '\'`
		args = append(args, pat, pat, pat)
		if digits := digitsOnly(f.Search); digits != "" && digits != f.Search {
			// "+1 (845) 774-7771" as shown on screen finds 18457747771.
			cond += ` OR caller_number LIKE ? ESCAPE '\'`
			args = append(args, "%"+digits+"%")
		}
		if allDigits(f.Search) {
			cond += ` OR uid=?`
			args = append(args, f.Search)
		}
		where = append(where, cond+")")
	}
	limit := f.Limit
	if limit <= 0 || limit > MaxListLimit+1 {
		limit = DefaultListLimit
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
