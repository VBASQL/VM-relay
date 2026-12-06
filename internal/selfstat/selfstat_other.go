//go:build !windows

package selfstat

// osUsage has no portable source; Read falls back to the Go runtime's figures.
func osUsage() (privateBytes int64, handles int) { return 0, 0 }
