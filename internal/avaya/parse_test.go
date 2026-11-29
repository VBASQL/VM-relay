package avaya

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

// tinyWAV builds a 1-sample 16-bit PCM WAV for attachment tests.
func tinyWAV() []byte {
	data := []byte{0x00, 0x00}
	var b strings.Builder
	w := func(v any) { _ = binary.Write(stringWriter{&b}, binary.LittleEndian, v) }
	b.WriteString("RIFF")
	w(uint32(36 + len(data)))
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	w(uint32(16))
	w(uint16(1))
	w(uint16(1))
	w(uint32(8000))
	w(uint32(16000))
	w(uint16(2))
	w(uint16(16))
	b.WriteString("data")
	w(uint32(len(data)))
	b.Write(data)
	return []byte(b.String())
}

type stringWriter struct{ b *strings.Builder }

func (s stringWriter) Write(p []byte) (int, error) { return s.b.Write(p) }

// buildMessage wraps the WAV in a multipart/mixed email with the given From,
// Subject and Date headers.
func buildMessage(from, subject, date string) []byte {
	wav := base64.StdEncoding.EncodeToString(tinyWAV())
	var parts []string
	for i := 0; i < len(wav); i += 76 {
		parts = append(parts, wav[i:min(i+76, len(wav))])
	}
	return []byte("From: " + from + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"Date: " + date + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"B\"\r\n" +
		"\r\n" +
		"--B\r\n" +
		"Content-Type: text/plain\r\n\r\nYou have a voicemail.\r\n" +
		"--B\r\n" +
		"Content-Type: audio/wav; name=\"MSG001.WAV\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"Content-Disposition: attachment; filename=\"MSG001.WAV\"\r\n\r\n" +
		strings.Join(parts, "\r\n") + "\r\n" +
		"--B--\r\n")
}

func TestParseCallerFormats(t *testing.T) {
	cases := []struct {
		name       string
		from       string
		subject    string
		wantName   string
		wantNumber string
	}{
		{"avaya name (number)", "Moshe Cohen (8455350244)", "Voicemail", "Moshe Cohen", "8455350244"},
		{"number with punctuation", "Caller (845-535-0244)", "VM", "Caller", "8455350244"},
		{"bare number", "8455350244", "VM", "", "8455350244"},
		{"angle address digits", `"Front Desk" <202@ipo.local>`, "VM", "Front Desk", "202"},
		{"withheld falls to subject", "Unknown", "Missed call from 18005551212", "Unknown", "18005551212"},
		{"fully withheld", "Withheld", "No caller id", "Withheld", ""},
		// Real Voicemail Pro 11.1 layout (numbers scrubbed to 555): the whole From
		// is one base64 encoded word whose text is itself quoted.
		{"avaya encoded bare number", "=?utf-8?B?IjE4NDU1NTUwMTAwIg==?=",
			"Voicemail Message (18455550100 > Joel) 18455550100", "", "18455550100"},
		{"avaya encoded name (number)", "=?utf-8?B?IldJUkVMRVNTIENBTExFUiAoMTg0NTU1NTAxMDEpIg==?=",
			"Voicemail Message (18455550101 > Joel) 18455550101", "WIRELESS CALLER", "18455550101"},
		{"quoted name (number) in display", `"Moshe Cohen (8455350244)" <8455350244@ipo.local>`, "VM",
			"Moshe Cohen", "8455350244"},
		{"quoted number as display", `"8455350244" <8455350244@ipo.local>`, "VM", "", "8455350244"},
		{"carrier padding collapsed", "MONTREAL     PQ (12635550102)", "VM", "MONTREAL PQ", "12635550102"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name, number := parseCaller(c.from, c.subject)
			if name != c.wantName {
				t.Errorf("name = %q, want %q", name, c.wantName)
			}
			if number != c.wantNumber {
				t.Errorf("number = %q, want %q", number, c.wantNumber)
			}
		})
	}
}

func TestParseMessageFull(t *testing.T) {
	raw := buildMessage("Moshe Cohen (8455350244)", "Voicemail", "Fri, 27 Nov 2026 10:15:00 -0500")
	msg, err := parseMessage(raw)
	if err != nil {
		t.Fatalf("parseMessage: %v", err)
	}
	if msg.CallerName != "Moshe Cohen" || msg.CallerNumber != "8455350244" {
		t.Errorf("caller = %q / %q", msg.CallerName, msg.CallerNumber)
	}
	if msg.ReceivedAt.IsZero() {
		t.Error("received time not parsed")
	}
	if msg.AudioFormat != "pcm" {
		t.Errorf("audio format = %q, want pcm", msg.AudioFormat)
	}
	if len(msg.WAV) == 0 {
		t.Error("WAV not extracted")
	}
	if !strings.Contains(msg.RawHeaders, "From:") {
		t.Error("raw headers not captured")
	}
}

// Voicemail Pro 11.1's real layout: one audio part, the name only in the
// Content-Type name parameter, no Date zone (numbers scrubbed to 555).
func TestParseMessageAvayaSinglePart(t *testing.T) {
	raw := []byte("Date: Sun, 23 Nov 2026 16:20:45\r\n" +
		"From: =?utf-8?B?IjE4NDU1NTUwMTAwIg==?=\r\n" +
		"Subject: Voicemail Message (18455550100 > Joel) 18455550100\r\n" +
		"Mime-Version:  1.0\r\n" +
		"Content-Type: audio/wav; name=\"MSG01642.WAV\"\r\n" +
		"Content-Disposition: inline\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString(tinyWAV()) + "\r\n")
	msg, err := parseMessage(raw)
	if err != nil {
		t.Fatalf("parseMessage: %v", err)
	}
	if msg.AudioFilename != "MSG01642.WAV" {
		t.Errorf("AudioFilename = %q, want MSG01642.WAV", msg.AudioFilename)
	}
	if msg.CallerName != "" || msg.CallerNumber != "18455550100" {
		t.Errorf("caller = %q / %q", msg.CallerName, msg.CallerNumber)
	}
	if msg.AudioFormat != "pcm" {
		t.Errorf("audio format = %q, want pcm", msg.AudioFormat)
	}
}

func TestAudioName(t *testing.T) {
	cases := []struct {
		name, disposition string
		params            map[string]string
		want              string
	}{
		{"disposition filename wins", `attachment; filename="A.WAV"`, map[string]string{"name": "B.WAV"}, "A.WAV"},
		{"content-type name", "inline", map[string]string{"name": "MSG01642.WAV"}, "MSG01642.WAV"},
		{"nothing named", "", map[string]string{}, defaultAudioName},
		{"directory dropped", `attachment; filename="C:\\vm\\MSG1.WAV"`, nil, "MSG1.WAV"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := audioName(c.disposition, c.params); got != c.want {
				t.Errorf("audioName = %q, want %q", got, c.want)
			}
		})
	}
}

func TestParseMessageDashZeroZeroZeroIsUTC(t *testing.T) {
	// RFC 5322: "-0000" means the time is UTC with unknown local zone.
	raw := buildMessage("X (12125551234)", "VM", "Fri, 27 Nov 2026 10:15:00 -0000")
	msg, err := parseMessage(raw)
	if err != nil {
		t.Fatalf("parseMessage: %v", err)
	}
	if _, off := msg.ReceivedAt.Zone(); off != 0 {
		t.Errorf("zone offset = %d, want 0 (UTC)", off)
	}
}

func TestParseMessageNoAttachmentFails(t *testing.T) {
	raw := []byte("From: x (1)\r\nSubject: s\r\nDate: Fri, 27 Nov 2026 10:15:00 -0500\r\n" +
		"Content-Type: text/plain\r\n\r\nno audio here\r\n")
	if _, err := parseMessage(raw); err == nil {
		t.Fatal("expected error for message with no WAV")
	}
}

func TestParseMessageMissingDateFallsBackToZero(t *testing.T) {
	raw := buildMessage("X (1)", "VM", "not a date")
	msg, err := parseMessage(raw)
	if err != nil {
		t.Fatalf("parseMessage: %v", err)
	}
	if !msg.ReceivedAt.IsZero() {
		t.Error("expected zero received time so the caller falls back to INTERNALDATE")
	}
	_ = fmt.Sprint(msg) // keep fmt import if trimmed
}
