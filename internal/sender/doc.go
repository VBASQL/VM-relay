// Package sender uploads one voicemail to Lustigman's API and classifies the
// result into an apperr.Kind the cycle can act on.
//
// Contract (03-Lustigman-Answers.md, docs/lustigman-api.md):
//   - multipart/form-data only; the WAV goes in the "audio" file field (stored in
//     S3), the rest as form fields using the documented JSON names.
//   - 16-bit PCM WAV; µ-law/A-law is converted first unless AUDIO_FORMAT=original.
//   - the same external_id on every attempt, so repeats update one record.
//   - 2xx (and 409 "already exists") mean delivered.
//
// Must never: follow an HTTP redirect (the bearer token must not be sent to
// another host), or log the token or the audio bytes.
package sender
