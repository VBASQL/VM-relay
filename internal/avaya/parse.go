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
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/audio"
	"github.com/vbasql/vm-relay/internal/callerid"
)

// errNoWAV means the message had no WAV attachment. Treated as Permanent: it will
// never gain one on retry.
var errNoWAV = errors.New("no WAV attachment")

// parseMessage turns a raw RFC 822 message into an app.RawMessage.
func parseMessage(raw []byte) (app.RawMessage, error) {
	const op = "avaya.parseMessage"
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return app.RawMessage{}, apperr.New(apperr.Permanent, op, fmt.Errorf("read message: %w", err))
	}

	name, number := callerid.Parse(m.Header.Get("From"), m.Header.Get("Subject"))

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
