# Avaya Voicemail → Lustigman Integration: Plan

Nov 29, 2026

## Decisions

We ship **vm-relay** today: a single Go .exe that reads Avaya Voicemail Pro over IMAP and posts each voicemail to Lustigman's API. It has a local web page for troubleshooting and installs with one command from a public GitHub repo. SMTP voicemail email goes away.

| Topic | Decision |
| --- | --- |
| Source | IMAP only (Voicemail Pro UMS, TLS on port 993), opened read-only |
| Mailboxes | 202 for development and testing, the Orders group 200 in production; set in `.env` |
| Destination | `POST https://voicemail-portal.mosaict.com/api/v1/voicemails` with a bearer token |
| SMTP | Removed. Voicemail email for the group is turned off after go-live. |
| Stack | Go, built as one `vm-relay.exe` with the web UI inside; no runtime on the PC |
| Runs as | A Windows service that starts automatically and restarts on failure |
| UI | Local web page at `http://localhost:8765`, password-protected |
| Audio copies | Kept 7 days, capped at 1 GB by default (oldest deleted first); both set in `.env` |
| Cutover | Only voicemails that arrive after go-live are sent; existing ones are marked skipped |
| Alerts | Red banner in the UI, plus Windows event log entries |
| Install | One PowerShell command from the public GitHub repo; settings in `.env`, never in code |
| Signing | Unsigned for now; a signed build can be added later without other changes |
| Payload | Multipart only, with audio as raw 16-bit PCM WAV, which Lustigman prefers because he stores it in S3; at most 10 sends per minute (agreed with Lustigman on Nov 29) |

## How it works

```
[Office LAN]                                                         [Internet]
IP Office --calls--> Voicemail Pro (10.10.47.201, UMS IMAP 993)
                          ^
                          | IMAP over TLS, read-only
                          |
Utility PC: vm-relay.exe service
  IMAP poller --> Outbox (SQLite; WAV copies 7 days / 1 GB) --> Sender --HTTPS POST--> Lustigman API
  Web UI (localhost:8765) reads the outbox                                         (voicemail-portal.mosaict.com)
```

The poller reads Avaya, the outbox holds every voicemail and its history, and the sender delivers to Lustigman. The web UI reads the outbox for troubleshooting. Connections go out only: from the PC to Avaya, and from the PC to the API.

## Behavior

Every 60 seconds vm-relay checks the mailbox, saves anything new to a local outbox, then sends whatever is due. A voicemail is marked delivered only when Lustigman's API confirms it.

**Each cycle**

1. Log in to Avaya over IMAP with a verified TLS certificate, and open the inbox read-only.
2. Compare the mailbox's UIDVALIDITY number with the stored value. If it changed, the mailbox was rebuilt: pause sending and raise an alert instead of re-sending everything.
3. For each message not yet seen, download it without marking it read (`BODY.PEEK`). Then:
   - Parse caller name, number, time and duration from the raw headers and the WAV file.
   - Save the WAV to the local audio folder.
   - Add a row to the outbox with state `new`.
4. Send due rows one at a time, at most 10 per minute, as a multipart upload: the WAV as raw bytes in the audio field (Lustigman stores it in S3), and the other fields as form fields. The audio goes as 16-bit PCM WAV, converted from µ-law or A-law if needed.
5. Clean up local audio (below) and write a heartbeat.

**Message states**

| State | Meaning | Next |
| --- | --- | --- |
| `new` | Found, not yet sent | Sent this cycle |
| `delivered` | API returned 2xx, or 409 (already exists) | Done |
| `retrying` | Timeout, network error, 429 or 5xx | Retried after 1, 2, 5, 10, then every 15 min, for up to 24 h. Any successful upload brings all waiting retries forward to the next cycle (except ones last answered 429). A longer `Retry-After` is honoured, capped at 1 h |
| `failed` | Other 4xx (bad token, bad data), or 24 h of retries | Alert; a Resend button in the UI |
| `skipped` | Was already in the mailbox at go-live | Can be sent manually from the UI |

Retries always reuse the same `external_id` (`avaya:<site>:<mailbox>:<uidvalidity>:<uid>`), so Lustigman can ignore repeats.

**Local audio cleanup** (every hour)

- Delete copies of delivered voicemails older than 7 days.
- If the folder is over 1 GB, delete the oldest *delivered* copies until it's under.
- Never delete a copy that hasn't been delivered yet. If those alone exceed the cap, raise an alert.
- Outbox rows (metadata, history, attempts) are kept for 90 days, so the UI still shows history after the audio is gone.

**Never done**: marking messages read, deleting, moving or flagging anything on Avaya, following HTTP redirects, or writing secrets to the logs.

## Configuration

All settings live in one `.env` file at `C:\ProgramData\vm-relay\.env`. The repo ships `.env.example`, and the installer copies it there and locks the file so only Administrators and the service can read it. Moving from 202 to 200 means changing two lines and restarting the service.

The full `.env.example` is included in this zip as a separate file.

`SEND_ENABLED=false` is the safety switch: a new install, or a switch to a new mailbox, runs as a dry run until someone sets it to `true`.

## Troubleshooting UI

Open `http://localhost:8765` on the PC and sign in with `UI_PASSWORD`. It is a few plain pages served by the .exe, with nothing to install.

| Page | Shows | Actions |
| --- | --- | --- |
| **Dashboard** | Service status, last successful run, last Avaya login, counts by state today and over 7 days, audio storage used vs the cap, free disk space, active alerts (red banner) | Pause or resume sending; run a cycle now |
| **Messages** | One row per voicemail: received time, caller name and number, mailbox, duration, state, sent time, number of attempts, last error. Filters by state and date, plus search by number | Open details |
| **Message details** | Every field sent, the exact request sent (audio left out), the raw Avaya headers, each attempt with its time, HTTP status, response text and duration | Play the audio in the browser; download the WAV; Resend; Mark skipped |
| **Logs** | The last 1,000 log lines, filterable by level | Download the log file |
| **Settings** | The current `.env` values, with secrets masked, and the version number | Test the Avaya login; test the API (sends nothing) |

The UI listens only on the PC itself by default. Opening it to the LAN is one `.env` change (`UI_LISTEN`).

## Install and update

Install, update and rollback all use the same command, run in PowerShell as Administrator. In these commands, `<org>` is the GitHub account that will host the repo.

**Install or update to the latest release**

```powershell
irm https://raw.githubusercontent.com/<org>/vm-relay/main/install.ps1 | iex
```

**Install a specific version (to pin or roll back)**

```powershell
$env:VMR_VERSION='v1.0.0'; irm https://raw.githubusercontent.com/<org>/vm-relay/main/install.ps1 | iex
```

**What `install.ps1` does**

1. Downloads `vm-relay.exe` and `checksums.txt` from the GitHub release, and stops if the SHA-256 checksum doesn't match.
2. Stops the service if it's running, and puts the .exe in `C:\Program Files\vm-relay\`. The previous .exe is kept as `vm-relay.prev.exe`.
3. Creates `C:\ProgramData\vm-relay\` on the first install only:
   - Copies `.env.example` to `.env` and locks it to Administrators and the service.
   - Shows free disk space, so you can set the storage cap.
4. Registers the Windows service (start automatically, restart after 1 minute on failure), then starts it.
5. Runs `vm-relay check`, which tests the Avaya login and the API, and prints the UI address.

Updates never touch `.env`, the outbox or the audio.

**On-PC commands**

| Command | Does |
| --- | --- |
| `vm-relay check` | Tests the certificate, the Avaya login, the mailbox and API reachability; sends nothing |
| `vm-relay run --once` | One cycle in the foreground, with logs on screen |
| `vm-relay status` | Counts by state, last success, alerts |
| `vm-relay uninstall` | Removes the service; keeps data unless `--purge` is given |
| `vm-relay version` | Version and build date |

## Repo and release

One public repo, `vm-relay`. GitHub Actions builds and publishes the .exe whenever a version tag is pushed. Nothing site-specific is in the code, so reusing it at another site or for another mailbox only needs a different `.env`.

```
vm-relay/
  cmd/vm-relay/        main: service, CLI commands
  internal/config/     .env loading and validation
  internal/avaya/      IMAP client, header + WAV parsing
  internal/outbox/     SQLite store, states, retention
  internal/sender/     API client, retries, throttle, PCM conversion
  internal/web/        UI handlers + embedded HTML/CSS
  internal/winsvc/     Windows service + event log
  internal/app/        the cycle: business rules behind interfaces
  internal/audio/      WAV parsing, µ-law/A-law → PCM
  internal/storage/    local WAV copies + cleanup
  internal/logx/       logging, rotation, redaction
  internal/apperr/     error kinds
  docs/                REFERENCES.md, lustigman-api.md
  testdata/            sample Avaya messages and WAVs
  install.ps1          installer / updater
  .env.example
  .github/workflows/   test on every push, release on tag
```

**Libraries** (all pure Go, so the build needs no C compiler)

- `emersion/go-imap` (v1) for IMAP
- `modernc.org/sqlite` for the outbox
- `golang.org/x/sys/windows/svc` for the Windows service and the event log
- The standard library for HTTP, TLS, templates and WAV parsing

**Release pipeline**

1. Push to main: run the tests.
2. Push a tag like `v1.0.0`: run the tests, build `vm-relay.exe` for Windows (amd64), write `checksums.txt` and publish a GitHub Release.
3. To add code signing later, insert one signing step before publishing, once a certificate exists.

**More than one mailbox on the same PC**: `vm-relay install --name vm-relay-sales --env C:\ProgramData\vm-relay-sales\.env` sets up a second, separate instance with its own data and UI port.

## Today's build

The order of work puts a working dry run on 202 first, then live sending, then the UI polish. If the day runs short, what's left is cosmetic rather than delivery.

1. **Core** (about 2 h): config loading, IMAP read-only fetch, header and WAV parsing (including the `Name (number)` fix), outbox, sender with retries, throttle and PCM conversion.
2. **Offline tests** (about 1 h): sample-message tests, plus an end-to-end run against a fake IMAP server and a fake API.
3. **Service, CLI and installer** (about 1.5 h): Windows service, event log, `check`, `run --once`, `install.ps1`, GitHub Actions release.
4. **UI** (about 2 h): Dashboard, Messages, Message details with audio playback, Logs, Settings.
5. **Retention and alerts** (about 0.5 h): hourly cleanup, the 7-day and 1 GB rules, banner and event log alerts.
6. **Release v1.0.0 and install on the utility PC**, then the on-site tests below.

The dry run on 202 can start as soon as steps 1 and 3 are done, while the UI is still being built.

Step-by-step instructions, code standards and the release pipeline are in 02-Build-Guide.md.

## Test plan

Testing happens in three stages: offline in the repo, on mailbox 202 with sending off and then on, and on 200 with sending off before it goes live.

**1. Offline (runs automatically on every push)**

- [ ] Caller formats: `Name (number)`, `"Name" <number@host>`, number only, withheld
- [ ] Dates with and without a time zone; PCM and µ-law WAV; missing attachment; audio over 20 MB
- [ ] Fake API returns 500, then 200: delivered once, with the same `external_id`
- [ ] Fake API returns 401 or 400: state `failed`, alert raised, never `delivered`
- [ ] Fake API returns a 302 redirect: not followed
- [ ] Program killed mid-cycle and restarted: no loss, no duplicate
- [ ] UIDVALIDITY changes: sending pauses and an alert is raised
- [ ] The fake IMAP server records no flag-changing, delete or expunge commands
- [ ] Cleanup: copies over 7 days and over the cap are deleted; undelivered copies are never deleted

**2. On 202 (development)**

- [ ] `vm-relay check` passes with the IP Office root certificate
- [ ] Dry run: the UI lists the messages; caller, time and duration match the phone; audio plays
- [ ] The message is still "new" on the phone afterward, and the light is still on
- [ ] With `SEND_ENABLED=true`, a test voicemail shows up in Lustigman's app with playable audio
- [ ] Resend from the UI: the record in Lustigman's app is updated, not duplicated
- [ ] Unplug the network for 10 min, then reconnect: everything catches up
- [ ] Reboot the PC: the service comes back by itself
- [ ] A wrong token produces the banner and an event log entry

**3. On 200 (production)**

- [ ] Change `IMAP_USER` and `MAILBOX_LABEL` in `.env`, keep `SEND_ENABLED=false`, run `check`
- [ ] On the first run, existing messages show as `skipped`
- [ ] Set `SEND_ENABLED=true`, leave a test voicemail, and confirm it arrives in Lustigman's app
- [ ] Turn off voicemail email for the group

**Done** when, over 2 business days on 200, every voicemail in Avaya is `delivered` in the UI and shows up in Lustigman's app.

## Needed from others

The build doesn't wait on these, but going live does.

| Item | From | Needed for |
| --- | --- | --- |
| GitHub account or organization to host `vm-relay` | You | First release |
| IP Office root certificate (exported from Web Manager) | Phone system admin | `check` on 202 |
| API bearer token | Lustigman | Live send on 202 |
| A heads-up call before each live test (no sandbox) | Lustigman | Live tests on 202 and 200 |
| UMS enabled on the Orders group, with a voicemail code and the login name | Phone system admin | Moving to 200 |
