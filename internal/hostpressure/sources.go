package hostpressure

import (
	"io"
	"os"
)

// Fixed kernel files; no path comes from configuration or the environment.
const (
	MeminfoPath        = "/proc/meminfo"
	VMStatPath         = "/proc/vmstat"
	CPUPressurePath    = "/proc/pressure/cpu"
	MemoryPressurePath = "/proc/pressure/memory"
	IOPressurePath     = "/proc/pressure/io"
)

// maxSourceBytes bounds every read: a file that needs more than this is
// treated as unreadable rather than draining memory.
const maxSourceBytes = 1 << 20

// Sources holds the texts of successfully read fixed files. A missing key
// means that measurement is unavailable; it is not read as an empty healthy
// value. Tests use the same boundary to inject fixtures.
type Sources struct {
	Files map[string]string
}

// Collect is the OS read boundary. Production binds it to the platform
// implementation at compile time; tests replace it with fixture-backed data.
// No environment variable changes it.
var Collect = collect

// readBounded reads one fixed path up to the bound. A read error, a missing
// file and a truncated file are all reported as unavailable.
func readBounded(path string) (string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxSourceBytes+1))
	if err != nil || len(data) > maxSourceBytes {
		return "", false
	}
	return string(data), true
}
