package storage

// Disk reports free space on the volume holding a path. It implements app.Disk.
// The platform-specific syscall lives in disk_windows.go / disk_unix.go.
type Disk struct{}

// NewDisk returns the free-space reporter.
func NewDisk() Disk { return Disk{} }

// FreeBytes returns the bytes available to the service on the volume at path.
func (Disk) FreeBytes(path string) (int64, error) { return freeBytes(path) }
