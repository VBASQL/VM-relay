package selfstat

import (
	"syscall"
	"unsafe"
)

var (
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGetMemoryInfo     = kernel32.NewProc("K32GetProcessMemoryInfo")
	procGetProcessHandles = kernel32.NewProc("GetProcessHandleCount")
)

// processMemoryCounters is PROCESS_MEMORY_COUNTERS_EX.
// Ref: https://learn.microsoft.com/windows/win32/api/psapi/ns-psapi-process_memory_counters_ex
type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
}

// osUsage returns private bytes and open handles; zeros if Windows refuses.
func osUsage() (privateBytes int64, handles int) {
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0
	}
	var pc processMemoryCounters
	pc.cb = uint32(unsafe.Sizeof(pc))
	if r, _, _ := procGetMemoryInfo.Call(uintptr(self), uintptr(unsafe.Pointer(&pc)), uintptr(pc.cb)); r != 0 {
		privateBytes = int64(pc.privateUsage)
	}
	var h uint32
	if r, _, _ := procGetProcessHandles.Call(uintptr(self), uintptr(unsafe.Pointer(&h))); r != 0 {
		handles = int(h)
	}
	return privateBytes, handles
}
