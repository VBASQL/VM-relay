package apperr

import "errors"

// Kind classifies a failure so callers can decide what to do without matching on
// error message text. The set is closed and maps directly to the behaviour table
// in 02-Build-Guide.md §Errors.
type Kind int

const (
	// Unknown is the zero value. It is treated like Internal: logged and retried,
	// never silently dropped.
	Unknown Kind = iota
	// Retryable means a transient failure: a timeout, a connection reset, an IMAP
	// drop, or an HTTP 429 or 5xx. The sender retries with growing delays.
	Retryable
	// Permanent means the message itself cannot be delivered: HTTP 400 or 422, a
	// missing WAV attachment, or audio over the size limit. The row is set to
	// failed and an alert is raised; retrying would never succeed.
	Permanent
	// Auth means a credential was refused: IMAP login rejected, or HTTP 401 or 403.
	// Sending pauses and a red banner is raised, because every message would fail
	// the same way until the operator fixes the credential.
	Auth
	// Config means an .env value is missing or invalid, or a certificate cannot be
	// read. The service refuses to start and lists every problem at once.
	Config
	// Integrity means the ground truth shifted under us: UIDVALIDITY changed (the
	// mailbox was rebuilt) or the outbox database is corrupt. Sending pauses until
	// an operator acknowledges it, so we never re-send the whole mailbox.
	Integrity
	// Internal means a bug or a recovered panic. It is logged with context and the
	// message is retried next cycle so one bad message cannot stop the service.
	Internal
)

// String returns the kind's name as it appears in logs and the UI.
func (k Kind) String() string {
	switch k {
	case Retryable:
		return "Retryable"
	case Permanent:
		return "Permanent"
	case Auth:
		return "Auth"
	case Config:
		return "Config"
	case Integrity:
		return "Integrity"
	case Internal:
		return "Internal"
	default:
		return "Unknown"
	}
}

// E is vm-relay's error: a kind for deciding what to do, an operation name for
// humans, and the wrapped cause so errors.Is and errors.As keep working.
//
// Ref: https://go.dev/blog/go1.13-errors
type E struct {
	Kind Kind
	Op   string // e.g. "sender.Upload"
	Err  error
}

// Error renders the operation and the cause. Callers above add their own Op with
// %w, so the full chain reads outermost-first.
func (e *E) Error() string {
	if e.Err == nil {
		return e.Op
	}
	return e.Op + ": " + e.Err.Error()
}

// Unwrap exposes the cause so errors.Is / errors.As traverse the chain.
func (e *E) Unwrap() error { return e.Err }

// New wraps cause with an operation name and a kind.
//
// Why a constructor instead of a struct literal: it keeps the Op/Kind ordering
// consistent at every call site and is the only place that builds an E.
func New(kind Kind, op string, cause error) error {
	return &E{Kind: kind, Op: op, Err: cause}
}

// Wrap adds an operation name while preserving the kind already on the chain.
//
// Why: intermediate layers want to add context ("deliver <id>: ...") without
// re-classifying an error that a lower layer already classified. If no kind is
// present yet, the result reports Unknown, which behaves like Internal.
func Wrap(op string, cause error) error {
	return &E{Kind: KindOf(cause), Op: op, Err: cause}
}

// KindOf returns the kind carried by err, searching the whole chain. An error
// with no E in it reports Unknown.
func KindOf(err error) Kind {
	var e *E
	if errors.As(err, &e) {
		return e.Kind
	}
	return Unknown
}

// Is reports whether err carries the given kind anywhere in its chain.
func Is(err error, kind Kind) bool {
	// Why walk the chain explicitly: an outer E may carry Unknown while an inner E
	// carries the real kind (e.g. Wrap over a classified cause). KindOf only reads
	// the outermost E, so it would miss that.
	for err != nil {
		var e *E
		if !errors.As(err, &e) {
			return false
		}
		if e.Kind == kind {
			return true
		}
		err = e.Err
	}
	return false
}
