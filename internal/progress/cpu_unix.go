//go:build unix

package progress

import (
	"syscall"
	"time"
)

// CPUTime returns the processor time the process has used so far, user plus
// system, across all its threads. It returns 0 where that is not available.
func CPUTime() time.Duration {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return 0
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}
