//go:build darwin

package hostpressure

import (
	"runtime"
	"syscall"
	"time"
)

// collect reads vm.loadavg, kern.memorystatus_vm_pressure_level,
// hw.memsize and kern.memorystatus_level with the standard library's
// sysctl (no child process, no cgo). A failed read leaves that value
// unknown; the CPU count always comes from runtime.NumCPU.
func collect(now time.Time) Snapshot {
	src := Sources{CPUs: runtime.NumCPU(), HasCPUs: true}
	if raw, err := syscall.Sysctl("vm.loadavg"); err == nil {
		src.LoadAvgRaw = []byte(raw)
	}
	if raw, err := syscall.Sysctl("kern.memorystatus_vm_pressure_level"); err == nil {
		src.MemoryPressureRaw = []byte(raw)
		src.HasMemoryPressure = true
	}
	if raw, err := syscall.Sysctl("hw.memsize"); err == nil {
		src.MemSizeRaw = []byte(raw)
		src.HasMemSize = true
	}
	if raw, err := syscall.Sysctl("kern.memorystatus_level"); err == nil {
		src.MemoryLevelRaw = []byte(raw)
		src.HasMemoryLevel = true
	}
	return FromSources(src, now, runtime.GOOS)
}
