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
	files := make(map[string]string, 5)
	for _, path := range []string{MeminfoPath, VMStatPath, CPUPressurePath, MemoryPressurePath, IOPressurePath} {
		if text, ok := readBounded(path); ok {
			files[path] = text
		}
	}
	return FromSources(Sources{Files: files}, now, runtime.GOOS)
}
