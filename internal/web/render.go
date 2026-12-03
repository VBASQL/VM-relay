package web

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
)

//go:embed templates/*.html static/style.css
var assets embed.FS

// templates holds every page, parsed once with the shared partials.
var templates = template.Must(template.New("").Funcs(funcMap).ParseFS(assets, "templates/*.html"))

var funcMap = template.FuncMap{
	"fmtTime":    fmtTime,
	"ago":        ago,
	"humanBytes": humanBytes,
	"stateClass": stateClass,
	"pct":        pct,
	"source":     sourceName,
	"phone":      formatPhone,
}

// formatPhone shows a North American number as +1 (845) 774-7771, for the
// screen only; what is stored and sent to the API is unchanged. Anything else
// (international, extensions, withheld) is shown as received.
func formatPhone(n string) string {
	d := strings.TrimPrefix(n, "+")
	if len(d) == 11 && d[0] == '1' {
		d = d[1:]
	}
	if len(d) != 10 || d[0] < '2' || d[0] > '9' {
		return n
	}
	for _, c := range d {
		if c < '0' || c > '9' {
			return n
		}
	}
	return "+1 (" + d[:3] + ") " + d[3:6] + "-" + d[6:]
}

// sourceName names where a message came from, from its external_id prefix.
func sourceName(externalID string) string {
	kind, _, _ := strings.Cut(externalID, ":")
	switch app.SourceKind(kind) {
	case app.SourceAvaya:
		return "Avaya"
	case app.SourcePorta:
		return "Softswitch"
	default:
		return kind
	}
}

// pageBase carries the fields every page's layout needs.
type pageBase struct {
	Title   string
	Active  string // nav highlight: dashboard|messages|logs|settings
	Alerts  []app.Alert
	Version string
	Paused  bool
}

func (s *Server) base(title, active string, paused bool) pageBase {
	return pageBase{
		Title: title, Active: active, Version: s.cfg.UI.Version,
		Alerts: s.alerts.Active(), Paused: paused,
	}
}

// render executes a named template into a buffer first, so a mid-render error
// produces a clean 500 rather than a half-written 200 page.
func (s *Server) render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		s.log.Error("render failed", "template", name, "err", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// ago renders a short relative time like "3m ago".
func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// stateClass maps a state to a CSS class for colour.
func stateClass(s app.State) string {
	switch s {
	case app.StateDelivered:
		return "ok"
	case app.StateFailed:
		return "err"
	case app.StateRetrying:
		return "warn"
	case app.StateSkipped:
		return "muted"
	default:
		return "new"
	}
}

func pct(used, total int64) int {
	if total <= 0 {
		return 0
	}
	p := int(used * 100 / total)
	if p > 100 {
		return 100
	}
	return p
}
