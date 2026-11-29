// Package audio parses WAV containers and converts telephony audio to 16-bit PCM.
//
// Responsibility: read a WAV header well enough to report its format, channel
// count, sample rate and duration, and convert µ-law (format tag 7) or A-law
// (format tag 6) samples to linear 16-bit PCM (format tag 1). Nothing here does
// IMAP, HTTP or disk I/O.
//
// Why PCM: Lustigman's API stores the audio in S3 and "probably" does not decode
// µ-law (03-Lustigman-Answers.md), so vm-relay always sends 16-bit PCM WAV unless
// AUDIO_FORMAT=original.
//
// Must never: panic on malformed input. Avaya recordings and their containers are
// untrusted; every parse returns an error instead of crashing the cycle.
//
// Ref:
//   - WAV / WAVEFORMATEX, format tags 1/6/7:
//     https://learn.microsoft.com/en-us/windows/win32/api/mmreg/ns-mmreg-waveformatex
//   - µ-law and A-law companding: ITU-T G.711 https://www.itu.int/rec/T-REC-G.711
package audio
