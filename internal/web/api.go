package web

import (
	"encoding/json"
	"net/http"
	"time"
)

// statusResponse is the compact status the tray companion polls.
type statusResponse struct {
	Version     string         `json:"version"`
	Mailbox     string         `json:"mailbox"`
	SendEnabled bool           `json:"send_enabled"`
	Paused      bool           `json:"paused"`
	Counts      map[string]int `json:"counts"`
	LastSuccess string         `json:"last_success,omitempty"`
	AlertCount  int            `json:"alert_count"`
	TopAlert    string         `json:"top_alert,omitempty"`
}

// handleAPIStatus returns a small JSON snapshot for the tray and scripts.
func (s *Server) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	counts, _ := s.store.CountsSince(ctx, time.Now().Add(-7*24*time.Hour))
	out := statusResponse{
		Version:     s.cfg.UI.Version,
		Mailbox:     s.cfg.MailboxLabel,
		SendEnabled: s.cfg.SendEnabled,
		Paused:      s.paused(),
		Counts:      map[string]int{},
	}
	for st, n := range counts {
		out.Counts[string(st)] = n
	}
	if last, ok, _ := s.store.LastSuccess(ctx); ok {
		out.LastSuccess = last.Format(time.RFC3339)
	}
	if active := s.alerts.Active(); len(active) > 0 {
		out.AlertCount = len(active)
		out.TopAlert = active[0].Message
	}
	writeJSON(w, out)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
