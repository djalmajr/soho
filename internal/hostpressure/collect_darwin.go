//go:build darwin

package hostpressure

import (
	"runtime"
	"syscall"
	"time"
)

// collect reads vm.loadavg and
// kern.memorystatus_vm_pressure_level with the standard library's sysctl
// (no child process, no cgo). A failed read leaves that value unknown;
// the CPU count always comes from runtime.NumCPU.
func collect(now time.Time) Snapshot {
	src := Sources{CPUs: runtime.NumCPU(), HasCPUs: true}
	if raw, err := syscall.Sysctl("vm.loadavg"); err == nil {
		src.LoadAvgRaw = []byte(raw)
	}
	if raw, err := syscall.Sysctl("kern.memorystatus_vm_pressure_level"); err == nil {
		src.MemoryPressureRaw = []byte(raw)
		src.HasMemoryPressure = true
	}
	return FromSources(src, now, runtime.GOOS)
}
