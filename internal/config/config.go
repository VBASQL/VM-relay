package config

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/vbasql/vm-relay/internal/apperr"
)

// Config is the whole validated configuration, grouped by the component that uses
// each part. main.go passes each sub-struct to the component that needs it.
type Config struct {
	SiteName string

	IMAP  IMAP
	Porta Porta
	API   API
	UI    UI
	Log   Log

	MailboxLabel string
	PollInterval time.Duration

	Cutover         Cutover
	RetryGiveUp     time.Duration
	SendEnabled     bool
	MarkRead        bool // MARK_READ_AFTER_DELIVERY
	AlertNoSuccess  time.Duration
	BacklogCount    int           // ALERT_BACKLOG_COUNT
	MemoryLimitMB   int           // ALERT_MEMORY_MB: vm-relay's own memory
	HandleLimit     int           // ALERT_HANDLES: vm-relay's own open handles
	EmailAll        bool          // ALERT_EMAIL_SCOPE=all: every alert, as soon as it is raised
	EmailOutages    bool          // ALERT_EMAIL_SCOPE=outages (default): also outages that last
	EmailAfter      time.Duration // ALERT_EMAIL_AFTER_MINUTES: how long an outage must last
	SMTP            SMTP          // e-mail alerts; off unless ALERT_SMTP_HOST is set
	DataDir         string
	AudioDir        string
	AudioKeepDays   time.Duration
	AudioMaxBytes   int64
	HistoryKeepDays time.Duration
	DiskMinFreeGB   int64

	EnvPath string // where this came from, for logs and the UI
}

// IMAP holds everything the Avaya client needs.
type IMAP struct {
	Host       string
	Port       int
	CAFile     string
	ServerName string // SNI / verification name when the cert does not name the IP
	User       string
	Password   string
	Timeout    time.Duration
}

// SMTP holds the optional e-mail alert settings.
type SMTP struct {
	Host     string
	Port     int
	User     string
	Password string
	From     string
	To       []string
	// AllowPlain lets mail go to a relay that offers no encryption and takes no
	// password (ALERT_SMTP_ALLOW_PLAIN). A password is never sent without TLS.
	AllowPlain bool
}

// Enabled reports whether e-mail alerts are configured.
func (s SMTP) Enabled() bool { return s.Host != "" }

// Addr is host:port for dialling.
func (i IMAP) Addr() string { return net.JoinHostPort(i.Host, strconv.Itoa(i.Port)) }

// Porta holds the optional PortaSwitch (e.g. Telinta) voicemail source. It is
// off unless PORTA_URL is set. It signs in to the PortaBilling API as the
// account that owns the voicemail box (the account's self-care login).
type Porta struct {
	URL      string // PortaBilling API base, e.g. https://mybilling.telinta.com:8445 (account port, no /rest)
	Login    string // account login (usually the phone number / account ID)
	Password string // account self-care password, or
	Token    string // an API token for that login, used instead of the password
	Label    string // sent to the API as "mailbox" and shown in logs
	Timeout  time.Duration
}

// Enabled reports whether the PortaSwitch source is configured.
func (p Porta) Enabled() bool { return p.URL != "" }

// API holds everything the sender needs.
type API struct {
	URL            string
	Token          string
	Timeout        time.Duration
	MaxSendsPerMin int
	AudioFormat    AudioFormat
	MailboxLabel   string // sent as the "mailbox" form field
	SiteName       string // used in external_id
	SendEnabled    bool
	RetryGiveUp    time.Duration
}

// UI holds the web server's listen address and password.
type UI struct {
	Listen   string
	Password string
	Version  string // filled by main from build info
}

// Log holds logging configuration.
type Log struct {
	Level   string
	Dir     string
	Console bool // text to stderr as well as JSON to file (set for run --once / check)
}

// AudioFormat selects whether µ-law/A-law is converted before sending.
type AudioFormat string

// Audio format options for AUDIO_FORMAT.
const (
	AudioPCM      AudioFormat = "pcm"      // convert µ-law/A-law to 16-bit PCM
	AudioOriginal AudioFormat = "original" // send the audio exactly as recorded
)

// CutoverMode is how the first run treats messages already in the mailbox.
type CutoverMode int

// Cutover modes for CUTOVER.
const (
	CutoverNewOnly CutoverMode = iota // mark pre-existing messages skipped
	CutoverAll                        // send everything in the mailbox
	CutoverSince                      // send messages received on/after Cutover.Since
)

// Cutover is the parsed CUTOVER setting.
type Cutover struct {
	Mode  CutoverMode
	Since time.Time // valid only when Mode == CutoverSince
}

// Load reads and validates the .env file at path. On any problem it returns a
// single Config-kind error naming every issue, so nothing starts with half-valid
// settings.
func Load(path string) (*Config, error) {
	const op = "config.Load"
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, apperr.New(apperr.Config, op, fmt.Errorf("read %s: %w", path, err))
	}
	// Why strip a UTF-8 byte-order mark: Windows PowerShell 5.1 and Notepad add one
	// when saving "UTF-8", and godotenv rejects it as a bad variable name.
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	raw, err := godotenv.Unmarshal(string(data))
	if err != nil {
		return nil, apperr.New(apperr.Config, op, fmt.Errorf("parse %s: %w", path, err))
	}

	v := &validator{raw: raw}
	cfg := &Config{EnvPath: path}

	cfg.SiteName = v.str("SITE_NAME", "hf-main")
	// Why reject an IP as the site name: it ends up in external_id, and an IP can
	// change while the site does not (01-Plan.md, .env.example comment).
	if net.ParseIP(cfg.SiteName) != nil {
		v.errf("SITE_NAME must be a site name, not an IP address (got %q)", cfg.SiteName)
	}

	cfg.IMAP = IMAP{
		Host:       v.str("IMAP_HOST", "10.10.47.201"),
		Port:       v.intRange("IMAP_PORT", 993, 1, 65535),
		CAFile:     caFile(v.str("IMAP_CA_FILE", `C:\ProgramData\vm-relay\ipo-root.pem`)),
		ServerName: v.str("IMAP_SERVER_NAME", ""),
		User:       v.str("IMAP_USER", "202"),
		Password:   v.secret("IMAP_PASSWORD"),
		Timeout:    time.Duration(v.intRange("API_TIMEOUT_SECONDS", 30, 1, 600)) * time.Second,
	}
	if cfg.IMAP.Host == "" {
		v.errf("IMAP_HOST must be set")
	}

	cfg.MailboxLabel = v.str("MAILBOX_LABEL", cfg.IMAP.User)
	cfg.Porta = v.porta()
	cfg.PollInterval = time.Duration(v.intRange("POLL_SECONDS", 30, 5, 3600)) * time.Second

	apiURL := v.str("API_URL", "https://voicemail-portal.mosaict.com/api/v1/voicemails")
	// Why enforce https: the bearer token must never leave over plain HTTP.
	if u, perr := url.Parse(apiURL); perr != nil || u.Scheme != "https" || u.Host == "" {
		v.errf("API_URL must be an absolute https URL (got %q)", apiURL)
	}

	cfg.API = API{
		URL:            apiURL,
		Token:          v.secret("API_TOKEN"),
		Timeout:        time.Duration(v.intRange("API_TIMEOUT_SECONDS", 30, 1, 600)) * time.Second,
		MaxSendsPerMin: v.intRange("MAX_SENDS_PER_MINUTE", 10, 1, 600),
		AudioFormat:    v.audioFormat("AUDIO_FORMAT", AudioPCM),
		MailboxLabel:   cfg.MailboxLabel,
		SiteName:       cfg.SiteName,
	}
	// Why check the characters: Ctrl+V into a hidden PowerShell prompt stores a
	// control character instead of the token, and Go then refuses the
	// Authorization header on every request with a cryptic error. Name the key
	// and position only; never echo the token.
	if pos := invalidTokenChar(cfg.API.Token); pos > 0 {
		v.errf("API_TOKEN has an invalid character at position %d (a control character, space or non-ASCII; "+
			"often from pasting with Ctrl+V into a hidden prompt). Enter it again", pos)
	}

	// PortaSwitch calls share the API timeout.
	cfg.Porta.Timeout = cfg.API.Timeout

	cfg.Cutover = v.cutover("CUTOVER")
	cfg.RetryGiveUp = time.Duration(v.intRange("RETRY_GIVE_UP_HOURS", 24, 1, 24*30)) * time.Hour
	cfg.SendEnabled = v.boolean("SEND_ENABLED", false)
	cfg.MarkRead = v.boolean("MARK_READ_AFTER_DELIVERY", false)
	cfg.API.SendEnabled = cfg.SendEnabled
	cfg.API.RetryGiveUp = cfg.RetryGiveUp

	cfg.DataDir = v.str("DATA_DIR", `C:\ProgramData\vm-relay\data`)
	cfg.AudioDir = filepath.Join(cfg.DataDir, "audio")
	cfg.AudioKeepDays = time.Duration(v.intRange("AUDIO_KEEP_DAYS", 7, 1, 3650)) * 24 * time.Hour
	cfg.AudioMaxBytes = int64(v.intRange("AUDIO_MAX_MB", 1024, 1, 1<<20)) * 1024 * 1024
	cfg.HistoryKeepDays = time.Duration(v.intRange("HISTORY_KEEP_DAYS", 90, 1, 3650)) * 24 * time.Hour
	cfg.DiskMinFreeGB = int64(v.intRange("DISK_MIN_FREE_GB", 5, 0, 1<<20))
	cfg.AlertNoSuccess = time.Duration(v.intRange("ALERT_NO_SUCCESS_MINUTES", 15, 1, 10080)) * time.Minute
	cfg.BacklogCount = v.intRange("ALERT_BACKLOG_COUNT", 25, 1, 100000)
	cfg.MemoryLimitMB = v.intRange("ALERT_MEMORY_MB", 400, 50, 1<<20)
	cfg.HandleLimit = v.intRange("ALERT_HANDLES", 3000, 100, 1<<24)
	switch scope := strings.ToLower(v.str("ALERT_EMAIL_SCOPE", "outages")); scope {
	case "system":
	case "outages":
		cfg.EmailOutages = true
	case "all":
		cfg.EmailAll = true
	default:
		v.errf("ALERT_EMAIL_SCOPE must be system, outages or all (got %q)", scope)
	}
	cfg.EmailAfter = time.Duration(v.intRange("ALERT_EMAIL_AFTER_MINUTES", 10, 1, 1440)) * time.Minute
	cfg.SMTP = v.smtp()

	cfg.UI = UI{
		Listen:   v.str("UI_LISTEN", "127.0.0.1:8765"),
		Password: v.secret("UI_PASSWORD"),
	}
	if _, _, perr := net.SplitHostPort(cfg.UI.Listen); perr != nil {
		v.errf("UI_LISTEN must be host:port (got %q)", cfg.UI.Listen)
	}

	cfg.Log = Log{
		Level: v.logLevel("LOG_LEVEL", "info"),
		Dir:   filepath.Join(filepath.Dir(cfg.DataDir), "logs"),
	}

	if len(v.errs) > 0 {
		return nil, apperr.New(apperr.Config, op, fmt.Errorf("%d problem(s) in %s:\n  - %s",
			len(v.errs), path, strings.Join(v.errs, "\n  - ")))
	}
	return cfg, nil
}

// invalidTokenChar returns the 1-based position of the first character that
// cannot appear in a bearer token, or 0 when the token is fine (or empty).
// Allowed: printable ASCII without spaces, a superset of RFC 6750's b64token.
func invalidTokenChar(tok string) int {
	for i, r := range []rune(tok) {
		if r < 0x21 || r > 0x7e {
			return i + 1
		}
	}
	return 0
}

// caFile maps IMAP_CA_FILE to the path buildTLS loads. The value "system" means
// "trust the operating system's certificate store" and maps to "" (no custom
// pool). Verification stays on either way; only the trusted roots differ.
//
// Why a keyword rather than an empty value: an empty value already means "use the
// default path", and changing that would silently drop the pinned certificate on
// existing installs.
func caFile(v string) string {
	if strings.EqualFold(v, "system") {
		return ""
	}
	return v
}

// RequireRuntime adds the checks that only matter when actually running (as
// opposed to parsing): secrets and the certificate must be present. check and the
// service call this; tests that only parse do not.
//
// Why separate: config.Load validates shape so the UI and `version` work even
// with an incomplete .env, while running needs the live credentials.
func (c *Config) RequireRuntime() error {
	const op = "config.RequireRuntime"
	var problems []string
	if c.IMAP.Password == "" {
		problems = append(problems, "IMAP_PASSWORD is empty (the mailbox voicemail code)")
	}
	if c.UI.Password == "" {
		problems = append(problems, "UI_PASSWORD is empty (the web UI would be unprotected)")
	}
	if c.SendEnabled && c.API.Token == "" {
		problems = append(problems, "API_TOKEN is empty but SEND_ENABLED=true")
	}
	if c.IMAP.CAFile != "" {
		if _, err := os.Stat(c.IMAP.CAFile); err != nil {
			problems = append(problems, fmt.Sprintf("IMAP_CA_FILE not readable: %v", err))
		}
	}
	if c.SMTP.Enabled() && c.SMTP.User != "" && c.SMTP.Password == "" {
		problems = append(problems, "ALERT_SMTP_USER is set but ALERT_SMTP_PASSWORD is empty")
	}
	if c.Porta.Enabled() && c.Porta.Password == "" && c.Porta.Token == "" {
		problems = append(problems, "PORTA_URL is set but PORTA_PASSWORD and PORTA_API_TOKEN are both empty")
	}
	if len(problems) > 0 {
		return apperr.New(apperr.Config, op, fmt.Errorf("%d problem(s):\n  - %s",
			len(problems), strings.Join(problems, "\n  - ")))
	}
	return nil
}
