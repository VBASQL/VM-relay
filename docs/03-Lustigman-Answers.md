# Voicemail API: Answers from Lustigman

Nov 29, 2026

Lustigman answered by phone on Nov 29, 2026. Nothing blocks the build. Where he wasn't sure, vm-relay takes the cautious option and asks nothing more of him.

| Topic | His answer | What vm-relay does |
| --- | --- | --- |
| Same `external_id` sent twice | Not sure; probably overwrites the existing record | Never re-sends a delivered voicemail by itself. Only the Resend button in the UI does, and that updates the same record. |
| What a 2xx means | The voicemail is saved | A 2xx marks it delivered |
| `external_id` format | No restrictions | `avaya:hf-main:<mailbox>:<uidvalidity>:<uid>` |
| Rate limits | None on his side; his hosting provider may have some | One request at a time, at most 10 per minute, with longer waits after a 429 or 5xx |
| µ-law audio | Doesn't know; probably not supported | Always sends 16-bit PCM WAV, converting µ-law or A-law when needed |
| Sandbox | None | Dry run by default. Live tests only after a call to him. |
| Token | Doesn't expire | Stored in `.env`. A 401 raises an alert. |
| Network | No IP restrictions | Nothing to set up |
| Payload format | Multipart preferred: he stores the audio in S3, so raw bytes can go straight there | Multipart only: the WAV in the audio field, other fields as form fields with the JSON names (to confirm on the first test call) |

**Later, no rush:** an endpoint listing which voicemails were handled in his app would let us mark them as heard in Avaya. We'll raise it only when we're ready for that feature.
