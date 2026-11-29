# vm-relay Build Guide

## Ground rules

Every file in the repo follows these seven rules. A pull request that breaks one isn't merged, even on a rush day.

1. **No globals, no hidden dependencies.** Every component receives what it needs through its constructor. Only `main.go` builds the real objects (dependency injection).
2. **Interfaces at the edges.** Avaya, the API, the disk, the clock and the logger sit behind small interfaces, so each part can be tested with a fake and swapped without touching the logic.
3. **One error, full chain.** Every layer wraps the error it receives with what it was doing (`fmt.Errorf("fetch uid %d: %w", uid, err)`). It is logged exactly once, at the top of the cycle, so one log line tells the whole story from "cycle 42" down to "TLS: certificate signed by unknown authority".
4. **No silent paths.** Every branch that skips, retries, converts, deletes or gives up writes a log line saying what happened and why. No empty `if err != nil {}` and no ignored return values (the linter enforces this).
5. **Comments explain *why*, with a reference.** The code shows *what*. Comments explain the reason, and link the RFC, the Avaya document or the Lustigman README when behavior depends on one.
6. **Secrets never leave `.env`.** They never appear in logs, errors, the UI or test fixtures. Caller numbers are masked to their last 4 digits in logs.
7. **Configuration over code.** Anything site-specific (hosts, mailboxes, limits, paths) comes from `.env`, so the same .exe works for any site.

## Step 1: Create the repo

Setting up the repo takes about 15 minutes with the GitHub CLI (`gh`) and Go installed. `<org>` is your GitHub account.

```bash
# Public repo: the code holds no secrets; .env never leaves the PC
gh repo create <org>/vm-relay --public --clone \
  --description "Relays Avaya Voicemail Pro messages to Lustigman's voicemail API"
cd vm-relay
go mod init github.com/<org>/vm-relay

mkdir -p cmd/vm-relay \
  internal/{app,config,avaya,audio,outbox,sender,storage,web,winsvc,logx,apperr} \
  testdata/messages .github/workflows

# Dependencies: pure Go, so the build needs no C compiler
go get github.com/emersion/go-imap@v1        # IMAP client + in-memory test server
go get modernc.org/sqlite                    # outbox database
go get golang.org/x/sys/windows             # Windows service + event log
go get github.com/joho/godotenv              # .env loading
go get gopkg.in/natefinch/lumberjack.v2      # rotating log files
```

**Files to add on day one**

| File | Holds |
| --- | --- |
| `.gitignore` | `*.exe`, `dist/`, `.env`, `data/`, `*.sqlite3`, `*.wav` (outside `testdata/`) |
| `.env.example` | Every setting from the plan, with a comment per line; no real values |
| `README.md` | What it does, the install command, a link to this doc |
| `.golangci.yml` | Linters: `errcheck`, `wrapcheck`, `govet`, `staticcheck`, `revive` (exported items must have comments) |
| `.github/dependabot.yml` | Weekly updates for Go modules and GitHub Actions |
| `LICENSE` | MIT, if other sites or companies may reuse it; otherwise "All rights reserved" |

**Repo settings** (GitHub → Settings)

- Branches: protect `main` by requiring the CI check to pass, with no direct pushes once v1.0.0 is out.
- Actions: allow workflows to create releases (Workflow permissions: read and write).

**Package map**

| Package | Responsibility | Depends on |
| --- | --- | --- |
| `cmd/vm-relay` | Composition root: reads config, builds everything, picks service or CLI mode | all |
| `internal/app` | The cycle: harvest → outbox → send → cleanup. Business rules only | interfaces only |
| `internal/config` | Loads and validates `.env` into a typed `Config` | — |
| `internal/avaya` | IMAP read-only client, header parsing | go-imap |
| `internal/audio` | WAV header parsing, duration, µ-law/A-law → PCM | — |
| `internal/outbox` | SQLite store: states, attempts, history | sqlite |
| `internal/sender` | Multipart upload, throttle, response classification | net/http |
| `internal/storage` | Local WAV copies, 7-day and size-cap cleanup | os |
| `internal/web` | Troubleshooting UI (embedded templates) | app read-only views |
| `internal/winsvc` | Windows service wrapper + event log | x/sys/windows |
| `internal/logx` | slog setup, file rotation, redaction | lumberjack |
| `internal/apperr` | Error kinds (retryable, permanent, config) and helpers | — |

## Step 2: Local development

You can develop on any machine; Go cross-compiles the Windows .exe. Only the service wrapper needs a real Windows PC to test.

**Tools**: the latest stable Go (pin the version in `go.mod`), `golangci-lint`, `gh`, and VS Code with the Go extension.

**Daily loop**

```bash
go run ./cmd/vm-relay run --once --env ./dev.env    # one cycle in the foreground, logs on screen
go test -race ./...                                 # all tests; must stay green
golangci-lint run                                   # same checks as CI
GOOS=windows GOARCH=amd64 go build -trimpath -o dist/vm-relay.exe ./cmd/vm-relay
```

**Three ways to run while developing**

| Mode | Avaya | API | When |
| --- | --- | --- | --- |
| Fakes | In-memory IMAP server loaded from `testdata/messages` | `httptest` fake that records uploads | Most of the work, on any machine |
| Dry run on 202 | Real (VPN or on site) | Not called (`SEND_ENABLED=false`) | Checking parsing against real messages |
| Live on 202 | Real | Real, after a heads-up call to Lustigman | Final checks |

**Capture real samples early**: the first dry run on 202 should save 3–5 real messages, with headers and WAV, into `testdata/messages`. These samples are real customer audio and caller numbers, so before committing them, replace the caller numbers with `555` test numbers and the audio with a short tone of the same format. From then on, every parsing test runs against Avaya's real header layout.

## Architecture and dependency injection

The business logic in `internal/app` knows only interfaces. `main.go` is the one place that builds the real objects and wires them together. Tests wire fakes in their place.

**The interfaces** (`internal/app/ports.go`)

```go
// Package app holds vm-relay's business rules: find new voicemails, record them,
// deliver them, clean up. It knows nothing about IMAP, HTTP, SQLite or Windows;
// those live behind the interfaces below so each can be faked in tests and
// replaced without touching this package.
package app

// MailSource lists and fetches voicemails without changing them.
// Why read-only: Voicemail Pro treats "read" as "heard" and turns off the phone's
// message light. See plan §Behavior, and RFC 3501 §6.4.5 (BODY.PEEK).
type MailSource interface {
    Snapshot(ctx context.Context) (Snapshot, error)       // UIDVALIDITY + all UIDs
    Fetch(ctx context.Context, uid uint32) (RawMessage, error)
}

// Outbox is the durable record of every voicemail seen and its delivery state.
// It is the watermark: a UID not in the outbox is new.
type Outbox interface {
    Known(ctx context.Context, mailbox string, validity, uid uint32) (bool, error)
    Add(ctx context.Context, v Voicemail) error
    Due(ctx context.Context, now time.Time, limit int) ([]Voicemail, error)
    RecordAttempt(ctx context.Context, id string, a Attempt) error
}

// Uploader delivers one voicemail to Lustigman's API.
type Uploader interface {
    Upload(ctx context.Context, v Voicemail, wav []byte) (Result, error)
}

// AudioStore keeps local WAV copies for playback in the UI.
type AudioStore interface {
    Save(id string, wav []byte) error
    Load(id string) ([]byte, error)
    Cleanup(ctx context.Context, keep time.Duration, maxBytes int64, delivered func(id string) bool) (CleanupReport, error)
}

// Clock exists so tests can control time for retries and retention.
type Clock interface{ Now() time.Time }
```

**The service built from them** (`internal/app/relay.go`)

```go
// Relay runs one cycle at a time. Every dependency is passed in, never created
// here, so a test can run a full cycle against fakes in milliseconds.
type Relay struct {
    src    MailSource
    box    Outbox
    up     Uploader
    audio  AudioStore
    clock  Clock
    log    *slog.Logger
    cfg    Settings // only the values the logic needs, not the whole .env
}

func NewRelay(src MailSource, box Outbox, up Uploader, audio AudioStore,
    clock Clock, log *slog.Logger, cfg Settings) *Relay { ... }
```

**The composition root** (`cmd/vm-relay/main.go`)

```go
cfg, err := config.Load(envPath)              // fails fast with every bad setting listed
logger := logx.New(cfg.Log)                   // file + console + event log
src := avaya.NewIMAPSource(cfg.IMAP, logger)  // real Avaya
box := outbox.Open(cfg.DataDir, logger)       // real SQLite
up := sender.New(cfg.API, http.DefaultTransport, logger)
audio := storage.NewDiskStore(cfg.AudioDir, logger)
relay := app.NewRelay(src, box, up, audio, app.SystemClock{}, logger, cfg.App())
ui := web.New(box, audio, relay, cfg.UI, logger)
```

Because every part is passed in, adding a second mailbox, a different destination or a read-status sync later means one new implementation of an interface, not changes inside `app`.

## Errors: one error, full chain

A failure produces exactly one log entry. That entry reads from the outermost step down to the root cause, and carries a kind that decides what happens next.

**The rules**

1. **Wrap, don't log, on the way up.** Each layer adds what it was doing with `%w`: `fmt.Errorf("upload %s: %w", id, err)`. Lower layers never log an error they return, so nothing is logged twice or out of context.
2. **Log once, at the boundary.** The boundaries are where an error stops travelling:
   - per message: the cycle loop logs it and stores it on the outbox row as `last_error`
   - per cycle: `Relay.RunCycle` logs it
   - per process: `main` logs it and writes it to the event log
3. **Classify with a kind, not by matching strings.** `apperr` defines the kinds below. Callers check them with `errors.As`, and the kind survives any amount of wrapping.
4. **Recover panics at the cycle boundary.** A panic is turned into an `Internal` error with its stack trace, so one bad message can't stop the service.
5. **Never lose the cause.** Use `errors.Join` when cleanup fails after an earlier error, so both appear in the chain.

**Error kinds** (`internal/apperr`)

| Kind | Examples | What happens |
| --- | --- | --- |
| `Retryable` | Timeout, connection reset, HTTP 429 or 5xx, IMAP connection dropped | Retry with growing delays (plan §Behavior) |
| `Permanent` | HTTP 400 or 422, no WAV attachment, audio over 20 MB | Row set to `failed`, UI banner, event log warning |
| `Auth` | IMAP login refused, HTTP 401 or 403 | Sending pauses, red banner, event log error |
| `Config` | Missing or invalid `.env` value, unreadable certificate | Service refuses to start, listing every problem at once |
| `Integrity` | UIDVALIDITY changed, outbox database corrupt | Sending pauses until someone acknowledges it in the UI |
| `Internal` | A recovered panic, or a bug | Logged with stack trace; that message is retried next cycle |

**The helper**

```go
// E is vm-relay's error: a kind for deciding what to do, an operation for
// humans, and the wrapped cause so errors.Is / errors.As still work
// (https://go.dev/blog/go1.13-errors).
type E struct {
    Kind Kind
    Op   string // e.g. "sender.Upload"
    Err  error
}
func (e *E) Error() string { return e.Op + ": " + e.Err.Error() }
func (e *E) Unwrap() error { return e.Err }
```

**What the single log line looks like**

```
2026-11-30T09:14:02-05:00 ERROR delivery failed cycle=412 mailbox=200 uid=1635
  external_id=avaya:hf-main:200:1234:1635 attempt=3 kind=Retryable next_retry=09:19:02
  err="deliver avaya:hf-main:200:1234:1635: sender.Upload: POST voicemail-portal.mosaict.com:
       read response: read tcp 10.10.47.50:52114->52.1.2.3:443: connection reset by peer"
```

The UI's message details page shows the same chain for each attempt, so the logs aren't needed to see why a message failed.

## Logging

Every step of every cycle leaves a structured log line, so any question about a voicemail ("was it seen? sent? why not?") can be answered from the logs or the UI without guessing.

**Where logs go**

| Destination | What | Format |
| --- | --- | --- |
| `C:\ProgramData\vm-relay\logs\vm-relay.log` | Everything at the configured level | JSON lines; rotated at 10 MB, 30 days kept |
| Console | Everything, during `run --once` and `check` | Readable text |
| Windows event log (source `vm-relay`) | Warnings and errors only | One entry per problem, with the full error chain |
| UI Logs page | The last 1,000 lines of the file | Filterable table |

**Fields on every line**: `time`, `level`, `msg`, `version`, `cycle`, plus whichever apply: `mailbox`, `uid`, `external_id`, `attempt`, `duration_ms`, `http_status`, `kind`, `err`.

**What each step logs**

| Step | Level | Message and key fields |
| --- | --- | --- |
| Start | INFO | `service started`: version, `.env` path, settings with secrets masked |
| Cycle begins and ends | DEBUG / INFO | `cycle start`, then `cycle done` with counts (found, new, sent, retried, failed) and duration |
| IMAP connect and login | DEBUG | Host, TLS version, certificate subject, login time |
| Mailbox snapshot | INFO | UIDVALIDITY, message count, new count |
| UIDVALIDITY changed | ERROR | Old and new values; sending paused |
| New message found | INFO | UID, `external_id`, received time, masked caller, duration, audio format |
| Audio converted | INFO | From format (µ-law or A-law) to PCM, sizes before and after |
| Skipped at cutover | INFO | UID, reason `baseline` |
| Upload attempt | DEBUG | `external_id`, attempt, bytes |
| Upload result | INFO / WARN | HTTP status, duration, the response body's first 500 characters on failure |
| Throttle wait | DEBUG | Wait time |
| Retry scheduled | WARN | Next retry time, error chain |
| Gave up | ERROR | Attempts, first and last error |
| Cleanup | INFO | Files deleted, bytes freed, folder size vs cap, free disk space, undelivered files kept |
| Low disk space | WARN | Free GB vs `DISK_MIN_FREE_GB` |
| UI action (resend, pause, skip) | INFO | Action, `external_id`, source IP |
| Shutdown | INFO | Reason, whether a cycle was in progress |

**Redaction** is done in one place: a custom `slog` handler in `internal/logx`. It runs on every line, so no caller can forget it.

- Any attribute named `password`, `token`, `code` or `authorization` becomes `[redacted]`.
- `caller_number` is masked to its last 4 digits (`***0244`).
- Audio bytes and request bodies are never logged; only their sizes are.

## Comments

Comments say *why* the code does something and *where the rule comes from*; the code itself shows *what*. A reader new to Avaya or IMAP should be able to follow any file without asking anyone.

**The standard**

- Every package has a `doc.go` that says what the package is responsible for, what it must never do, and which documents govern it.
- Every exported type and function has a comment, enforced by the `revive` linter.
- Any decision that isn't obvious gets a `Why:` line. Any behavior that follows an external rule gets a `Ref:` line with the link.
- Workarounds for Avaya quirks are marked `AVAYA:`, so they can be found again after an upgrade.
- No commented-out code; git keeps the history.

**Example**

```go
// parseCaller extracts the caller's name and number from Avaya's From header.
//
// Why: Voicemail Pro writes the caller as `Name (8455350244)`. In RFC 5322 the
// parenthesised part is a *comment*, so standard address parsers drop it and the
// number is lost (this happened in the proof of concept). We therefore read the
// raw header text before any address parsing.
// Ref: RFC 5322 §3.2.2 (comments) https://www.rfc-editor.org/rfc/rfc5322#section-3.2.2
// AVAYA: format confirmed against samples in testdata/messages (mailbox 202).
//
// Returns an empty number (not an error) for withheld caller ID; Lustigman's
// fields are optional (docs/lustigman-api.md).
func parseCaller(rawFrom, subject string) (name, number string) { ... }
```

**References to cite**

Keep these links in `docs/REFERENCES.md`, and copy the Lustigman README into `docs/lustigman-api.md` so the API contract is versioned with the code.

| Topic | Reference |
| --- | --- |
| IMAP: read-only SELECT, UIDs, UIDVALIDITY, `BODY.PEEK` | [RFC 3501](https://www.rfc-editor.org/rfc/rfc3501) |
| Message headers and dates | [RFC 5322](https://www.rfc-editor.org/rfc/rfc5322) |
| Encoded names in headers (`=?utf-8?...?=`) | [RFC 2047](https://www.rfc-editor.org/rfc/rfc2047) |
| MIME attachments | [RFC 2045](https://www.rfc-editor.org/rfc/rfc2045), [RFC 2046](https://www.rfc-editor.org/rfc/rfc2046) |
| Multipart upload | [RFC 7578](https://www.rfc-editor.org/rfc/rfc7578) |
| µ-law and A-law audio | [ITU-T G.711](https://www.itu.int/rec/T-REC-G.711) |
| WAV header (format tags 1, 6, 7) | [Microsoft WAVEFORMATEX](https://learn.microsoft.com/en-us/windows/win32/api/mmreg/ns-mmreg-waveformatex) |
| Error wrapping | [Go blog: errors in Go 1.13](https://go.dev/blog/go1.13-errors) |
| Structured logging | [log/slog](https://pkg.go.dev/log/slog) |
| Windows service and event log | [x/sys/windows/svc](https://pkg.go.dev/golang.org/x/sys/windows/svc) |
| IMAP library | [emersion/go-imap v1](https://pkg.go.dev/github.com/emersion/go-imap) |
| Voicemail Pro ports | [Avaya: Voicemail Pro ports](https://documentation.avaya.com/en-us/home/bundle/ip-office/IPOfficeSystemMonitor/IP_Office_ports/Voicemail_pro_ports.html) |
| UMS and voicemail settings | [Avaya: user voicemail settings](https://documentation.avaya.com/en-us/home/bundle/ip-office/IPOfficeManager_12_3/system-configurationsettings/User_Settings/Config_forms_voicemail3.html) |
| Hunt group mailboxes | [Avaya: configuring hunt group voicemail](https://documentation.avaya.com/en-us/home/bundle/ip-office/IPOfficeVMProAdmin_12_2/mailbox-access-andcontrol/Hunt_group_voicemail/Configuring_hunt_group_voicemail.html) |
| Lustigman API | `docs/lustigman-api.md` (from his README) |

## Testing

Every test except the service wrapper runs on any machine in seconds, against the same interfaces production uses. The test scenarios themselves are listed in the plan's Test plan section; this covers how to build them.

| Layer | Tool | What it proves |
| --- | --- | --- |
| Parsing and audio | Table tests over `testdata/messages` (real Avaya layout, scrubbed) | Caller, date, duration and format for every sample; µ-law → PCM output matches a reference file |
| Outbox | Real SQLite in a temp folder | State changes, retry times, the 90-day history purge, restart safety |
| Sender | `httptest.NewTLSServer` with scripted responses | Multipart fields arrive correctly; 2xx, 401, 422, 429, 5xx, a redirect and a slow response are each handled per the error kinds |
| IMAP client | go-imap v1's in-memory server over TLS, with a wrapper that records every command | Read-only SELECT, `BODY.PEEK` only; any STORE, COPY or EXPUNGE fails the test |
| Whole cycle | `app.Relay` wired to the fakes above plus a fake clock | Find → send → retry → give up; baseline cutover; UIDVALIDITY change; a crash mid-cycle followed by a restart |
| UI | `httptest` against `web` handlers | Login required; secrets masked; Resend and Pause act on the right message |
| Windows service | Manual on the utility PC | Install, start at boot, restart after a crash, event log entries |

**Commands**

```bash
go test -race -cover ./...                         # everything
go test ./internal/avaya -run TestParseCaller -v   # one area while working on it
go test ./internal/app -run TestCycle -count=20    # repeat to catch timing bugs
```

**Targets**: at least 80% coverage in `app`, `avaya`, `audio` and `sender`. The `-race` flag is always on. Every bug found later gets a test that reproduces it before it's fixed.

## CI and release

There are two workflows. Every push is linted and tested on Linux and Windows, and every `v*` tag produces a GitHub Release with the .exe, checksums, the installer and `.env.example`. Pin each action to its current major version when you create the files.

**`.github/workflows/ci.yml`**

```yaml
# Why two OSes: the logic is tested on Linux (fast), and the Windows service and
# file-path code only compile and run on Windows.
name: ci
on: [push, pull_request]
jobs:
  test:
    strategy:
      matrix: { os: [ubuntu-latest, windows-latest] }
    runs-on: ${{ matrix.os }}
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: { go-version-file: go.mod }
      - run: go vet ./...
      - run: go test -race -cover ./...
  lint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: { go-version-file: go.mod }
      - uses: golangci/golangci-lint-action@v6
```

**`.github/workflows/release.yml`**

```yaml
# Runs only on version tags. The version and commit are baked into the .exe so
# the UI, logs and `vm-relay version` always show exactly what is running.
name: release
on:
  push:
    tags: ['v*']
permissions:
  contents: write          # needed to create the GitHub Release
jobs:
  release:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: { go-version-file: go.mod }
      - run: go test -race ./...
      - name: Build Windows exe
        env: { GOOS: windows, GOARCH: amd64, CGO_ENABLED: '0' }
        run: |
          go build -trimpath \
            -ldflags "-s -w -X main.version=${GITHUB_REF_NAME} -X main.commit=${GITHUB_SHA}" \
            -o dist/vm-relay.exe ./cmd/vm-relay
          cp install.ps1 .env.example dist/
          cd dist && sha256sum * > checksums.txt
      - name: Publish release
        env: { GH_TOKEN: '${{ github.token }}' }
        run: gh release create "$GITHUB_REF_NAME" dist/* --generate-notes
```

**Cutting a release**

```bash
git tag v1.0.0 && git push origin v1.0.0    # CI builds and publishes in about 2 minutes
```

Use semantic versions: a patch number (`v1.0.1`) for fixes, a minor number (`v1.1.0`) for features such as read-status sync. A tag that fails its tests publishes nothing.

## Deploy to the utility PC

Going from a tag to running on the PC takes about 10 minutes, and every step is the same each time.

1. **Release**: push the tag and wait for the release workflow to go green.
2. **Install or update**: on the PC, in PowerShell as Administrator:

   ```powershell
   irm https://raw.githubusercontent.com/<org>/vm-relay/main/install.ps1 | iex
   ```
3. **First install only**:
   - Fill in `C:\ProgramData\vm-relay\.env` (the IMAP code, the API token, `UI_PASSWORD`).
   - Copy the IP Office root certificate to `ipo-root.pem`.
   - Leave `SEND_ENABLED=false`.
4. **Check**: run `vm-relay check`. It must report the certificate as OK, the login as OK, the mailbox with its message count, and the API as reachable.
5. **Dry run**: open `http://localhost:8765` and confirm the messages appear with correct caller, time, duration and playable audio.
6. **Go live**: call Lustigman, set `SEND_ENABLED=true`, and restart the service (`Restart-Service vm-relay`). Watch the first sends in the UI.
7. **Roll back** if needed: run the install command with `$env:VMR_VERSION='v1.0.0'` set to the previous tag. The `.env` and data are untouched.

**What `install.ps1` must do safely**

- Refuse to run without Administrator rights, with a clear message.
- Stop if the checksum doesn't match, before stopping the running service.
- Keep the previous .exe as `vm-relay.prev.exe`, and log each step to `install.log` next to it.
- Never overwrite an existing `.env`. If `.env.example` gained new settings, list them so they can be added.

## Definition of done for v1.0.0

v1.0.0 ships when every box below is ticked.

**Code**

- [ ] Every package has a `doc.go`; every exported item has a comment; external rules have `Ref:` links
- [ ] `golangci-lint` is clean, with no unchecked errors and every error wrapped with context
- [ ] No globals; all dependencies are injected in `main.go`
- [ ] No secrets in the repo, in logs or in the UI (checked by grepping the logs after a test run)

**Behavior**

- [ ] Every branch in the step table under Logging produces its log line (checked in the cycle tests)
- [ ] Each failure shows as one log line with the full chain, and the same chain appears in the UI
- [ ] Read-only on Avaya, proven by the command-recording IMAP test and by the phone's light on 202
- [ ] Multipart upload accepted by Lustigman on 202, with the field names confirmed on the call
- [ ] Throttle, retries, the cutover baseline, the UIDVALIDITY pause, and the 7-day and 1 GB cleanup all tested

**Delivery**

- [ ] CI is green on Linux and Windows; a release is published by a tag
- [ ] The one-line install works on a clean Windows PC, and updating keeps `.env` and data
- [ ] `vm-relay check` passes on the utility PC; the UI loads and plays audio
- [ ] `README.md` covers install, `.env`, the UI and troubleshooting; `docs/REFERENCES.md` and `docs/lustigman-api.md` are present
