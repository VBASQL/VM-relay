package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestPortaOffByDefault(t *testing.T) {
	cfg, err := Load(writeEnv(t, "IMAP_PASSWORD=x\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Porta.Enabled() {
		t.Error("Porta should be off when PORTA_URL is empty")
	}
}

func TestPortaParsedAndNormalised(t *testing.T) {
	cfg, err := Load(writeEnv(t, `
PORTA_URL=https://mybilling.example.com:8445/rest/
PORTA_LOGIN=12125550100
PORTA_PASSWORD=pw
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := cfg.Porta
	if !p.Enabled() || p.URL != "https://mybilling.example.com:8445" {
		t.Errorf("URL = %q, want the bare base", p.URL)
	}
	if p.Label != "12125550100" {
		t.Errorf("Label default = %q, want PORTA_LOGIN", p.Label)
	}
}

func TestPortaRejectsHTTPAndMissingLogin(t *testing.T) {
	_, err := Load(writeEnv(t, "PORTA_URL=http://mybilling.example.com\n"))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"PORTA_URL must be an absolute https URL", "PORTA_LOGIN must be set"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestPortaNeedsPasswordOrTokenAtRuntime(t *testing.T) {
	cfg, err := Load(writeEnv(t, `
IMAP_PASSWORD=x
IMAP_CA_FILE=system
UI_PASSWORD=pw
PORTA_URL=https://mybilling.example.com
PORTA_LOGIN=acc
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.RequireRuntime(); err == nil || !strings.Contains(err.Error(), "PORTA_PASSWORD") {
		t.Errorf("RequireRuntime = %v, want a PORTA_PASSWORD problem", err)
	}
}

func TestRedactedMasksPortaSecrets(t *testing.T) {
	cfg, err := Load(writeEnv(t, "PORTA_URL=https://h\nPORTA_LOGIN=a\nPORTA_PASSWORD=hunter2\nPORTA_API_TOKEN=tok\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, s := range cfg.Redacted() {
		if s.Value == "hunter2" || s.Value == "tok" {
			t.Errorf("%s leaked its secret", s.Key)
		}
	}
}

func TestMarkReadAfterDelivery(t *testing.T) {
	cfg, err := Load(writeEnv(t, "IMAP_PASSWORD=x\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MarkRead {
		t.Error("MARK_READ_AFTER_DELIVERY must default to false")
	}
	cfg, err = Load(writeEnv(t, "IMAP_PASSWORD=x\nMARK_READ_AFTER_DELIVERY=true\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.MarkRead {
		t.Error("MARK_READ_AFTER_DELIVERY=true not read")
	}
}

func TestSMTPOffByDefaultAndParsed(t *testing.T) {
	cfg, err := Load(writeEnv(t, "IMAP_PASSWORD=x\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.SMTP.Enabled() || cfg.BacklogCount != 25 {
		t.Errorf("defaults: smtp enabled=%v backlog=%d, want off and 25", cfg.SMTP.Enabled(), cfg.BacklogCount)
	}
	cfg, err = Load(writeEnv(t, `
ALERT_SMTP_HOST=smtp.example.com
ALERT_SMTP_USER=alerts@example.com
ALERT_SMTP_PASSWORD=hunter2
ALERT_EMAIL_TO=a@example.com, b@example.com
ALERT_BACKLOG_COUNT=10
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	s := cfg.SMTP
	if s.Port != 587 || s.From != "alerts@example.com" || len(s.To) != 2 || cfg.BacklogCount != 10 {
		t.Errorf("parsed = %+v backlog=%d", s, cfg.BacklogCount)
	}
	for _, set := range cfg.Redacted() {
		if set.Value == "hunter2" {
			t.Errorf("%s leaked the SMTP password", set.Key)
		}
	}
}

func TestSMTPRejectsMissingOrBadAddresses(t *testing.T) {
	_, err := Load(writeEnv(t, "ALERT_SMTP_HOST=smtp.example.com\nALERT_EMAIL_FROM=Relay <r@example.com>\n"))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"ALERT_EMAIL_FROM must be an e-mail address", "ALERT_EMAIL_TO must list at least one address"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestEmailScopeAndPlainRelay(t *testing.T) {
	cfg, err := Load(writeEnv(t, "IMAP_PASSWORD=x\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.EmailOutages || cfg.EmailAll || cfg.EmailAfter != 10*time.Minute {
		t.Errorf("defaults: outages=%v all=%v after=%s, want outages after 10m", cfg.EmailOutages, cfg.EmailAll, cfg.EmailAfter)
	}
	cfg, err = Load(writeEnv(t, `
ALERT_EMAIL_SCOPE=system
ALERT_SMTP_HOST=relay.example.net
ALERT_SMTP_PORT=2525
ALERT_SMTP_ALLOW_PLAIN=true
ALERT_EMAIL_FROM=noreply@example.net
ALERT_EMAIL_TO=a@example.com
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.EmailOutages || cfg.EmailAll || !cfg.SMTP.AllowPlain || cfg.SMTP.Port != 2525 {
		t.Errorf("parsed: outages=%v all=%v smtp=%+v", cfg.EmailOutages, cfg.EmailAll, cfg.SMTP)
	}

	_, err = Load(writeEnv(t, `
ALERT_SMTP_HOST=relay.example.net
ALERT_SMTP_ALLOW_PLAIN=true
ALERT_SMTP_USER=u@example.net
ALERT_SMTP_PASSWORD=hunter2
ALERT_EMAIL_TO=a@example.com
`))
	if err == nil || !strings.Contains(err.Error(), "ALERT_SMTP_ALLOW_PLAIN=true cannot be combined with ALERT_SMTP_USER") {
		t.Errorf("plain relay with a login: err = %v, want it refused", err)
	}
	if _, err := Load(writeEnv(t, "ALERT_EMAIL_SCOPE=everything\n")); err == nil {
		t.Error("an unknown ALERT_EMAIL_SCOPE should be refused")
	}
}
