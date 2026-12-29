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
	LoadAvgPath        = "/proc/loadavg"
)

// maxSourceBytes bounds every read: a file that needs more than this is
// treated as unreadable rather than draining memory.
const maxSourceBytes = 1 << 20

// Sources holds the texts of successfully read fixed files. A missing key
// means that measurement is unavailable; it is not read as an empty healthy
// value. Tests use the same boundary to inject fixtures.
//
// The machine fields carry the non-file inputs: LoadAvgText is the
// /proc/loadavg text (Linux), LoadAvgRaw the raw vm.loadavg sysctl buffer
// (macOS), MemoryPressureRaw the raw
// kern.memorystatus_vm_pressure_level sysctl buffer (macOS), and CPUs the
// logical CPU count. A flag false means the read did not happen.
type Sources struct {
	Files map[string]string

	LoadAvgText       string
	HasLoadAvgText    bool
	LoadAvgRaw        []byte
	MemoryPressureRaw []byte
	HasMemoryPressure bool
	MemSizeRaw        []byte
	HasMemSize        bool
	MemoryLevelRaw    []byte
	HasMemoryLevel    bool
	CPUs              int
	HasCPUs           bool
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
