// Package selfstat reads how much of the PC this process is using, so vm-relay
// can warn when its own memory or handles start to build up.
package selfstat

import (
	"runtime"

	"github.com/vbasql/vm-relay/internal/app"
)

// Read returns the process's current usage. Private memory and handles come
// from the operating system where available (Windows); elsewhere memory is the
// Go runtime's total and handles are not reported.
func Read() app.ProcUsage {
	u := app.ProcUsage{Goroutines: runtime.NumGoroutine()}
	u.PrivateBytes, u.Handles = osUsage()
	if u.PrivateBytes == 0 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		u.PrivateBytes = int64(ms.Sys)
	}
	return u
}
