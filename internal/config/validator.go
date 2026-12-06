package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// validator accumulates problems so Load can report every bad value at once
// instead of stopping at the first. Why: an operator editing .env over a slow
// remote session wants the whole list in one pass (README).
type validator struct {
	raw  map[string]string
	errs []string
}

func (v *validator) errf(format string, args ...any) {
	v.errs = append(v.errs, fmt.Sprintf(format, args...))
}

// str returns the trimmed value or the default when unset/empty.
func (v *validator) str(key, def string) string {
	s, ok := v.raw[key]
	if !ok {
		return def
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	return s
}

// secret returns the value without trimming meaningful characters and without a
// default. It is never printed; the Redacted view masks it.
func (v *validator) secret(key string) string {
	return strings.TrimSpace(v.raw[key])
}

// intRange parses an int and checks bounds, recording a problem on failure.
func (v *validator) intRange(key string, def, min, max int) int {
	s := strings.TrimSpace(v.raw[key])
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		v.errf("%s must be a whole number (got %q)", key, s)
		return def
	}
	if n < min || n > max {
		v.errf("%s must be between %d and %d (got %d)", key, min, max, n)
		return def
	}
	return n
}

// boolean parses true/false (and common synonyms), recording a problem otherwise.
func (v *validator) boolean(key string, def bool) bool {
	s := strings.TrimSpace(strings.ToLower(v.raw[key]))
	switch s {
	case "":
		return def
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		v.errf("%s must be true or false (got %q)", key, s)
		return def
	}
}

func (v *validator) audioFormat(key string, def AudioFormat) AudioFormat {
	s := AudioFormat(strings.TrimSpace(strings.ToLower(v.raw[key])))
	switch s {
	case "":
		return def
	case AudioPCM, AudioOriginal:
		return s
	default:
		v.errf("%s must be pcm or original (got %q)", key, s)
		return def
	}
}

func (v *validator) logLevel(key, def string) string {
	s := strings.TrimSpace(strings.ToLower(v.raw[key]))
	switch s {
	case "":
		return def
	case "debug", "info", "warn", "error":
		return s
	default:
		v.errf("%s must be debug, info, warn or error (got %q)", key, s)
		return def
	}
}

// cutover parses new-only | all | since:YYYY-MM-DD.
func (v *validator) cutover(key string) Cutover {
	s := strings.TrimSpace(strings.ToLower(v.raw[key]))
	switch {
	case s == "" || s == "new-only":
		return Cutover{Mode: CutoverNewOnly}
	case s == "all":
		return Cutover{Mode: CutoverAll}
	case strings.HasPrefix(s, "since:"):
		date := strings.TrimPrefix(s, "since:")
		t, err := time.ParseInLocation("2006-01-02", date, time.Local)
		if err != nil {
			v.errf("%s since: date must be YYYY-MM-DD (got %q)", key, date)
			return Cutover{Mode: CutoverNewOnly}
		}
		return Cutover{Mode: CutoverSince, Since: t}
	default:
		v.errf("%s must be new-only, all or since:YYYY-MM-DD (got %q)", key, s)
		return Cutover{Mode: CutoverNewOnly}
	}
}

// porta reads the optional PORTA_* block. With PORTA_URL empty the source is
// off and the other PORTA_* keys are ignored.
func (v *validator) porta() Porta {
	raw := v.str("PORTA_URL", "")
	if raw == "" {
		return Porta{}
	}
	p := Porta{
		URL:      normalizePortaURL(raw),
		Login:    v.str("PORTA_LOGIN", ""),
		Password: v.secret("PORTA_PASSWORD"),
		Token:    v.secret("PORTA_API_TOKEN"),
	}
	p.Label = v.str("PORTA_MAILBOX_LABEL", p.Login)
	// Why enforce https: the account password or token must never leave over
	// plain HTTP.
	if u, err := url.Parse(p.URL); err != nil || u.Scheme != "https" || u.Host == "" {
		v.errf("PORTA_URL must be an absolute https URL such as https://mybilling.telinta.com:8445 (got %q)", raw)
	}
	if p.Login == "" {
		v.errf("PORTA_LOGIN must be set when PORTA_URL is set (the account login of the voicemail box)")
	}
	if pos := invalidTokenChar(p.Token); pos > 0 {
		v.errf("PORTA_API_TOKEN has an invalid character at position %d (a control character, space or non-ASCII). Enter it again", pos)
	}
	return p
}

// normalizePortaURL accepts the base with or without a trailing "/" or "/rest",
// since operators copy it from different places, and returns the bare base.
func normalizePortaURL(s string) string {
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s, "/rest")
	return strings.TrimRight(s, "/")
}

// smtp reads the optional ALERT_SMTP_* block. With ALERT_SMTP_HOST empty,
// e-mail alerts are off and the other keys are ignored.
func (v *validator) smtp() SMTP {
	host := v.str("ALERT_SMTP_HOST", "")
	if host == "" {
		return SMTP{}
	}
	s := SMTP{
		Host:     host,
		Port:     v.intRange("ALERT_SMTP_PORT", 587, 1, 65535),
		User:     v.str("ALERT_SMTP_USER", ""),
		Password: v.secret("ALERT_SMTP_PASSWORD"),
	}
	s.AllowPlain = v.boolean("ALERT_SMTP_ALLOW_PLAIN", false)
	if s.AllowPlain && s.User != "" {
		v.errf("ALERT_SMTP_ALLOW_PLAIN=true cannot be combined with ALERT_SMTP_USER: a password is never sent without encryption")
	}
	s.From = v.str("ALERT_EMAIL_FROM", s.User)
	for _, to := range strings.Split(v.str("ALERT_EMAIL_TO", ""), ",") {
		if to = strings.TrimSpace(to); to != "" {
			s.To = append(s.To, to)
		}
	}
	if !plainAddress(s.From) {
		v.errf("ALERT_EMAIL_FROM must be an e-mail address (got %q); it defaults to ALERT_SMTP_USER", s.From)
	}
	if len(s.To) == 0 {
		v.errf("ALERT_EMAIL_TO must list at least one address when ALERT_SMTP_HOST is set")
	}
	for _, to := range s.To {
		if !plainAddress(to) {
			v.errf("ALERT_EMAIL_TO has an invalid address %q (use plain addresses separated by commas)", to)
		}
	}
	return s
}

// plainAddress accepts a bare user@domain: no display name, spaces, angle
// brackets or line breaks, so the value is safe in SMTP commands and headers.
func plainAddress(a string) bool {
	at := strings.IndexByte(a, '@')
	if at <= 0 || at != strings.LastIndexByte(a, '@') || at == len(a)-1 {
		return false
	}
	return !strings.ContainsAny(a, " \t\r\n<>,;\"")
}
