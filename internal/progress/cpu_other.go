//go:build !unix

package progress

import "time"

// CPUTime reports 0 on platforms without getrusage, which turns off the
// "cores busy" figures.
func CPUTime() time.Duration { return 0 }
