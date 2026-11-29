package sender

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vbasql/vm-relay/internal/app"
	"github.com/vbasql/vm-relay/internal/apperr"
	"github.com/vbasql/vm-relay/internal/audio"
	"github.com/vbasql/vm-relay/internal/config"
)

const (
	maxAudioBytes  = 20 << 20 // Lustigman's documented limit (docs/lustigman-api.md)
	maxBodyCapture = 500      // chars of the response kept for diagnostics
)

// Sender implements app.Uploader.
type Sender struct {
	cfg    config.API
	client *http.Client
	log    *slog.Logger
}

// New builds a Sender over the given RoundTripper (injected so tests can point it
// at an httptest server). Redirects are refused and the per-request timeout is
// applied by the client.
func New(cfg config.API, rt http.RoundTripper, log *slog.Logger) *Sender {
	return &Sender{
		cfg: cfg,
		client: &http.Client{
			Transport: rt,
			Timeout:   cfg.Timeout,
			// Why ErrUseLastResponse: we must never follow a redirect, which could
			// send the bearer token to another host. We surface the 3xx and fail.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		log: log,
	}
}

// Upload posts one voicemail. wav is the audio exactly as stored (as recorded).
func (s *Sender) Upload(ctx context.Context, v app.Voicemail, wav []byte) (app.Result, error) {
	const op = "sender.Upload"

	payloadWAV, filename, err := s.prepareAudio(v, wav)
	if err != nil {
		return app.Result{}, err // already an apperr with a kind
	}
	if len(payloadWAV) > maxAudioBytes {
		return app.Result{}, apperr.New(apperr.Permanent, op,
			fmt.Errorf("audio %d bytes exceeds the %d byte limit", len(payloadWAV), maxAudioBytes))
	}

	body, contentType, err := buildMultipart(v, payloadWAV, filename)
	if err != nil {
		return app.Result{}, apperr.New(apperr.Internal, op, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return app.Result{}, apperr.New(apperr.Internal, op, fmt.Errorf("new request: %w", err))
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")

	start := time.Now()
	resp, err := s.client.Do(req)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		// Network error, timeout, connection reset: all transient.
		return app.Result{DurationMS: elapsed}, apperr.New(apperr.Retryable, op,
			fmt.Errorf("POST %s: %w", hostOf(s.cfg.URL), err))
	}
	defer func() { _ = resp.Body.Close() }()

	snippet := readSnippet(resp.Body)
	result := app.Result{HTTPStatus: resp.StatusCode, DurationMS: elapsed, Body: snippet}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		result.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	return result, classify(op, resp.StatusCode, snippet)
}

// parseRetryAfter reads a Retry-After header: delay-seconds or an HTTP-date.
// It returns 0 when the header is absent, malformed or in the past; the caller
// then falls back to its own backoff. Ref: RFC 9110 §10.2.3.
func parseRetryAfter(h string, now time.Time) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(h); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// prepareAudio converts to 16-bit PCM when configured, and returns the bytes and
// filename to send.
func (s *Sender) prepareAudio(v app.Voicemail, wav []byte) ([]byte, string, error) {
	filename := v.AudioFilename
	if filename == "" {
		filename = "voicemail.wav"
	}
	if s.cfg.AudioFormat == config.AudioOriginal {
		return wav, filename, nil
	}
	pcm, _, err := audio.ToPCM16(wav)
	if err != nil {
		// Audio we cannot convert must not be guessed at; fail permanently so it
		// surfaces for a human rather than retrying forever.
		return nil, "", apperr.New(apperr.Permanent, "sender.prepareAudio",
			fmt.Errorf("convert %s to pcm: %w", v.ExternalID, err))
	}
	return pcm, filename, nil
}

// buildMultipart writes the form: the WAV in the "audio" file field, the metadata
// as text fields with the documented JSON names. Empty optional fields are
// omitted, matching the proof of concept and the API's "optional" fields.
func buildMultipart(v app.Voicemail, wav []byte, filename string) (body []byte, contentType string, err error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	fields := []struct{ k, v string }{
		{"external_id", v.ExternalID},
		{"received_at", v.ReceivedAt.Format(time.RFC3339)},
		{"mailbox", v.Mailbox},
		{"caller_number", v.CallerNumber},
		{"caller_name", v.CallerName},
		{"audio_filename", filename},
	}
	for _, f := range fields {
		if f.v == "" {
			continue
		}
		if err := w.WriteField(f.k, f.v); err != nil {
			return nil, "", fmt.Errorf("write field %s: %w", f.k, err)
		}
	}
	if v.DurationSeconds > 0 {
		if err := w.WriteField("duration_seconds", strconv.Itoa(v.DurationSeconds)); err != nil {
			return nil, "", fmt.Errorf("write field duration_seconds: %w", err)
		}
	}

	part, err := w.CreateFormFile("audio", filename)
	if err != nil {
		return nil, "", fmt.Errorf("create audio part: %w", err)
	}
	if _, err := part.Write(wav); err != nil {
		return nil, "", fmt.Errorf("write audio: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, "", fmt.Errorf("close multipart: %w", err)
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

// classify maps an HTTP status to an apperr kind, per the error-kinds table.
func classify(op string, status int, body string) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusConflict: // 409: record already exists → delivered
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden: // 401/403
		return apperr.New(apperr.Auth, op, fmt.Errorf("HTTP %d: %s", status, body))
	case status == http.StatusTooManyRequests: // 429
		return apperr.New(apperr.Retryable, op, fmt.Errorf("HTTP %d: %s", status, body))
	case status >= 500:
		return apperr.New(apperr.Retryable, op, fmt.Errorf("HTTP %d: %s", status, body))
	case status >= 300 && status < 400:
		// We did not follow it; a redirect from this endpoint is a misconfiguration.
		return apperr.New(apperr.Permanent, op, fmt.Errorf("HTTP %d redirect not followed", status))
	default: // 400, 422, other 4xx
		return apperr.New(apperr.Permanent, op, fmt.Errorf("HTTP %d: %s", status, body))
	}
}

func readSnippet(r io.Reader) string {
	b, err := io.ReadAll(io.LimitReader(r, maxBodyCapture))
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(b))
}

func hostOf(rawURL string) string {
	// Avoid importing net/url just for logs; the full URL has no secrets but the
	// host alone is enough context in an error chain.
	if i := indexAfterScheme(rawURL); i >= 0 {
		rest := rawURL[i:]
		for j := 0; j < len(rest); j++ {
			if rest[j] == '/' {
				return rest[:j]
			}
		}
		return rest
	}
	return rawURL
}

func indexAfterScheme(u string) int {
	const sep = "://"
	for i := 0; i+len(sep) <= len(u); i++ {
		if u[i:i+len(sep)] == sep {
			return i + len(sep)
		}
	}
	return -1
}

// ensure Sender satisfies the port.
var _ app.Uploader = (*Sender)(nil)
