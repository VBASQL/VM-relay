# testdata

Sample Avaya messages and WAVs used by the offline tests.

The parsing and audio tests build their fixtures in code (see
`internal/avaya/parse_test.go` and `internal/audio/audio_test.go`), so no binary
samples are required to run `go test ./...`.

## Adding real samples (scrubbed)

The first dry run on mailbox 202 is the time to capture 3–5 real messages, so the
parsing tests run against Avaya's actual header layout. These are **real customer
audio and caller numbers**, so before committing anything here:

1. Replace every caller number with a `555` test number.
2. Replace the audio with a short tone of the **same format** (PCM / µ-law / A-law)
   so the format detection and conversion paths are still exercised.
3. Keep the header structure (From, Subject, Date, Content-Type) intact — that is
   the point of the sample.

Put each scrubbed message under `testdata/messages/` as a `.eml` file and add a
table-test case that loads it. Never commit un-scrubbed customer data (the
`.gitignore` blocks stray `*.wav` outside `testdata/`).
