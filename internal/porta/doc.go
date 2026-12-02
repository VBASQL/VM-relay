// Package porta reads voicemails from a PortaSwitch softswitch (PortaOne; also
// sold white-labelled, e.g. by Telinta) through the PortaBilling JSON API, and
// implements app.MailSource.
//
// It signs in as the account that owns the voicemail box and uses four
// account-realm methods:
//
//	POST /rest/Session/login                         login + password (or API token) → access_token
//	POST /rest/Account/get_mailbox_message_list      every voicemail/fax: message_uid, from, to, delivery_date, flags, voicemail_duration, fax_pages
//	POST /rest/Account/get_mailbox_message_details   one message: subject, flags, body_structures (attachment file names)
//	POST /rest/Account/get_mailbox_message_attachment the audio file itself, format=wav (binary body)
//
// Ref: PortaBilling Account Interface API, MR127,
// https://docs.portaone.com/API/mr127/AccountInterface/ (machine-readable spec:
// https://docs.portaone.com/API/mr127/AccountInterface.json).
//
// Reading never changes anything, as with Avaya: a heard message turns the
// phone's message-waiting light off. The docs do not say whether downloading an
// attachment sets \Seen, so where the server reports flags the source re-reads
// them after each download and, if the download marked the message heard, sets
// it back (Account/set_mailbox_messages_flag, remove_flag Seen).
//
// The only other write is MarkRead (set_flag Seen), used only with
// MARK_READ_AFTER_DELIVERY=true and only for messages the API has accepted.
// Nothing here deletes or moves a message.
//
// Message ids: message_uid is the mailbox's IMAP UID behind the PortaSIP media
// server; the API exposes no UIDVALIDITY, so the snapshot reports 0.
//
// Errors: a failed call returns HTTP 500 with {"faultcode","faultstring"}. The
// fault codes are not enumerated in the docs, so faults are classified by their
// code: anything about auth, login, session, password or token is apperr.Auth
// (after one fresh login, which covers an expired session); other "Client."
// faults are apperr.Permanent; the rest are apperr.Retryable. See classify.
package porta
