// Package callerid turns a voicemail's From header (and, as a fallback, its
// Subject) into a caller name and number. Both mail sources use it: Avaya
// Voicemail Pro and PortaSwitch both describe the caller in an e-mail-style From.
//
// Why not net/mail: Voicemail Pro writes the caller as "Name (8455350244)",
// where RFC 5322 treats the parenthesised part as a comment, so a standard
// address parser drops the number. Ref: RFC 5322 §3.2.2, RFC 2047.
package callerid

import (
	"mime"
	"regexp"
	"strings"
)

// Caller-ID patterns. Avaya writes "Name (8455350244)"; see the package comment.
var (
	reNameNumber  = regexp.MustCompile(`^(.*?)\s*\((\+?[\d .\-]+)\)\s*$`)
	reAllDigits   = regexp.MustCompile(`^\+?\d+$`)
	reAngleAddr   = regexp.MustCompile(`^(?:"?(.*?)"?)?\s*<([^>]+)>\s*$`)
	reTrailingNum = regexp.MustCompile(`(\+?\d{7,16})\s*$`)
	reKeepDigits  = regexp.MustCompile(`[^\d+]`)
)

// Parse extracts the caller's name and number from a voicemail's From header,
// falling back to the Subject. Pass the raw header, still RFC 2047 encoded.
func Parse(rawFrom, rawSubject string) (name, number string) {
	// Why decode first: Voicemail Pro sends the whole From as one RFC 2047 encoded
	// word whose text is itself quoted, e.g. =?utf-8?B?IjE4NDU1NTUwMTAwIg==?= is
	// `"18455550100"`. Matching the patterns below against the encoded form never
	// succeeds, so the quotes and the "(number)" leaked into caller_name.
	sender := unquote(decodeWord(rawFrom))

	// 1. Avaya's own format: Name (number).
	if m := reNameNumber.FindStringSubmatch(sender); m != nil {
		return cleanName(m[1]), cleanNumber(m[2])
	}
	// 2. A bare number.
	if reAllDigits.MatchString(sender) {
		return "", cleanNumber(sender)
	}
	// 3. Display <local@host>: use the display as the name, the local part as the
	//    number when it is digits.
	if m := reAngleAddr.FindStringSubmatch(sender); m != nil {
		display := cleanName(m[1])
		local := m[2]
		if at := strings.IndexByte(local, '@'); at >= 0 {
			local = local[:at]
		}
		if reAllDigits.MatchString(local) {
			return display, cleanNumber(local)
		}
		return display, subjectNumber(rawSubject)
	}
	// 4. Anything else: treat the whole From as a name, hunt the Subject for a
	//    trailing number. Withheld caller ID yields an empty number, which is fine
	//    because the API's number field is optional.
	return cleanName(sender), subjectNumber(rawSubject)
}

// cleanName tidies a display name: it strips quotes, drops a trailing
// "(number)" Avaya appends, and returns "" when what is left is only a number
// (that is caller ID, not a name, and already goes in caller_number).
func cleanName(s string) string {
	s = unquote(s)
	if m := reNameNumber.FindStringSubmatch(s); m != nil {
		s = unquote(m[1])
	}
	if reAllDigits.MatchString(s) {
		return ""
	}
	// Carrier caller-ID names are fixed-width, e.g. "MONTREAL     PQ".
	return strings.Join(strings.Fields(s), " ")
}

// unquote trims whitespace and surrounding double quotes.
func unquote(s string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"`))
}

func subjectNumber(subject string) string {
	if m := reTrailingNum.FindStringSubmatch(subject); m != nil {
		return cleanNumber(m[1])
	}
	return ""
}

// cleanNumber keeps digits and a leading plus, matching the proof of concept.
func cleanNumber(s string) string { return reKeepDigits.ReplaceAllString(s, "") }

// decodeWord decodes RFC 2047 encoded words (e.g. =?utf-8?q?...?=) in a display
// name, returning the input unchanged when it is not encoded or cannot be decoded.
// Ref: RFC 2047.
func decodeWord(s string) string {
	dec := &mime.WordDecoder{}
	if out, err := dec.DecodeHeader(s); err == nil {
		return strings.TrimSpace(out)
	}
	return strings.TrimSpace(s)
}
