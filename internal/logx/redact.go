package logx

import (
	"log/slog"
	"strings"
)

const redacted = "[redacted]"

// secretKeys are attribute names whose values must never be written.
var secretKeys = map[string]bool{
	"password":      true,
	"token":         true,
	"code":          true,
	"authorization": true,
}

// RedactAttr applies vm-relay's redaction to a single attribute. Handlers that
// do not go through slog's built-in ReplaceAttr (the Ring, the Windows event log)
// call this so a secret cannot slip through any path.
func RedactAttr(a slog.Attr) slog.Attr { return replaceAttr(nil, a) }

// replaceAttr is the single redaction point. slog calls it for every attribute on
// every line, across every handler, so a secret cannot slip through one path.
func replaceAttr(_ []string, a slog.Attr) slog.Attr {
	key := strings.ToLower(a.Key)
	if secretKeys[key] {
		return slog.String(a.Key, redacted)
	}
	if key == "caller_number" {
		return slog.String(a.Key, MaskNumber(a.Value.String()))
	}
	return a
}

// MaskNumber keeps only the last 4 digits of a phone number, e.g. ***0244. Empty
// or withheld numbers return "(none)". Exposed so other packages mask the same
// way before a number reaches any log attribute.
func MaskNumber(number string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, number)
	if digits == "" {
		return "(none)"
	}
	if len(digits) <= 4 {
		return "***" + digits
	}
	return "***" + digits[len(digits)-4:]
}
