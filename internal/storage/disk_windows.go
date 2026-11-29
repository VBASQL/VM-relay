//go:build windows

package storage

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// freeBytes calls GetDiskFreeSpaceEx. The first out-parameter is the space
// available to the calling user, which is what the service can actually use.
// Ref: https://learn.microsoft.com/windows/win32/api/fileapi/nf-fileapi-getdiskfreespaceexw
func freeBytes(path string) (int64, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("storage: path to utf16 %s: %w", path, err)
	}
	var freeToCaller, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeToCaller, &total, &totalFree); err != nil {
		return 0, fmt.Errorf("storage: GetDiskFreeSpaceEx %s: %w", path, err)
	}
	return int64(freeToCaller), nil
}
