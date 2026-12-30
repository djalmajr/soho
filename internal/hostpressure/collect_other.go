//go:build !linux && !darwin

package hostpressure

import (
	"runtime"
	"time"
)

// collect on an unsupported OS emits the same schema with every metric
// unavailable; it never substitutes an operating-system-specific estimate.
func collect(now time.Time) Snapshot {
	return FromSources(Sources{CPUs: runtime.NumCPU(), HasCPUs: true}, now, runtime.GOOS)
}
