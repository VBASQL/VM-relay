# Lustigman Voicemail API — contract

This is the receiving API's contract as vm-relay implements it, versioned with the
code. It is distilled from the proof-of-concept README and the phone call of
Nov 29, 2026 (`03-Lustigman-Answers.md`). **Field names are confirmed on the
first live test call**; if any differ, change them in `internal/sender/sender.go`
and here together.

## Endpoint

```
POST https://voicemail-portal.mosaict.com/api/v1/voicemails
Authorization: Bearer <API_TOKEN>
Content-Type: multipart/form-data
```

vm-relay sends **multipart/form-data only** (Lustigman stores the audio in S3, so
raw bytes go straight there). It never sends JSON/base64, and it never follows a
redirect (the token must not reach another host).

## Fields

The WAV is the `audio` file part; the rest are text form fields. Empty optional
fields are omitted.

| Field | Part type | Required | Notes |
| --- | --- | --- | --- |
| `audio` | file | yes | 16-bit PCM WAV (µ-law/A-law converted first). ≤ 20 MB. |
| `external_id` | text | yes | `<source>:<site>:<mailbox>:<uidvalidity>:<uid>`, source `avaya` or `porta` (PortaSwitch, uidvalidity always `0`); stable across retries. |
| `received_at` | text | yes | RFC 3339, e.g. `2026-11-27T10:15:00-05:00`. |
| `mailbox` | text | no | e.g. `200`. `MAILBOX_LABEL` for Avaya, `PORTA_MAILBOX_LABEL` for PortaSwitch. |
| `caller_number` | text | no | Digits (and leading `+`); omitted when withheld. |
| `caller_name` | text | no | Display name when Avaya provides one. |
| `duration_seconds` | text | no | Integer seconds. |
| `audio_filename` | text | no | Original or `voicemail.wav`. |

## Responses

| Status | vm-relay treats it as | State |
| --- | --- | --- |
| 2xx | Saved (a 2xx means durable acceptance) | `delivered` |
| 409 | Already exists (idempotent repeat) | `delivered` |
| 401 / 403 | Token wrong or revoked | `failed` + auth alert, sending pauses; Resume re-queues these messages |
| 429 | Rate limited | `retrying`; waits at least `Retry-After` (capped at 1 h) and is not brought forward by catch-up |
| 5xx | Server error | `retrying` |
| 400 / 422 | Bad request/data | `failed` |
| 3xx | Redirect — **not followed** | `failed` |

## Idempotency

Every attempt for a voicemail reuses the same `external_id`, so a repeat (after a
lost response, or a manual Resend) updates the one record rather than creating a
duplicate. Lustigman confirmed a repeated id "probably overwrites the existing
record"; vm-relay never re-sends a delivered voicemail on its own — only the UI
Resend button does.

## Marking delivered voicemails read

With `MARK_READ_AFTER_DELIVERY=true`, vm-relay marks a voicemail read in its
mailbox (Avaya and PortaSwitch) once this API has accepted it (2xx or 409), so
mailbox housekeeping can delete it. Lustigman's own "handled" state is not
consulted; acceptance by the API is the trigger.
