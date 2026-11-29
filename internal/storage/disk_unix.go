//go:build !windows

package storage

import (
	"fmt"
	"syscall"
)

// freeBytes uses statfs. Available (Bavail) is the space usable by an
// unprivileged process, which is what matters for the service.
func freeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, fmt.Errorf("storage: statfs %s: %w", path, err)
	}
	//nolint:unconvert // Bavail/Bsize types vary by platform; the conversion is needed on some.
	return int64(st.Bavail) * int64(st.Bsize), nil
}
