package web

import (
	"testing"
	"time"
)

func TestCreateDropsExpiredSessions(t *testing.T) {
	s := newSessionStore()
	live := s.create()
	// Two sessions that expired without ever being presented again.
	s.sessions["old-1"] = time.Now().Add(-time.Minute)
	s.sessions["old-2"] = time.Now().Add(-13 * time.Hour)

	fresh := s.create()

	if len(s.sessions) != 2 {
		t.Errorf("sessions held = %d, want 2 (expired ones dropped)", len(s.sessions))
	}
	if !s.valid(live) || !s.valid(fresh) {
		t.Error("live sessions must survive the clean-up")
	}
	if s.valid("old-1") {
		t.Error("an expired session must not be valid")
	}
}
