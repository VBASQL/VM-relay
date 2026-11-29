package sender

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/config"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func pcmWAV() []byte {
	data := make([]byte, 160)
	return wavWith(1, data)
}

func ulawWAV() []byte {
	data := []byte{0x00, 0xFF, 0x80}
	return wavWith(7, data)
}

func wavWith(formatTag uint16, data []byte) []byte {
	bits := uint16(16)
	if formatTag == 7 || formatTag == 6 {
		bits = 8
	}
	var b bytes.Buffer
	blockAlign := bits / 8
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(data)))
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, formatTag)
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(8000))
	_ = binary.Write(&b, binary.LittleEndian, uint32(8000)*uint32(blockAlign))
	_ = binary.Write(&b, binary.LittleEndian, blockAlign)
	_ = binary.Write(&b, binary.LittleEndian, bits)
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(data)))
	b.Write(data)
	return b.Bytes()
}

func testVoicemail() app.Voicemail {
	return app.Voicemail{
		ExternalID:      "avaya:hf:202:1:5",
		Mailbox:         "202",
		ReceivedAt:      time.Date(2026, 11, 27, 10, 15, 0, 0, time.UTC),
		CallerNumber:    "8455350244",
		CallerName:      "Moshe Cohen",
		DurationSeconds: 14,
		AudioFilename:   "MSG001.WAV",
	}
}

func newTestSender(t *testing.T, ts *httptest.Server, format config.AudioFormat) *Sender {
	t.Helper()
	return New(config.API{URL: ts.URL, Token: "tok", Timeout: 5 * time.Second, AudioFormat: format},
		ts.Client().Transport, discardLogger())
}

func TestUploadStatusClassification(t *testing.T) {
	cases := []struct {
		status   int
		wantErr  bool
		wantKind apperr.Kind
	}{
		{200, false, apperr.Unknown},
		{201, false, apperr.Unknown},
		{409, false, apperr.Unknown}, // already exists → delivered
		{401, true, apperr.Auth},
		{403, true, apperr.Auth},
		{422, true, apperr.Permanent},
		{400, true, apperr.Permanent},
		{429, true, apperr.Retryable},
		{500, true, apperr.Retryable},
		{503, true, apperr.Retryable},
	}
	for _, c := range cases {
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
		}))
		s := newTestSender(t, ts, config.AudioPCM)
		_, err := s.Upload(context.Background(), testVoicemail(), pcmWAV())
		ts.Close()
		if c.wantErr && err == nil {
			t.Errorf("status %d: expected error", c.status)
		}
		if !c.wantErr && err != nil {
			t.Errorf("status %d: unexpected error: %v", c.status, err)
		}
		if c.wantErr && !apperr.Is(err, c.wantKind) {
			t.Errorf("status %d: kind = %s, want %s", c.status, apperr.KindOf(err), c.wantKind)
		}
	}
}

func TestUploadDoesNotFollowRedirect(t *testing.T) {
	var redirectHit bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHit = true
		w.WriteHeader(200)
	}))
	defer target.Close()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer ts.Close()

	s := newTestSender(t, ts, config.AudioPCM)
	_, err := s.Upload(context.Background(), testVoicemail(), pcmWAV())
	if err == nil {
		t.Fatal("expected a redirect to be a (permanent) error, not followed")
	}
	if !apperr.Is(err, apperr.Permanent) {
		t.Errorf("redirect kind = %s, want Permanent", apperr.KindOf(err))
	}
	if redirectHit {
		t.Error("sender followed the redirect; the token could have leaked")
	}
}

func TestUploadMultipartFieldsAndPCM(t *testing.T) {
	var gotFields map[string]string
	var gotAudioFormatTag uint16
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
		}
		gotFields = map[string]string{
			"external_id":      r.FormValue("external_id"),
			"received_at":      r.FormValue("received_at"),
			"mailbox":          r.FormValue("mailbox"),
			"caller_number":    r.FormValue("caller_number"),
			"duration_seconds": r.FormValue("duration_seconds"),
		}
		file, _, err := r.FormFile("audio")
		if err != nil {
			t.Errorf("audio field missing: %v", err)
		} else {
			b, _ := io.ReadAll(file)
			if len(b) >= 22 {
				gotAudioFormatTag = binary.LittleEndian.Uint16(b[20:22])
			}
		}
		w.WriteHeader(200)
	}))
	defer ts.Close()

	// Send a µ-law recording; the sender must convert it to PCM (tag 1).
	s := newTestSender(t, ts, config.AudioPCM)
	if _, err := s.Upload(context.Background(), testVoicemail(), ulawWAV()); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if gotFields["external_id"] != "avaya:hf:202:1:5" {
		t.Errorf("external_id = %q", gotFields["external_id"])
	}
	if gotFields["mailbox"] != "202" || gotFields["duration_seconds"] != "14" {
		t.Errorf("fields = %+v", gotFields)
	}
	if gotAudioFormatTag != 1 {
		t.Errorf("audio format tag = %d, want 1 (PCM)", gotAudioFormatTag)
	}
}

func TestUploadRejectsOversizeAudio(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer ts.Close()
	big := wavWith(1, make([]byte, 21<<20)) // > 20 MB
	s := newTestSender(t, ts, config.AudioOriginal)
	_, err := s.Upload(context.Background(), testVoicemail(), big)
	if !apperr.Is(err, apperr.Permanent) {
		t.Errorf("oversize kind = %s, want Permanent", apperr.KindOf(err))
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, header string
		want         time.Duration
	}{
		{"absent", "", 0},
		{"seconds", "120", 2 * time.Minute},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"http date", now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{"date in the past", now.Add(-time.Minute).Format(http.TimeFormat), 0},
		{"garbage", "soon", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseRetryAfter(c.header, now); got != c.want {
				t.Errorf("parseRetryAfter(%q) = %s, want %s", c.header, got, c.want)
			}
		})
	}
}
