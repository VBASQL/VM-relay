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

// SourceKind names where a voicemail came from. It is the first part of the
// external_id and the "source" field on every log line about a mailbox.
type SourceKind string

// Source kinds. The set is closed.
const (
	SourceAvaya SourceKind = "avaya" // Avaya IP Office Voicemail Pro over IMAP
	SourcePorta SourceKind = "porta" // PortaSwitch (e.g. Telinta) over the PortaBilling API
)

// Display is the name shown in alerts.
func (k SourceKind) Display() string {
	switch k {
	case SourceAvaya:
		return "Avaya"
	case SourcePorta:
		return "PortaSwitch"
	default:
		return string(k)
	}
}

// Source is one mailbox the relay harvests: where it lives and the label its
// voicemails carry (stored on each row and sent to the API as "mailbox").
type Source struct {
	Kind  SourceKind
	Label string
	Mail  MailSource
}

// Snapshot is a read-only view of the mailbox at one moment.
type Snapshot struct {
	// UIDValidity changes only when the mailbox is rebuilt (RFC 3501 §2.3.1.1).
	// A source with no such value (PortaSwitch) reports 0, which never changes.
	// IMAP requires a nonzero UIDVALIDITY, so a 0 row can never collide with an
	// Avaya row in the outbox even when both sources share a label.
	UIDValidity uint32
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
	MaxSendsPerMin   int
	SendEnabled      bool
	Cutover          CutoverPolicy
	RetryGiveUp      time.Duration
	AudioKeep        time.Duration
	AudioMaxBytes    int64
	HistoryKeep      time.Duration
	DiskMinFreeBytes int64
	AlertNoSuccess   time.Duration
	// BacklogCount raises the backlog alert when this many voicemails are
	// waiting to be delivered (0 = never).
	BacklogCount int
	// MarkRead marks each voicemail read in its mailbox once the API has
	// accepted it, so mailbox housekeeping (which deletes only read messages)
	// can clear it. Off by default: it turns the message-waiting light off.
	MarkRead bool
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
	MetaLastPortaLogin = "last_porta_login"
	MetaLastCycleOK    = "last_cycle_ok"
)

// ExternalID builds the stable idempotency key. Retries always reuse it, so
// Lustigman can ignore repeats (03-Lustigman-Answers.md).
// Format: <source>:<site>:<mailbox>:<uidvalidity>:<uid>, e.g.
// avaya:hf-main:200:1700000000:42 or porta:hf-main:200:0:42.
func ExternalID(kind SourceKind, site, mailbox string, validity, uid uint32) string {
	return fmt.Sprintf("%s:%s:%s:%d:%d", kind, site, mailbox, validity, uid)
}
