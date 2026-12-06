package app

import "fmt"

// ProcUsage is how much of the PC the vm-relay process is using right now.
type ProcUsage struct {
	PrivateBytes int64 // memory only this process holds
	Handles      int   // open Windows handles (0 where not reported)
	Goroutines   int
}

// ResourceLimits are the levels above which usage counts as building up. A
// healthy service sits around 75 MB, 300 handles and under 20 goroutines, so
// the defaults are several times that: early enough to act on, far from noise.
type ResourceLimits struct {
	PrivateBytes int64
	Handles      int
	Goroutines   int
}

// CheckResources raises the resources alert while any figure is over its
// limit, and clears it when all are back under.
func CheckResources(alerts *AlertSet, u ProcUsage, lim ResourceLimits) {
	var over []string
	if lim.PrivateBytes > 0 && u.PrivateBytes > lim.PrivateBytes {
		over = append(over, fmt.Sprintf("memory %d MB (limit %d MB)", u.PrivateBytes>>20, lim.PrivateBytes>>20))
	}
	if lim.Handles > 0 && u.Handles > lim.Handles {
		over = append(over, fmt.Sprintf("%d handles (limit %d)", u.Handles, lim.Handles))
	}
	if lim.Goroutines > 0 && u.Goroutines > lim.Goroutines {
		over = append(over, fmt.Sprintf("%d goroutines (limit %d)", u.Goroutines, lim.Goroutines))
	}
	if len(over) == 0 {
		alerts.Clear(AlertKeyResources)
		return
	}
	msg := "vm-relay is using more of this PC than it should: " + over[0]
	for _, o := range over[1:] {
		msg += "; " + o
	}
	alerts.Raise(AlertKeyResources, AlertError, msg+". Restart the vm-relay service to clear it, and report this.")
}

// IsSystemAlert reports whether an alert is about vm-relay or the PC it runs
// on (it is stuck, using too much, or the disk is filling), as opposed to
// Avaya, PortaSwitch or the receiving API misbehaving.
func IsSystemAlert(key string) bool {
	switch key {
	case AlertKeyStalled, AlertKeyResources, AlertKeyLowDisk, AlertKeyUndeliveredCap:
		return true
	default:
		return false
	}
}
