package outbox

import (
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	// modernc.org/sqlite registers the pure-Go "sqlite" driver (no cgo).
	_ "modernc.org/sqlite"

	"github.com/vbasql/vm-relay/internal/app"
)

// Store is the SQLite-backed outbox. It implements app.Outbox.
type Store struct {
	db  *sql.DB
	log *slog.Logger
}

// Open opens (creating if needed) the outbox database under dir and applies the
// schema. WAL mode and a busy timeout let the UI read while the cycle writes.
func Open(dir string, log *slog.Logger) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("outbox.Open: create data dir %s: %w", dir, err)
	}
	path := filepath.Join(dir, "outbox.sqlite3")
	// _pragma options are applied on every connection by the modernc driver.
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("outbox.Open: %w", err)
	}
	// One writer at a time avoids SQLITE_BUSY under the single cycle goroutine plus
	// UI readers; WAL still allows concurrent reads.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, log: log}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("outbox.Close: %w", err)
	}
	return nil
}

const schema = `
CREATE TABLE IF NOT EXISTS messages (
  external_id      TEXT PRIMARY KEY,
  mailbox          TEXT NOT NULL,
  uidvalidity      INTEGER NOT NULL,
  uid              INTEGER NOT NULL,
  received_at      TEXT NOT NULL,
  caller_name      TEXT NOT NULL DEFAULT '',
  caller_number    TEXT NOT NULL DEFAULT '',
  duration_seconds INTEGER NOT NULL DEFAULT 0,
  audio_filename   TEXT NOT NULL DEFAULT '',
  audio_format     TEXT NOT NULL DEFAULT '',
  audio_bytes      INTEGER NOT NULL DEFAULT 0,
  raw_headers      TEXT NOT NULL DEFAULT '',
  state            TEXT NOT NULL,
  attempts         INTEGER NOT NULL DEFAULT 0,
  next_retry_at    TEXT NOT NULL DEFAULT '',
  first_seen_at    TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  delivered_at     TEXT NOT NULL DEFAULT '',
  last_error       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_messages_state    ON messages(state);
CREATE INDEX IF NOT EXISTS idx_messages_received ON messages(received_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_uid ON messages(mailbox, uidvalidity, uid);

CREATE TABLE IF NOT EXISTS attempts (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  external_id TEXT NOT NULL,
  at          TEXT NOT NULL,
  http_status INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  err         TEXT NOT NULL DEFAULT '',
  new_state   TEXT NOT NULL DEFAULT '',
  next_retry  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_attempts_external ON attempts(external_id, at);

CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
`

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("outbox.migrate: %w", err)
	}
	// Columns added after the first release. Each is added once, in place, so an
	// existing outbox keeps all its rows (v1.2: marked_read_at).
	for _, c := range []struct{ name, ddl string }{
		{"marked_read_at", `ALTER TABLE messages ADD COLUMN marked_read_at TEXT NOT NULL DEFAULT ''`},
	} {
		has, err := s.hasColumn("messages", c.name)
		if err != nil {
			return fmt.Errorf("outbox.migrate: %w", err)
		}
		if !has {
			if _, err := s.db.Exec(c.ddl); err != nil {
				return fmt.Errorf("outbox.migrate: add %s: %w", c.name, err)
			}
		}
	}
	return nil
}

// hasColumn reports whether table has a column called name.
func (s *Store) hasColumn(table, name string) (bool, error) {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, fmt.Errorf("table info %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			return false, fmt.Errorf("table info %s: %w", table, err)
		}
		if col == name {
			return true, nil
		}
	}
	return false, rows.Err()
}

// timeLayout is the stored time format: RFC3339 in UTC.
const timeLayout = time.RFC3339

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeLayout)
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// scanMessage reads one row into a Voicemail. The column order must match
// messageColumns.
const messageColumns = `external_id, mailbox, uidvalidity, uid, received_at,
	caller_name, caller_number, duration_seconds, audio_filename, audio_format,
	audio_bytes, raw_headers, state, attempts, next_retry_at, first_seen_at,
	updated_at, delivered_at, last_error`

type scanner interface{ Scan(dest ...any) error }

func scanMessage(row scanner) (app.Voicemail, error) {
	var v app.Voicemail
	var received, nextRetry, firstSeen, updated, delivered string
	var state string
	if err := row.Scan(
		&v.ExternalID, &v.Mailbox, &v.UIDValidity, &v.UID, &received,
		&v.CallerName, &v.CallerNumber, &v.DurationSeconds, &v.AudioFilename, &v.AudioFormat,
		&v.AudioBytes, &v.RawHeaders, &state, &v.Attempts, &nextRetry, &firstSeen,
		&updated, &delivered, &v.LastError,
	); err != nil {
		return app.Voicemail{}, fmt.Errorf("scan message: %w", err)
	}
	v.State = app.State(state)
	v.ReceivedAt = parseTime(received)
	v.NextRetryAt = parseTime(nextRetry)
	v.FirstSeenAt = parseTime(firstSeen)
	v.UpdatedAt = parseTime(updated)
	v.DeliveredAt = parseTime(delivered)
	return v, nil
}

// ensure Store satisfies the port.
var _ app.Outbox = (*Store)(nil)
