# H&F Avaya Voicemail Sender

## Purpose

Replace SMTP-based voicemail delivery with a lightweight Python integration that reads Avaya Voicemail Pro through UMS IMAP and posts structured voicemail records to Lustigman's existing application. No separate web interface is needed.

## Environment

- Avaya Voicemail Pro 11.1.3, Linux Application Server: `10.10.47.201`
- IMAP over TLS: TCP 993
- Test mailbox: 202 (Power User with UMS enabled)
- Production mailbox: Orders hunt group 200 (UMS authentication still unresolved)
- Windows utility PC with Python installed; use the `py` command.
- Python standard library only; no additional packages required.

## Receiving API

`POST https://voicemail-portal.mosaict.com/api/v1/voicemails`

Headers:

```http
Authorization: Bearer YOUR_TOKEN
Content-Type: application/json
```

Example payload (illustrative values):

```json
{
  "external_id": "MSG548780",
  "received_at": "2026-11-27T10:15:00-05:00",
  "caller_number": "8455350244",
  "caller_name": "Moshe Cohen",
  "mailbox": "200",
  "duration_seconds": 14,
  "audio_filename": "MSG548780.WAV",
  "audio_base64": "UklGRiQAAABXQVZF..."
}
```

Only `external_id`, `received_at` and audio are required by the receiving API. Optional fields are sent when available. The API also accepts multipart uploads using the field `audio`, with WAV, MP3, M4A, OGG or GSM files up to 20 MB. The current sender uses JSON/base64 and WAV only.

## Setup and dry run

Extract `Avaya_Voicemail_Sender_Test.zip` into `C:\IMAP APP`. Open PowerShell and run:

```powershell
cd "C:\IMAP APP\avaya_voicemail_sender"
py .\avaya_sender.py --host 10.10.47.201 --user 202 --limit 5
```

Enter the voicemail code when prompted. The dry run retrieves message metadata and audio, reports caller name, number, timestamp, duration (when supported) and audio size. It does not contact the receiving API or modify Avaya messages.

## Live delivery test

**Do not run on a mailbox containing real customer messages until the authorized delivery scope has been agreed.** Live sending requires an explicit `--uid` and confirmation. Use only an authorized disposable test message. Replace 1635 below with its actual UID.

```powershell
py .\avaya_sender.py --host 10.10.47.201 --user 202 --uid 1635 --send
```

Enter the voicemail code and the bearer token supplied privately by Lustigman. The token can also be supplied through the `VOICEMAIL_POST_TOKEN` environment variable. Do not share secrets in chat or logs.

## Field mapping

| Field | Source |
|---|---|
| external_id | Server, mailbox, IMAP UIDVALIDITY and UID, combined into a unique identifier |
| received_at | MIME Date header; message timestamp, not necessarily call start time |
| caller_number | Avaya From/Subject headers |
| caller_name | Avaya From header when available |
| mailbox | Configured mailbox (defaults to IMAP username) |
| duration_seconds | WAV frame count divided by sample rate, rounded; omitted if unsupported |
| audio_filename | Original WAV filename |
| audio_base64 | Base64-encoded WAV attachment |

The current external ID is mailbox-qualified (for example `avaya:10.10.47.201:202:123:1635`), rather than the MSG filename. Confirm this format with Lustigman.

## Delivery tracking

The sender records HTTP 2xx responses in `delivered.sqlite3` locally and skips those IDs on later runs. Failed deliveries are not marked successful. Preserve the database between runs. A lost HTTP response after server acceptance can still result in a duplicate; the receiving API should implement idempotency using `external_id`. Confirm whether 2xx means durable acceptance.

## Current status and blockers

- Verified: TLS IMAP connectivity, authentication to 202, listing messages, caller metadata and downloading WAV audio.
- Caller ID name issue: resolved according to the customer-side testing.
- Sender: preliminary manual test application; live POST not yet verified.
- Verify duration extraction and date parsing on the live server. The revised sender treats RFC 5322 `-0000` timestamps as UTC and rejects other timezone-less dates.
- Confirm UIDVALIDITY availability and external ID format on the actual server.
- Resolve UMS access to Orders mailbox 200 before production.
- Obtain token, confirm duplicate handling, and agree on historical versus new-message delivery.
- Add a production cutover policy, secure credential storage, scheduling, retry/backoff and monitoring before unattended production use.

## Security

Use verified TLS for IMAP and HTTPS for the receiving API. Restrict access to the host and mailbox credentials. The sender opens Avaya read-only and does not mark, delete or expunge messages. Treat audio and caller metadata as confidential customer data. Do not disable certificate verification in production.
