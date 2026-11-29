package app

import (
	"fmt"
	"time"
)

// State is a voicemail's place in the delivery lifecycle (01-Plan.md §Message states).
type State string

// Delivery states. The set is closed.
const (
	StateNew       State = "new"       // found, not yet sent
	StateDelivered State = "delivered" // API returned 2xx or 409
	StateRetrying  State = "retrying"  // transient failure; will retry with backoff
	StateFailed    State = "failed"    // permanent 4xx, or gave up after RETRY_GIVE_UP_HOURS
	StateSkipped   State = "skipped"   // present at cutover; can be sent manually from the UI
)

// Valid reports whether s is a known state.
func (s State) Valid() bool {
	switch s {
	case StateNew, StateDelivered, StateRetrying, StateFailed, StateSkipped:
		return true
	default:
		return false
	}
}

// Snapshot is a read-only view of the mailbox at one moment.
type Snapshot struct {
	UIDValidity uint32   // changes only when the mailbox is rebuilt (RFC 3501 §2.3.1.1)
	UIDs        []uint32 // every message UID currently present, ascending
}

// RawMessage is a fetched voicemail, already parsed from its MIME form by the
// mail source. The app never parses MIME itself; the Avaya adapter does, because
// the caller-ID quirks are Avaya-specific.
type RawMessage struct {
	UID             uint32
	ReceivedAt      time.Time
	CallerName      string
	CallerNumber    string
	DurationSeconds int
	AudioFilename   string
	AudioFormat     string // as recorded: pcm, ulaw, alaw
	WAV             []byte // the raw WAV bytes exactly as recorded
	RawHeaders      string // for the UI message-details page
}

// Voicemail is the durable outbox record. The audio itself is stored separately
// by the AudioStore, keyed by ExternalID, so metadata survives after the audio
// is cleaned up.
type Voicemail struct {
	ExternalID      string
	Mailbox         string
	UIDValidity     uint32
	UID             uint32
	ReceivedAt      time.Time
	CallerName      string
	CallerNumber    string
	DurationSeconds int
	AudioFilename   string
	AudioFormat     string
	AudioBytes      int64
	RawHeaders      string

	State       State
	Attempts    int
	NextRetryAt time.Time // when State == retrying
	FirstSeenAt time.Time
	UpdatedAt   time.Time
	DeliveredAt time.Time
	LastError   string // the full wrapped chain of the most recent failure
}

// Attempt records one delivery try for the history on the details page.
type Attempt struct {
	At         time.Time
	HTTPStatus int
	DurationMS int64
	Err        string // redacted, full chain; empty on success
	NewState   State
	NextRetry  time.Time
}

// Result is what the Uploader reports back.
type Result struct {
	HTTPStatus int
	DurationMS int64
	Body       string // first 500 chars of the response, for diagnostics
	// RetryAfter is the server's Retry-After on a 429/503 (0 when absent). The
	// relay waits at least this long before the next attempt.
	RetryAfter time.Duration
}

// CleanupReport summarises one storage cleanup pass for logging.
type CleanupReport struct {
	FilesDeleted       int
	BytesFreed         int64
	FolderBytes        int64
	UndeliveredKept    int
	UndeliveredBytes   int64
	OverCapUndelivered bool // undelivered copies alone exceed the cap: raise an alert
}

// Settings are just the values the cycle logic needs, decoupled from the full
// Config so app has no config dependency.
type Settings struct {
	SiteName         string
	Mailbox          string
	MaxSendsPerMin   int
	SendEnabled      bool
	Cutover          CutoverPolicy
	RetryGiveUp      time.Duration
	AudioKeep        time.Duration
	AudioMaxBytes    int64
	HistoryKeep      time.Duration
	DiskMinFreeBytes int64
	AlertNoSuccess   time.Duration
}

// CutoverPolicy decides whether a message already in the mailbox at first run is
// sent or marked skipped.
type CutoverPolicy struct {
	Mode  CutoverMode
	Since time.Time
}

// CutoverMode mirrors config.CutoverMode without importing config.
type CutoverMode int

// Cutover modes.
const (
	CutoverNewOnly CutoverMode = iota
	CutoverAll
	CutoverSince
)

// Meta keys for dashboard heartbeats, stored as Unix milliseconds.
const (
	MetaLastAvayaLogin = "last_avaya_login"
	MetaLastCycleOK    = "last_cycle_ok"
)

// ExternalID builds the stable idempotency key. Retries always reuse it, so
// Lustigman can ignore repeats (03-Lustigman-Answers.md).
// Format: avaya:<site>:<mailbox>:<uidvalidity>:<uid>.
func ExternalID(site, mailbox string, validity, uid uint32) string {
	return fmt.Sprintf("avaya:%s:%s:%d:%d", site, mailbox, validity, uid)
}
