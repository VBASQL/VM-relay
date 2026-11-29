// Package storage keeps local WAV copies on disk and reports free space.
//
// It implements app.AudioStore (copies for UI playback and re-sending) and
// app.Disk (free space for the low-disk alert). Retention policy lives in
// internal/app; this package only does the file operations it is told to.
//
// Why base64 filenames: an external_id contains colons
// (avaya:site:mailbox:validity:uid), which are not valid in Windows filenames.
// Each id is RawURLEncoded to a safe, reversible filename so List can recover it.
//
// Must never: delete a file it was not asked to, or follow symlinks out of the
// audio directory.
package storage
