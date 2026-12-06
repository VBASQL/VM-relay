package app

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// AlertLevel is the severity shown in the UI banner.
type AlertLevel string

// Alert levels.
const (
	AlertWarn  AlertLevel = "warn"
	AlertError AlertLevel = "error"
)

// Alert is one active condition shown as a red (error) or amber (warn) banner in
// the UI and written to the Windows event log. Alerts are keyed so a repeating
// condition updates in place instead of stacking.
type Alert struct {
	Key     string
	Level   AlertLevel
	Message string
	Since   time.Time
}

// AlertSet is the shared, thread-safe set of active alerts. The relay raises and
// clears alerts; the web UI reads them. It is plain shared state, not an external
// dependency, so it is a concrete type injected into both.
type AlertSet struct {
	mu      sync.Mutex
	alerts  map[string]Alert
	clock   Clock
	onRaise func(Alert) // optional hook, e.g. to write the event log once per raise
}

// NewAlertSet returns an empty set. onRaise, if non-nil, is called once each time
// a key transitions from absent to present (not on every refresh).
func NewAlertSet(clock Clock, onRaise func(Alert)) *AlertSet {
	return &AlertSet{alerts: map[string]Alert{}, clock: clock, onRaise: onRaise}
}

// Raise adds or refreshes an alert. The first time a key appears, Since is set
// and onRaise fires; refreshing an existing key keeps the original Since so the
// banner shows how long the condition has lasted.
func (s *AlertSet) Raise(key string, level AlertLevel, message string) {
	s.mu.Lock()
	existing, ok := s.alerts[key]
	if ok {
		existing.Level = level
		existing.Message = message
		s.alerts[key] = existing
		s.mu.Unlock()
		return
	}
	a := Alert{Key: key, Level: level, Message: message, Since: s.clock.Now()}
	s.alerts[key] = a
	hook := s.onRaise
	s.mu.Unlock()
	if hook != nil {
		hook(a)
	}
}

// Clear removes an alert if present. Clearing an absent key is a no-op.
func (s *AlertSet) Clear(key string) {
	s.mu.Lock()
	delete(s.alerts, key)
	s.mu.Unlock()
}

// Has reports whether an alert key is active.
func (s *AlertSet) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.alerts[key]
	return ok
}

// Active returns the current alerts, errors first then by age.
func (s *AlertSet) Active() []Alert {
	s.mu.Lock()
	out := make([]Alert, 0, len(s.alerts))
	for _, a := range s.alerts {
		out = append(out, a)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Level != out[j].Level {
			return out[i].Level == AlertError // errors before warnings
		}
		return out[i].Since.Before(out[j].Since)
	})
	return out
}

// SourceAuthAlertKey is the alert raised while a source's login is refused. Each
// source has its own key, separate from the API's, so one recovering never
// clears another's banner.
func SourceAuthAlertKey(kind SourceKind) string { return alertKeySourceAuth + string(kind) }

// SourceDownAlertKey is the alert raised while a source cannot be reached or
// read for any reason other than a refused login.
func SourceDownAlertKey(kind SourceKind) string { return alertKeySourceDown + string(kind) }

// IsOutageAlert reports whether an alert means Avaya, PortaSwitch or the
// receiving API is not working: a source not answering or refusing the login,
// the API refusing the token, or nothing delivered with voicemails waiting.
func IsOutageAlert(key string) bool {
	return key == AlertKeyAuth || key == AlertKeyNoSuccess ||
		strings.HasPrefix(key, alertKeySourceAuth) || strings.HasPrefix(key, alertKeySourceDown)
}

// Alert keys. Stable strings so the same condition updates in place.
const (
	AlertKeyUIDValidity    = "uidvalidity"
	AlertKeyAuth           = "auth"         // the receiving API refused the token
	alertKeySourceAuth     = "source-auth:" // + SourceKind: a mailbox login was refused
	alertKeySourceDown     = "source-down:" // + SourceKind: a mailbox is not answering
	AlertKeyNoSuccess      = "no-success"
	AlertKeyLowDisk        = "low-disk"
	AlertKeyUndeliveredCap = "undelivered-cap"
	AlertKeyFailed         = "failed-messages"
	AlertKeyBacklog        = "backlog"             // voicemails are piling up undelivered
	AlertKeyStalled        = "stalled"             // a cycle made no progress; the service restarts
	AlertKeyResources      = "resources"           // vm-relay's own memory or handles are building up
	AlertKeyUnreadable     = "unreadable-messages" // in a mailbox but could not be read
)
