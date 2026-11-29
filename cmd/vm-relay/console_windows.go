//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procGetConsoleWindow    = kernel32.NewProc("GetConsoleWindow")
	procGetConsoleProcesses = kernel32.NewProc("GetConsoleProcessList")
	procFreeConsole         = kernel32.NewProc("FreeConsole")
	procShowWindow          = user32.NewProc("ShowWindow")
)

const swHide = 0

// detachConsole lets the tray live without a console window.
//
// Why: vm-relay.exe is a console program, so when Task Scheduler starts the tray
// Windows gives it a console window of its own, and closing that window kills
// the tray. When this process is the only one on the console, the window exists
// only for us: hide it, then detach. When it is shared (someone ran
// `vm-relay tray` in their own shell), only detach, so the user's shell window
// is left alone and closing it no longer takes the tray down.
//
// Failures are ignored on purpose: the worst case is a visible console window,
// which is how the tray behaved before; there is nothing to log it to.
func detachConsole() {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return // no console at all
	}
	var pids [2]uint32
	n, _, _ := procGetConsoleProcesses.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n == 1 {
		_, _, _ = procShowWindow.Call(hwnd, swHide)
	}
	_, _, _ = procFreeConsole.Call()
}
