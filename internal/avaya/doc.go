// Package avaya reads voicemails from Avaya IP Office Voicemail Pro over IMAP
// and parses them into app.RawMessage.
//
// Reading never changes anything: Voicemail Pro treats a message marked \Seen
// as "heard" and turns off the phone's message-waiting light. So the mailbox is
// opened with EXAMINE (not SELECT) and every fetch uses BODY.PEEK.
//
// The one write is MarkRead, used only with MARK_READ_AFTER_DELIVERY=true and
// only for messages the API has accepted: a silent UID STORE +FLAGS (\Seen), so
// Voicemail Pro housekeeping (which deletes only read messages) can clear them.
// This package never issues COPY, MOVE, EXPUNGE or a delete.
// Ref: RFC 3501 §6.3.2 (EXAMINE), §6.4.5 (FETCH BODY.PEEK), §6.4.6 (STORE),
// §2.3.1.1 (UIDVALIDITY).
//
// Caller-ID parsing lives in internal/callerid, shared with the PortaSwitch
// source: Voicemail Pro writes the caller as "Name (8455350244)", where RFC 5322
// treats the parenthesised part as a comment, so a standard address parser drops
// the number. Ref: RFC 5322 §3.2.2.
package avaya
