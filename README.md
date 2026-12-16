# vm-relay

Relays voicemails from **Avaya IP Office Voicemail Pro** to **Lustigman's voicemail API**.

vm-relay runs as a Windows service on a PC inside the office network. Every 30 seconds it reads new voicemails from Voicemail Pro over IMAP (read-only), keeps a local record and audio copy of each one, and uploads it to Lustigman's API. A local web page shows every voicemail, its delivery status, retries and errors, and can play the audio.

- One `.exe`, no runtime to install
- Reading never changes anything in Avaya. Optionally (`MARK_READ_AFTER_DELIVERY=true`) a voicemail is marked read once the API has accepted it, so mailbox housekeeping can delete it; nothing is ever deleted by vm-relay
- Each voicemail delivered once, with automatic retries
- Every step logged; each failure reported as one error with its full cause
- All settings in one `.env` file; the same `.exe` works for any site or mailbox

---

## How it works

```
[Office LAN]                                                          [Internet]
IP Office ──calls──▶ Voicemail Pro (UMS IMAP, port 993)
                           ▲
                           │ IMAP over TLS, read-only
                           │
Utility PC: vm-relay service
  IMAP poller ──▶ Outbox (SQLite + WAV copies) ──▶ Sender ──HTTPS POST──▶ Lustigman API
  Web UI (localhost:8765) reads the outbox
```

Each cycle:

1. Logs in to Voicemail Pro over IMAP with a verified TLS certificate and opens the mailbox **read-only**.
2. Checks the mailbox's UIDVALIDITY. If it changed (the mailbox was rebuilt), sending pauses and an alert is raised instead of re-sending everything.
3. Downloads each new message with `BODY.PEEK`, which doesn't mark it read. It then parses the caller, time and duration, saves the WAV locally, and records the message in the outbox.
4. Uploads due messages one at a time, at most `MAX_SENDS_PER_MINUTE`, as `multipart/form-data` with the audio as 16-bit PCM WAV. µ-law and A-law recordings are converted first.
5. If `MARK_READ_AFTER_DELIVERY=true`: marks the voicemails the API accepted as **read** in their mailbox (up to 200 per mailbox per cycle). Only delivered ones; never skipped, failed or undelivered ones.
6. Cleans up old local audio copies, and history of voicemails that have **left** their mailbox (see `HISTORY_KEEP_DAYS`).

Only connections from the PC outward are used: PC → Avaya and PC → API. Nothing on the LAN is exposed to the internet.

### Message states

| State | Meaning | What happens next |
| --- | --- | --- |
| `new` | Found, not yet sent | Sent this cycle |
| `delivered` | API returned 2xx (or 409) | Done |
| `retrying` | Timeout, network error, 429 or 5xx | Retried after 1, 2, 5, 10 min, then every 15 min, for up to 24 h. As soon as any upload succeeds, all waiting retries are sent on the next cycle (except ones last answered 429). A server `Retry-After` longer than the backoff is honoured, up to 1 h |
| `failed` | Other 4xx, or 24 h of retries | Alert; can be re-sent from the UI |
| `skipped` | Already in the mailbox when vm-relay first went live | Can be sent manually from the UI |

Each voicemail's `external_id` is `<source>:<SITE_NAME>:<mailbox>:<uidvalidity>:<uid>`, e.g. `avaya:hf-main:200:1234:1635` or `porta:hf-main:200:0:42`, and retries always reuse it.

### Second source: PortaSwitch (Telinta)

Some voicemail lands on the PortaSwitch softswitch instead of Avaya. Set `PORTA_URL` and vm-relay polls that voicemail box too, every cycle, next to Avaya:

1. Signs in to the PortaBilling API as the box's account (`Session/login`).
2. Lists the box (`Account/get_mailbox_message_list`); faxes in the same box are ignored.
3. For each new message, reads its details and downloads the audio as WAV (`Account/get_mailbox_message_attachment`, `format=wav`).
4. Records it in the same outbox and sends it through the same API, labelled with `PORTA_MAILBOX_LABEL`.

Each source is handled on its own: if PortaSwitch is down or refuses the login, Avaya voicemails still go out (and the reverse). A refused login raises its own banner (`PortaSwitch login refused for mailbox …`). After a refused login vm-relay waits before trying again (5 minutes, doubling to one hour), so a wrong or expired password does not get the account locked; restarting the service tries again at once. Every log line about a mailbox carries `source=avaya|porta` and `mailbox=<label>`.

Caller numbers from PortaSwitch get the leading `1` when they are 10-digit North American numbers (Telinta sends `2633826458` where Avaya sends `12633826458`), so the same caller looks the same from both sources. Telinta gives no caller name for voicemail ("Caller #<number>"), so `caller_name` is left out.

Reading changes nothing, as with Avaya (with `MARK_READ_AFTER_DELIVERY=true`, delivered voicemails are marked read here too), with one exception. The PortaOne docs don't say whether downloading marks a message heard. So after downloading an unheard message, vm-relay re-reads its flags. If the download marked it heard, vm-relay sets it back to unheard, so the phone's message light stays on, and logs that it did. It never deletes or moves anything.

API reference: [PortaBilling Account Interface (MR127)](https://docs.portaone.com/API/mr127/AccountInterface/).

---

## Requirements

| Item | Detail |
| --- | --- |
| PC | Windows 10/11 or Windows Server, 64-bit, on the same network as Voicemail Pro, always on |
| Disk | At least 5 GB free; audio copies use up to `AUDIO_MAX_MB` (default 1 GB) |
| Network | TCP 993 to the Voicemail Pro server; outbound HTTPS (443) to the API |
| Avaya | UMS enabled on the mailbox, with a voicemail code set (the IMAP password). For a hunt group: UMS enabled on the group and a UMS Web Services license |
| Certificate | The IP Office root certificate (export it from Web Manager), so TLS can be verified |
| API | A bearer token from Lustigman |

---

## Install

Open **PowerShell as Administrator** and run:

```powershell
irm https://raw.githubusercontent.com/vbasql/vm-relay/main/install.ps1 | iex
```

The installer:

1. Downloads the latest `vm-relay.exe` and `checksums.txt` from GitHub Releases, and stops if the SHA-256 checksum doesn't match.
2. Installs the program to `C:\Program Files\vm-relay\`, keeping the previous version as `vm-relay.prev.exe`.
3. On the first install, creates `C:\ProgramData\vm-relay\` with a `.env` copied from `.env.example`, locked to Administrators and the service. It also shows free disk space.
4. Registers and starts the `vm-relay` Windows service (automatic start, restart after 1 minute on failure).
5. Runs `vm-relay check`.

Updates never touch `.env`, the outbox or the audio copies. If a new version adds settings, the installer lists them so you can add them to `.env`.

### Install a specific version (to pin or roll back)

```powershell
$env:VMR_VERSION='v1.0.0'; irm https://raw.githubusercontent.com/vbasql/vm-relay/main/install.ps1 | iex
```

---

## First run

1. Edit `C:\ProgramData\vm-relay\.env`. At minimum, set `IMAP_USER`, `IMAP_PASSWORD`, `MAILBOX_LABEL`, `API_TOKEN` and `UI_PASSWORD`.
2. Copy the IP Office root certificate to `C:\ProgramData\vm-relay\ipo-root.pem`.
3. Leave `SEND_ENABLED=false` for now, so it runs as a dry run.
4. Restart the service, then check the connection:

   ```powershell
   Restart-Service vm-relay
   vm-relay check
   ```

   `check` must report the certificate as OK, the login as OK, the mailbox with its message count, and the API as reachable. It sends nothing.
5. Open `http://localhost:8765`. Confirm that the messages are listed with the correct caller, time and duration, that the audio plays, and that on the phone the messages are still "new".
6. **Go live:** let Lustigman know you're starting (there is no sandbox), set `SEND_ENABLED=true`, run `Restart-Service vm-relay`, and watch the first sends in the UI.

On the first live run, messages already in the mailbox are marked `skipped` (`CUTOVER=new-only`), and only new voicemails are sent.

### Switching mailboxes (e.g. from test mailbox 202 to production group 200)

1. Change `IMAP_USER` and `IMAP_PASSWORD` to the new mailbox's login, and `MAILBOX_LABEL` to `200`.
2. Set `SEND_ENABLED=false`, restart, and run `vm-relay check`.
3. Check the dry run in the UI, then set `SEND_ENABLED=true` and restart.

---

## Configuration

All settings are in `C:\ProgramData\vm-relay\.env`. Restart the service after changing it. Invalid or missing values stop the service from starting, and every problem is listed at once in the event log and in `vm-relay check`.

| Setting | Default | Description |
| --- | --- | --- |
| `SITE_NAME` | `hf-main` | Site name used in `external_id`. Don't use the IP address |
| `IMAP_HOST` | `10.10.47.201` | Voicemail Pro server |
| `IMAP_PORT` | `993` | IMAP over TLS |
| `IMAP_CA_FILE` | `C:\ProgramData\vm-relay\ipo-root.pem` | IP Office root certificate used to verify TLS, or `system` to trust the Windows certificate store instead (verification stays on) |
| `IMAP_SERVER_NAME` | *(empty)* | Name on the server certificate, if it isn't the IP address |
| `IMAP_USER` | `202` | Mailbox login (for a hunt group, usually the group name) |
| `IMAP_PASSWORD` | *(empty)* | Mailbox voicemail code |
| `MAILBOX_LABEL` | `202` | Value sent to the API as `mailbox` |
| `POLL_SECONDS` | `30` | Time between cycles. Each cycle is one short read-only IMAP login |
| `PORTA_URL` | *(empty)* | PortaBilling API base of the account self-care portal, for Telinta `https://mybilling.telinta.com:8445`: account logins work only on the **account** port (8445), not the admin address. With or without `/rest`. Empty turns the PortaSwitch source off. Must be https |
| `PORTA_LOGIN` | *(empty)* | The voicemail box's account login (usually the phone number / account ID). Required when `PORTA_URL` is set |
| `PORTA_PASSWORD` | *(empty)* | The account's self-care password |
| `PORTA_API_TOKEN` | *(empty)* | An API token for `PORTA_LOGIN`, used instead of the password (needed if the account has multi-factor sign-in) |
| `PORTA_MAILBOX_LABEL` | `PORTA_LOGIN` | Value sent to the API as `mailbox` for PortaSwitch voicemails, and shown in logs |
| `API_URL` | `https://voicemail-portal.mosaict.com/api/v1/voicemails` | Lustigman endpoint |
| `API_TOKEN` | *(empty)* | Bearer token |
| `API_TIMEOUT_SECONDS` | `30` | Per-request timeout |
| `MAX_SENDS_PER_MINUTE` | `10` | Upload rate limit |
| `AUDIO_FORMAT` | `pcm` | `pcm` converts µ-law/A-law to 16-bit PCM; `original` sends the audio as recorded |
| `CUTOVER` | `new-only` | `new-only`, `all`, or `since:YYYY-MM-DD` |
| `RETRY_GIVE_UP_HOURS` | `24` | Stop retrying after this long |
| `SEND_ENABLED` | `false` | `false` is a dry run: find and save, never upload |
| `MARK_READ_AFTER_DELIVERY` | `false` | `true`: once the API accepts a voicemail, mark it **read** in its mailbox (Avaya and PortaSwitch), so mailbox housekeeping, which deletes only read messages, can clear it. The phone's message-waiting light then goes off for delivered voicemails. Skipped, failed and undelivered voicemails are never marked |
| `DATA_DIR` | `C:\ProgramData\vm-relay\data` | Outbox database and audio copies |
| `AUDIO_KEEP_DAYS` | `7` | Delete audio copies of delivered voicemails after this many days |
| `AUDIO_MAX_MB` | `1024` | Size cap for audio copies; the oldest delivered copies are deleted first |
| `HISTORY_KEEP_DAYS` | `90` | Keep message history (without audio) at least this long. A record is only removed once its voicemail is also gone from the mailbox, because the record is what stops vm-relay from sending that voicemail again. Records of a mailbox that is no longer configured are kept |
| `DISK_MIN_FREE_GB` | `5` | Warn when free disk space drops below this |
| `UI_LISTEN` | `127.0.0.1:8765` | UI address. `0.0.0.0:8765` allows access from the LAN |
| `UI_PASSWORD` | *(empty)* | Password for the UI |
| `ALERT_NO_SUCCESS_MINUTES` | `15` | Alert when nothing has succeeded for this long |
| `ALERT_BACKLOG_COUNT` | `25` | Alert when this many voicemails are waiting to be delivered |
| `ALERT_MEMORY_MB` | `400` | Alert when vm-relay's own memory passes this (normal is about 75 MB) |
| `ALERT_HANDLES` | `3000` | Alert when vm-relay's own open handles pass this (normal is about 300) |
| `ALERT_EMAIL_SCOPE` | `outages` | `system`: e-mail only vm-relay or PC trouble. `outages`: also Avaya, PortaSwitch or the API being down, once it has lasted. `all`: every alert at once |
| `ALERT_EMAIL_AFTER_MINUTES` | `10` | How long an outage must last before it is e-mailed |
| `ALERT_SMTP_HOST` | *(empty)* | SMTP server for e-mail alerts; empty turns them off |
| `ALERT_SMTP_PORT` | `587` | `587` (STARTTLS) or `465` (TLS). A server without TLS is refused unless it is on this PC |
| `ALERT_SMTP_ALLOW_PLAIN` | `false` | `true`: allow a relay that offers no encryption and takes no password |
| `ALERT_SMTP_USER` / `ALERT_SMTP_PASSWORD` | *(empty)* | Login for the SMTP server, if it needs one |
| `ALERT_EMAIL_FROM` | `ALERT_SMTP_USER` | Sender address |
| `ALERT_EMAIL_TO` | *(empty)* | Recipients, separated by commas |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

Undelivered audio is never deleted, even when it's over the cap; vm-relay raises an alert instead.

---

## Troubleshooting UI

Open `http://localhost:8765` on the PC and sign in with `UI_PASSWORD`.

| Page | Shows | Actions |
| --- | --- | --- |
| Dashboard | Service status, last success, last Avaya login, counts by state, audio storage vs cap (live, read on each page load), free disk space, alerts | Pause or resume sending; run a cycle now |
| Messages | Every voicemail: received time, source (Avaya or Softswitch), UID, caller, mailbox, duration, state, sent time, attempts, last error. 500 rows at a time, newest first, with **Load more** (up to 20,000). Numbers are shown as `+1 (845) 774-7771` (sent to the API unchanged) | Filter by state; one search box for a UID (e.g. `558810`), an ID (`avaya:hf-main:200:1:558810`, or just `porta:`), a phone number (typed any way) or a caller name |
| Message details | Fields sent, raw Avaya headers, audio format, each attempt with its time, HTTP status, response and the full error chain | Play or download the audio; Resend; Mark skipped |
| Logs | The last 1,000 log lines | Filter by level; download |
| Settings | Current settings (secrets masked), version | Test the Avaya login; test the API |

---

## Commands

Run these in PowerShell on the PC (as Administrator for `install`/`uninstall`).

| Command | Does |
| --- | --- |
| `vm-relay check` | Tests the certificate, the Avaya login, the mailbox and the API; sends nothing |
| `vm-relay run --once` | Runs one cycle in the foreground, with logs on screen |
| `vm-relay status` | Shows counts by state, the last success and any alerts |
| `vm-relay version` | Shows the version, commit and build date |
| `vm-relay tray` | Runs the system-tray companion for the signed-in user (status icon + Pause/Resume/Run now/Open console) |
| `vm-relay install --name <name> --env <path>` | Installs an extra instance (e.g. a second mailbox) with its own `.env`, data and UI port |
| `vm-relay uninstall [--purge]` | Removes the service; `--purge` also deletes data and settings |

Service control: `Start-Service vm-relay`, `Stop-Service vm-relay`, `Restart-Service vm-relay`.

---

## Staying running

Three things keep the relay going without anyone watching:

- **Every network call has a time limit** (30 s by default, `API_TIMEOUT_SECONDS`), including connecting to Voicemail Pro: TCP connect, TLS handshake and the server's greeting.
- **A watchdog** restarts the service if a cycle makes no progress for 10 minutes, whatever the cause. It cannot help if the whole PC is frozen or off; that needs a check from outside the PC.
- **Windows restarts the service** a minute after it exits unexpectedly.

### E-mail alerts

With `ALERT_SMTP_HOST` set, vm-relay e-mails you about two kinds of trouble (at most one e-mail per alert every 30 minutes).

**vm-relay or the PC it runs on**, as soon as the problem starts:

| E-mailed | When |
| --- | --- |
| Stalled | A cycle made no progress for 10 minutes; sent just before the service restarts itself |
| Resources building up | vm-relay's own memory is over `ALERT_MEMORY_MB`, or its open handles over `ALERT_HANDLES` (checked every minute) |
| Low disk space | Free space is under `DISK_MIN_FREE_GB` |
| Undelivered audio over the cap | Stored audio that cannot be deleted exceeds `AUDIO_MAX_MB` |

**Avaya, PortaSwitch or the receiving API down**, only once the outage has lasted `ALERT_EMAIL_AFTER_MINUTES` (10 by default), and once per outage. A connection that drops and comes back within that time sends nothing:

| E-mailed | When |
| --- | --- |
| Avaya or PortaSwitch not answering | Every poll of that mailbox has failed for `ALERT_EMAIL_AFTER_MINUTES` |
| Avaya or PortaSwitch login refused | The same, for a refused login |
| API token rejected | The receiving API has answered 401/403 and sending has been paused for `ALERT_EMAIL_AFTER_MINUTES` |
| Nothing delivered | Voicemails are waiting and none has been delivered for `ALERT_NO_SUCCESS_MINUTES` (the API is down or failing) |

The API is only contacted when there is a voicemail to send, so an API outage is noticed with the first voicemail that cannot be delivered, not before.

`ALERT_EMAIL_SCOPE` chooses between these: `system` e-mails only the first table, `outages` (the default) both, and `all` every alert as soon as it is raised, including a backlog, failed or unreadable voicemails and a rebuilt mailbox. Whatever the scope, every alert shows as a banner in the UI and in the logs.

A relay that accepts mail by IP address, with no password and no encryption, needs `ALERT_SMTP_ALLOW_PLAIN=true`; the alert text then crosses the network unencrypted.

Send a test with `vm-relay test-email`. E-mail comes from the service itself, so it cannot report the PC being off or frozen.

vm-relay is built to run unattended:

- It installs as a **Windows service** that **starts automatically at boot** and is
  configured so the Service Control Manager **restarts it ~1 minute after any
  failure**, so it survives reboots and crashes.
- Each cycle **recovers panics at the boundary** (one bad voicemail can't stop the
  service), **reconnects to Avaya**, and **retries delivery with backoff**, so a
  transient fault never breaks the loop.
- A **single-instance lock** on the data directory means a second copy started by
  mistake **exits immediately with a clear message** instead of running alongside
  the first and double-sending.

Because a Windows service runs in session 0 and cannot draw a tray icon, the tray
is a separate per-user process (`vm-relay tray`) that talks to the service over its
local UI. The installer registers it as the scheduled task `vm-relay tray`. It starts
at every sign-in for members of Administrators, elevated with no UAC prompt, because
it reads `UI_PASSWORD` from the locked `.env`. It is started again within 5 minutes
if it stops. The service keeps running whether or not the tray is open. To remove
it: `Unregister-ScheduledTask 'vm-relay tray' -Confirm:$false`.

---

## Logs

| Where | What |
| --- | --- |
| `C:\ProgramData\vm-relay\logs\vm-relay.log` | Everything, as JSON lines; rotated at 10 MB, kept 30 days |
| Windows Event Viewer → Application, source `vm-relay` | Warnings and errors |
| UI → Logs | The last 1,000 lines |

Each failure is logged once, with the whole chain from the step that failed down to the root cause:

```
ERROR delivery failed cycle=412 mailbox=200 uid=1635 external_id=avaya:hf-main:200:1234:1635
  attempt=3 kind=Retryable next_retry=09:19:02
  err="deliver avaya:hf-main:200:1234:1635: sender.Upload: POST voicemail-portal.mosaict.com:
       read response: connection reset by peer"
```

Passwords, codes and tokens are never logged. Caller numbers are masked to their last 4 digits.

---

## Common problems

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| `check`: certificate signed by unknown authority | Wrong or missing IP Office root certificate | Export it again from Web Manager into `IMAP_CA_FILE` |
| `check`: certificate is valid for a name, not the IP | The certificate names the server by hostname | Set `IMAP_SERVER_NAME` to that name |
| `check`: login failed | Wrong code, UMS not enabled, or (for a hunt group) wrong login name or no license | Check the mailbox's UMS setting and voicemail code; try the group name as `IMAP_USER` |
| Messages listed but nothing sent | Dry run is on | Set `SEND_ENABLED=true` and restart |
| Messages `failed` with HTTP 401 | Token wrong or revoked | Update `API_TOKEN`, restart, then press Resume: messages that failed on 401/403 are re-sent automatically |
| Messages `retrying` | API or network unreachable | Retries continue automatically; check the error chain in the message details |
| Banner: mailbox changed (UIDVALIDITY) | Mailbox rebuilt, restored or the server upgraded | Check for real new messages in the UI, then acknowledge the banner to re-baseline |
| Banner: no success in 15 minutes | PC network, Avaya or API down | Run `vm-relay check` to see which part fails |
| Banner: PortaSwitch login refused | Wrong `PORTA_LOGIN`/`PORTA_PASSWORD`, expired token, or multi-factor sign-in on the account | Fix the value (or use `PORTA_API_TOKEN`) and restart; Avaya keeps working meanwhile |
| `check` Porta: HTTP 404 / redirect refused / expected JSON | `PORTA_URL` is not the API base (wrong host, port or path) | Use the account API base, for Telinta `https://mybilling.telinta.com:8445` |
| Banner: PortaSwitch password has expired | The switch (e.g. Telinta) requires the account's password to be changed; the value in `.env` is still correct but no longer accepted | Sign in to the account's web self-care (the `PORTA_URL` address) as `PORTA_LOGIN`, set a new password, put it in `PORTA_PASSWORD` and restart. Voicemails left meanwhile are collected afterwards |
| Banner: PortaSwitch has locked the login | Too many refused logins in a row (e.g. while the password was expired) | Nothing to change in `.env`. vm-relay tries again by itself at most once an hour; if it lasts, ask the provider to unlock the account |
| `check` Porta: `Server.Session.auth_failed` although the password is right | `PORTA_URL` points at the admin address (port 443), which only accepts admin logins | Use the account port, e.g. `https://mybilling.telinta.com:8445` |
| Log: `porta: download marked the voicemail heard; set back to unheard` | The server marks messages heard on download | Informational; the message light was restored |
| Banner: voicemail(s) could not be read | A message in a mailbox has no usable audio (e.g. a format vm-relay cannot convert) | It is logged once and retried hourly, not every cycle; the banner clears when it reads fine or is deleted from the mailbox |
| Log: `cycle stalled: no progress; restarting the service` | A cycle made no progress for 10 minutes (a network call that never returned) | The service exits (code 3) and Windows restarts it after a minute; voicemails waiting in the mailbox are then picked up. If it repeats, check the Avaya / Voicemail Pro server |
| Banner: low disk space | Less than `DISK_MIN_FREE_GB` free | Free space on the PC, or lower `AUDIO_MAX_MB` / `AUDIO_KEEP_DAYS` |

---

## Security

- TLS is verified on both connections and can't be disabled.
- Avaya is read with EXAMINE and BODY.PEEK, so reading never marks anything. The only change vm-relay can make is `MARK_READ_AFTER_DELIVERY=true`: `\Seen` on voicemails the API accepted, after re-checking UIDVALIDITY. It never moves or deletes messages.
- HTTP redirects are never followed, so the token can't be sent to another host.
- `.env` is readable only by Administrators and the service.
- The UI listens on `127.0.0.1` by default and requires a password.
- A single-instance lock prevents two copies running against the same data (no double-sends).
- Voicemail audio and caller details are customer data. Local copies are kept only as long as the settings allow.

---

## Development

Requires the Go version pinned in `go.mod`, plus `golangci-lint`.

```bash
go test -race ./...                                    # all tests
golangci-lint run                                      # lint
go run ./cmd/vm-relay run --once --env ./dev.env       # one cycle locally
GOOS=windows GOARCH=amd64 go build -trimpath -o dist/vm-relay.exe ./cmd/vm-relay
```

### Project layout

```
cmd/vm-relay/        entry point: builds and wires every component
internal/app/        the cycle (business rules, behind interfaces)
internal/config/     .env loading and validation
internal/avaya/      IMAP client (read; optional mark-read after delivery), header parsing
internal/porta/      PortaSwitch (Telinta) voicemail over the PortaBilling API
internal/callerid/   caller name/number from a voicemail's From header
internal/audio/      WAV parsing, µ-law/A-law → PCM
internal/outbox/     SQLite store: states, attempts, history
internal/sender/     multipart upload, throttle, response handling
internal/storage/    local audio copies and cleanup
internal/web/        troubleshooting UI
internal/winsvc/     Windows service and event log
internal/logx/       logging, rotation, redaction
internal/apperr/     error kinds
docs/                REFERENCES.md, lustigman-api.md, plan and build guide
testdata/            scrubbed sample Avaya messages
```

Code standards (dependency injection, error wrapping, logging and comments) are in `docs/02-Build-Guide.md`.

### Releasing

```bash
git tag v1.0.1 && git push origin v1.0.1
```

GitHub Actions runs the tests and publishes `vm-relay.exe`, `checksums.txt`, `install.ps1` and `.env.example` as a GitHub Release. Then run the install command on the PC to update.

---

## Documentation

- `docs/01-Plan.md`: decisions, behavior, test plan
- `docs/02-Build-Guide.md`: how the code is built and released
- `docs/03-Lustigman-Answers.md`: agreements with the API owner
- `docs/lustigman-api.md`: the receiving API's contract
- `docs/REFERENCES.md`: RFCs and Avaya documentation cited in the code
