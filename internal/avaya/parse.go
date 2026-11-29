package avaya

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/audio"
)

// errNoWAV means the message had no WAV attachment. Treated as Permanent: it will
// never gain one on retry.
var errNoWAV = errors.New("no WAV attachment")

// Caller-ID patterns. Avaya writes "Name (8455350244)"; see doc.go / RFC 5322.
var (
	reNameNumber  = regexp.MustCompile(`^(.*?)\s*\((\+?[\d .\-]+)\)\s*$`)
	reAllDigits   = regexp.MustCompile(`^\+?\d+$`)
	reAngleAddr   = regexp.MustCompile(`^(?:"?(.*?)"?)?\s*<([^>]+)>\s*$`)
	reTrailingNum = regexp.MustCompile(`(\+?\d{7,16})\s*$`)
	reKeepDigits  = regexp.MustCompile(`[^\d+]`)
)

// parseMessage turns a raw RFC 822 message into an app.RawMessage.
func parseMessage(raw []byte) (app.RawMessage, error) {
	const op = "avaya.parseMessage"
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return app.RawMessage{}, apperr.New(apperr.Permanent, op, fmt.Errorf("read message: %w", err))
	}

	name, number := parseCaller(m.Header.Get("From"), m.Header.Get("Subject"))

	wav, filename, err := extractWAV(m)
	if err != nil {
		return app.RawMessage{}, apperr.New(apperr.Permanent, op, err)
	}

	info, aerr := audio.Parse(wav)
	duration, format := 0, "unknown"
	if aerr == nil {
		duration = int(info.Duration.Seconds())
		format = info.FormatName()
	}
	// A WAV we cannot parse is still forwarded (the sender decides on conversion);
	// only the derived duration/format are unknown. The error is not fatal here.

	out := app.RawMessage{
		ReceivedAt:      parseDate(m.Header),
		CallerName:      name,
		CallerNumber:    number,
		DurationSeconds: duration,
		AudioFilename:   filename,
		AudioFormat:     format,
		WAV:             wav,
		RawHeaders:      headerBlock(raw),
	}
	return out, nil
}

// parseCaller extracts the caller's name and number from Avaya's From header,
// falling back to the Subject. See doc.go for why the raw header is read.
func parseCaller(rawFrom, rawSubject string) (name, number string) {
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

// parseDate reads the Date header. On any parse failure it returns the zero time;
// the caller then falls back to the server's INTERNALDATE. mail.ParseDate already
// treats a "-0000" zone as UTC (RFC 5322 §3.3).
func parseDate(h mail.Header) time.Time {
	raw := h.Get("Date")
	if raw == "" {
		return time.Time{}
	}
	parsed, err := mail.ParseDate(raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// extractWAV finds the first WAV attachment in the message.
func extractWAV(m *mail.Message) (wav []byte, filename string, err error) {
	mediaType, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		// No/invalid Content-Type: treat the whole body as the candidate audio.
		mediaType = "application/octet-stream"
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		return walkMultipart(m.Body, params["boundary"])
	}
	// Voicemail Pro 11.1 sends a single audio part:
	//   Content-Type: audio/wav; name="MSG01642.WAV"
	//   Content-Disposition: inline
	name := audioName(m.Header.Get("Content-Disposition"), params)
	if isAudio(mediaType, name) {
		body, rerr := io.ReadAll(m.Body)
		if rerr != nil {
			return nil, "", fmt.Errorf("read single-part body: %w", rerr)
		}
		return decodeCTE(m.Header.Get("Content-Transfer-Encoding"), body), orDefault(name), nil
	}
	return nil, "", errNoWAV
}

// walkMultipart searches one multipart level (recursing into nested multiparts)
// for an audio part.
func walkMultipart(body io.Reader, boundary string) ([]byte, string, error) {
	if boundary == "" {
		return nil, "", fmt.Errorf("multipart without boundary")
	}
	mr := multipart.NewReader(body, boundary)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read multipart: %w", err)
		}
		ct := part.Header.Get("Content-Type")
		mediaType, params, _ := mime.ParseMediaType(ct)
		if strings.HasPrefix(mediaType, "multipart/") {
			if wav, name, err := walkMultipart(part, params["boundary"]); err == nil {
				return wav, name, nil
			}
			continue
		}
		name := audioName(part.Header.Get("Content-Disposition"), params)
		if isAudio(mediaType, name) {
			raw, err := io.ReadAll(part)
			if err != nil {
				return nil, "", fmt.Errorf("read audio part: %w", err)
			}
			// multipart.Part auto-decodes quoted-printable and removes its header;
			// base64 is not auto-decoded, so handle it here.
			return decodeCTE(part.Header.Get("Content-Transfer-Encoding"), raw), orDefault(name), nil
		}
	}
	return nil, "", errNoWAV
}

// defaultAudioName is used when the message names its audio nowhere.
const defaultAudioName = "voicemail.wav"

// audioName returns the attachment's file name: the Content-Disposition
// filename, else the Content-Type name parameter (where Voicemail Pro puts it),
// else "". Any directory part is dropped.
//
// Why no default here: isAudio also accepts a part by its ".wav" name, so a
// default name would make every part (even text/plain) look like audio. Callers
// apply defaultAudioName via orDefault only after a part is chosen.
// Ref: RFC 2183 (filename), RFC 2045 §5.1 (Content-Type parameters).
func audioName(disposition string, ctParams map[string]string) string {
	name := ""
	if _, dp, err := mime.ParseMediaType(disposition); err == nil {
		name = dp["filename"]
	}
	if name == "" {
		name = ctParams["name"]
	}
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimSpace(name)
}

// orDefault returns name, or defaultAudioName when it is empty.
func orDefault(name string) string {
	if name == "" {
		return defaultAudioName
	}
	return name
}

// isAudio reports whether a part is a WAV by media type or filename.
func isAudio(mediaType, filename string) bool {
	switch strings.ToLower(mediaType) {
	case "audio/wav", "audio/x-wav", "audio/wave", "audio/vnd.wave":
		return true
	}
	return strings.HasSuffix(strings.ToLower(filename), ".wav")
}

// decodeCTE decodes a part body given its Content-Transfer-Encoding. Only base64
// needs handling here (see walkMultipart).
func decodeCTE(cte string, body []byte) []byte {
	if strings.EqualFold(strings.TrimSpace(cte), "base64") {
		// Avaya may wrap base64 at 76 columns; strip whitespace before decoding.
		clean := bytes.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, body)
		if dec, err := base64.StdEncoding.DecodeString(string(clean)); err == nil {
			return dec
		}
	}
	return body
}

// headerBlock returns the header portion of the raw message for the UI details
// page. Secrets are never in voicemail headers; caller data is, which the UI is
// allowed to show.
func headerBlock(raw []byte) string {
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		return string(raw[:i])
	}
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		return string(raw[:i])
	}
	return string(raw)
}
