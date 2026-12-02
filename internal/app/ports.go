package app

import (
	"context"
	"time"
)

// MailSource lists and fetches voicemails without changing them, and, only when
// MARK_READ_AFTER_DELIVERY is on, marks delivered ones read.
//
// Why fetching never changes anything: Voicemail Pro treats "read" as "heard"
// and turns off the phone's message-waiting light, so a message is marked read
// only after the API has accepted it, never as a side effect of reading it.
// Every fetch uses BODY.PEEK.
// Ref: RFC 3501 §6.4.5 (BODY.PEEK), §6.4.6 (STORE), §2.3.1.1 (UIDVALIDITY).
type MailSource interface {
	// Snapshot opens the mailbox read-only and returns its UIDVALIDITY and all UIDs.
	Snapshot(ctx context.Context) (Snapshot, error)
	// Fetch downloads one message by UID with BODY.PEEK and parses it.
	Fetch(ctx context.Context, uid uint32) (RawMessage, error)
	// MarkRead marks the given messages read (\Seen). It must refuse, with an
	// Integrity error, if the mailbox's UIDVALIDITY is no longer validity, so a
	// rebuilt mailbox never has the wrong messages marked.
	MarkRead(ctx context.Context, validity uint32, uids []uint32) error
}

// Outbox is the durable record of every voicemail seen and its delivery state.
// It is the watermark: a UID not in the outbox is new.
type Outbox interface {
	// Known reports whether this mailbox/validity/uid is already recorded.
	Known(ctx context.Context, mailbox string, validity, uid uint32) (bool, error)
	// Add inserts a new row. Re-adding an existing ExternalID is a no-op, so a
	// crash between Save and Add never creates a duplicate on restart.
	Add(ctx context.Context, v Voicemail) error
	// Due returns rows ready to send now (new, or retrying with NextRetryAt<=now),
	// oldest first, up to limit.
	Due(ctx context.Context, now time.Time, limit int) ([]Voicemail, error)
	// RecordAttempt appends an attempt and updates the row's state, counter,
	// next-retry time, last error and delivered time atomically.
	RecordAttempt(ctx context.Context, id string, a Attempt) error
	// ResumeRetrying makes retrying rows due at now (their next retry was later),
	// except rows whose last attempt was rate-limited (HTTP 429), and returns how
	// many it moved. Used to catch up once the API is reachable again.
	ResumeRetrying(ctx context.Context, now time.Time) (int, error)
	// Get returns one row by ExternalID.
	Get(ctx context.Context, id string) (Voicemail, bool, error)
	// LastSuccess returns the time of the most recent delivery, for the no-success
	// alert.
	LastSuccess(ctx context.Context) (time.Time, bool, error)
	// CountState returns how many rows are in the given state, for alerts.
	CountState(ctx context.Context, state State) (int, error)
	// DeliveryInfo returns state and delivered time for the given ids, for cleanup.
	DeliveryInfo(ctx context.Context, ids []string) (map[string]DeliveryInfo, error)
	// PurgeCandidates returns up to limit delivered/failed/skipped rows not
	// updated since before. Undelivered rows are never candidates. The relay
	// purges only those whose message has left its mailbox (see Cleanup).
	PurgeCandidates(ctx context.Context, before time.Time, limit int) ([]string, error)
	// DeleteHistory removes the given rows and their attempts, returning how many.
	DeleteHistory(ctx context.Context, ids []string) (int, error)
	// PendingRead returns up to limit delivered rows of one source (by
	// external_id prefix "<kind>:<site>:<label>:") not yet marked read.
	PendingRead(ctx context.Context, idPrefix string, limit int) ([]Voicemail, error)
	// SetMarkedRead records that these rows need no marking any more (marked
	// read, or no longer in the mailbox).
	SetMarkedRead(ctx context.Context, ids []string, at time.Time) error
	// Meta reads a stored key (e.g. the UIDVALIDITY baseline, the pause flag).
	Meta(ctx context.Context, key string) (string, bool, error)
	// SetMeta writes a stored key.
	SetMeta(ctx context.Context, key, value string) error
	// DeleteMeta removes a stored key (e.g. clearing the pause flag).
	DeleteMeta(ctx context.Context, key string) error
	// Requeue moves a row back to new and clears its retry time, so it sends on
	// the next cycle. Used by the UI Resend action; works from any state.
	Requeue(ctx context.Context, id string) error
	// RequeueAuthFailed moves failed rows whose last attempt was HTTP 401/403
	// back to new, keeping their history, and returns how many. Used by Resume.
	RequeueAuthFailed(ctx context.Context) (int, error)
	// MarkSkipped sets a row to skipped. Used by the UI Mark skipped action.
	MarkSkipped(ctx context.Context, id string) error
}

// DeliveryInfo is the subset of a row cleanup needs.
type DeliveryInfo struct {
	State       State
	DeliveredAt time.Time
}

// Uploader delivers one voicemail to Lustigman's API.
type Uploader interface {
	// Upload posts the voicemail as multipart/form-data with the WAV in the audio
	// field. It converts to 16-bit PCM first when configured. It never follows
	// redirects. The returned error carries an apperr.Kind.
	Upload(ctx context.Context, v Voicemail, wav []byte) (Result, error)
}

// AudioStore keeps local WAV copies for playback in the UI and re-sending.
type AudioStore interface {
	Save(id string, wav []byte) error
	Load(id string) ([]byte, error)
	Delete(id string) error
	Exists(id string) (bool, error)
	// List returns every stored copy with its size and modification time.
	List() ([]StoredAudio, error)
	// FolderBytes is the total size of all copies, for the cap check.
	FolderBytes() (int64, error)
}

// StoredAudio describes one local WAV copy.
type StoredAudio struct {
	ID      string
	Bytes   int64
	ModTime time.Time
}

// Disk reports free space on the volume holding a path, so the cycle can warn
// before it runs out.
type Disk interface {
	FreeBytes(path string) (int64, error)
}

// Clock exists so tests can control time for retries and retention.
type Clock interface{ Now() time.Time }

// SystemClock is the real clock used in production.
type SystemClock struct{}

// Now returns the current time.
func (SystemClock) Now() time.Time { return time.Now() }
