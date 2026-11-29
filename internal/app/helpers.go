package app

import "github.com/vbasql/vm-relay/internal/apperr"

// kindString names the apperr kind carried by err, for log lines.
func kindString(err error) string { return apperr.KindOf(err).String() }
