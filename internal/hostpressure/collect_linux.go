//go:build linux

package hostpressure

import (
	"runtime"
	"time"
)

// collect reads the fixed kernel files with bounded reads. Every file is
// independent: one missing or malformed source does not erase valid values
// from another.
func collect(now time.Time) Snapshot {
	files := make(map[string]string, 6)
	for _, path := range []string{MeminfoPath, VMStatPath, CPUPressurePath, MemoryPressurePath, IOPressurePath, LoadAvgPath} {
		if text, ok := readBounded(path); ok {
			files[path] = text
		}
	}
	src := Sources{Files: files, CPUs: runtime.NumCPU(), HasCPUs: true}
	if text, ok := files[LoadAvgPath]; ok {
		src.LoadAvgText, src.HasLoadAvgText = text, true
	}
	return FromSources(src, now, runtime.GOOS)
}
