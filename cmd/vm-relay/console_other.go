//go:build !windows

package main

// detachConsole is a no-op off Windows: there is no console window to hide.
func detachConsole() {}
