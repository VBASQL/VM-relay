// Package avaya reads voicemails from Avaya IP Office Voicemail Pro over IMAP,
// strictly read-only, and parses them into app.RawMessage.
//
// Read-only is the whole point: Voicemail Pro treats a message marked \Seen as
// "heard" and turns off the phone's message-waiting light. So the mailbox is
// opened with EXAMINE (not SELECT) and every fetch uses BODY.PEEK, and this
// package never issues STORE, COPY, MOVE or EXPUNGE.
// Ref: RFC 3501 §6.3.2 (EXAMINE), §6.4.5 (FETCH BODY.PEEK), §2.3.1.1 (UIDVALIDITY).
//
// Caller-ID parsing lives in internal/callerid, shared with the PortaSwitch
// source: Voicemail Pro writes the caller as "Name (8455350244)", where RFC 5322
// treats the parenthesised part as a comment, so a standard address parser drops
// the number. Ref: RFC 5322 §3.2.2.
package avaya
