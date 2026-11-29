package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joho/godotenv"
	"github.com/vbasql/vm-relay/internal/apperr"
)

func writeEnv(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDefaultsAndParsing(t *testing.T) {
	p := writeEnv(t, `
SITE_NAME=hf-main
IMAP_HOST=10.10.47.201
IMAP_USER=202
IMAP_PASSWORD=secret
API_TOKEN=tok
UI_PASSWORD=pw
AUDIO_MAX_MB=512
CUTOVER=since:2026-11-30
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MailboxLabel != "202" {
		t.Errorf("MailboxLabel default = %q, want 202 (from IMAP_USER)", cfg.MailboxLabel)
	}
	if cfg.AudioMaxBytes != 512*1024*1024 {
		t.Errorf("AudioMaxBytes = %d", cfg.AudioMaxBytes)
	}
	if cfg.Cutover.Mode != CutoverSince || cfg.Cutover.Since.IsZero() {
		t.Errorf("cutover not parsed: %+v", cfg.Cutover)
	}
	if cfg.PollInterval.Seconds() != 30 {
		t.Errorf("poll default = %v, want 30s", cfg.PollInterval)
	}
}

func TestLoadAggregatesErrors(t *testing.T) {
	p := writeEnv(t, `
SITE_NAME=10.0.0.1
IMAP_PORT=0
API_URL=http://insecure
AUDIO_FORMAT=flac
UI_LISTEN=bad
`)
	_, err := Load(p)
	if err == nil {
		t.Fatal("expected a config error")
	}
	if !apperr.Is(err, apperr.Config) {
		t.Errorf("kind = %s, want Config", apperr.KindOf(err))
	}
	msg := err.Error()
	for _, want := range []string{"SITE_NAME", "IMAP_PORT", "API_URL", "AUDIO_FORMAT", "UI_LISTEN"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error should mention %s; got:\n%s", want, msg)
		}
	}
}

func TestCAFileSystemMeansOSStore(t *testing.T) {
	p := writeEnv(t, "IMAP_CA_FILE=system\nIMAP_PASSWORD=x\nUI_PASSWORD=y\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.IMAP.CAFile != "" {
		t.Errorf("CAFile = %q, want empty (OS store)", cfg.IMAP.CAFile)
	}
	if err := cfg.RequireRuntime(); err != nil {
		t.Errorf("RequireRuntime with system store: %v", err)
	}
}

// .env.example is what new installs start from. godotenv reads "KEY=   # note"
// as the value "# note", so no example value may start with a comment marker.
func TestEnvExampleHasNoCommentValues(t *testing.T) {
	raw, err := godotenv.Read(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatalf("read .env.example: %v", err)
	}
	for k, v := range raw {
		if strings.HasPrefix(strings.TrimSpace(v), "#") {
			t.Errorf("%s parses as %q: move its comment to its own line", k, v)
		}
	}
}

func TestRequireRuntimeFlagsMissingSecrets(t *testing.T) {
	p := writeEnv(t, `
IMAP_CA_FILE=
IMAP_PASSWORD=
UI_PASSWORD=
SEND_ENABLED=true
API_TOKEN=
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	err = cfg.RequireRuntime()
	if err == nil {
		t.Fatal("expected RequireRuntime to flag missing secrets")
	}
	for _, want := range []string{"IMAP_PASSWORD", "UI_PASSWORD", "API_TOKEN"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("want mention of %s; got: %s", want, err.Error())
		}
	}
}

func TestRedactedMasksSecrets(t *testing.T) {
	p := writeEnv(t, "IMAP_PASSWORD=code123\nAPI_TOKEN=tok456\nUI_PASSWORD=pw789\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, s := range cfg.Redacted() {
		if s.Secret && strings.Contains(s.Value, "123") || strings.Contains(s.Value, "456") || strings.Contains(s.Value, "789") {
			t.Errorf("secret %s leaked raw value %q", s.Key, s.Value)
		}
	}
}

// A .env saved by Windows PowerShell 5.1 or Notepad starts with a UTF-8 BOM.
func TestLoadAcceptsUTF8BOM(t *testing.T) {
	p := writeEnv(t, "\xef\xbb\xbf# --- Site ---\nSITE_NAME=hf-main\nIMAP_USER=202\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load with BOM: %v", err)
	}
	if cfg.SiteName != "hf-main" {
		t.Errorf("SiteName = %q, want hf-main", cfg.SiteName)
	}
}

func TestTokenWithControlCharacterIsRejected(t *testing.T) {
	// \x16 is what Ctrl+V types into a hidden PowerShell prompt.
	p := writeEnv(t, "API_TOKEN=\x16\n")
	_, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), "API_TOKEN has an invalid character at position 1") {
		t.Fatalf("want an API_TOKEN position error, got %v", err)
	}
	if strings.Contains(err.Error(), "\x16") {
		t.Error("the error must not echo the token")
	}
}

func TestInvalidTokenChar(t *testing.T) {
	cases := []struct {
		tok  string
		want int
	}{
		{"", 0},
		{"abc.DEF-123_~+/=", 0},
		{"ab c", 3},
		{"tok\x16", 4},
		{"t\u00e9st", 2},
	}
	for _, c := range cases {
		if got := invalidTokenChar(c.tok); got != c.want {
			t.Errorf("invalidTokenChar(%q) = %d, want %d", c.tok, got, c.want)
		}
	}
}
