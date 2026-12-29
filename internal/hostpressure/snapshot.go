// Package hostpressure reports a read-only host snapshot without Herdr,
// configuration or state. The parser is pure: OS reads live behind Collect,
// and tests hand fixtures to FromSources instead of setting an environment
// override in production code.
package hostpressure

import "time"

// SchemaVersion is the version of the JSON contract printed by `soho pressure --json`.
const SchemaVersion = 1

// Snapshot is the portable schema. Every numeric field is a pointer so an
// unavailable measurement is null, never a synthetic healthy zero.
type Snapshot struct {
	Schema     int     `json:"schema"`
	CapturedAt string  `json:"captured_at"`
	OS         string  `json:"os"`
	Memory     Memory  `json:"memory"`
	Swap       Swap    `json:"swap"`
	SwapIO     SwapIO  `json:"swap_io"`
	PSI        PSI     `json:"psi"`
	Machine    Machine `json:"machine"`
}

// Machine holds the queue's machine-pressure inputs: the 1-minute load
// average, the logical CPU count, and the memory state. Memory is a
// pressure level on macOS ("normal", "warn" or "critical") and
// "unknown" where no level exists; on Linux MemoryAvailablePercent
// (MemAvailable as a percent of MemTotal) carries the memory input
// instead. Unknown values are null, never zero.
//
// MemoryTotalBytes and MemoryAvailableBytes carry the raw memory
// totals the queue's fit checks need: MemTotal and MemAvailable on
// Linux, and hw.memsize with kern.memorystatus_level (a percentage
// of the memory available) on macOS. Swap never counts.
type Machine struct {
	LoadOneMinute          *float64 `json:"load_one_minute"`
	CPUs                   *int     `json:"cpus"`
	Memory                 string   `json:"memory"`
	MemoryAvailablePercent *float64 `json:"memory_available_percent"`
	MemoryTotalBytes       *int64   `json:"memory_total_bytes"`
	MemoryAvailableBytes   *int64   `json:"memory_available_bytes"`
}

// Memory holds /proc/meminfo's MemAvailable and MemTotal, in bytes.
type Memory struct {
	Available      bool   `json:"available"`
	AvailableBytes *int64 `json:"available_bytes"`
	TotalBytes     *int64 `json:"total_bytes"`
}

// Swap holds /proc/meminfo's SwapTotal and the derived used bytes. A total of
// zero with available=true means swap is disabled; missing or malformed input
// leaves available=false and both values null.
type Swap struct {
	Available  bool   `json:"available"`
	TotalBytes *int64 `json:"total_bytes"`
	UsedBytes  *int64 `json:"used_bytes"`
}

// SwapIO holds the cumulative swap-in and swap-out page counters of
// /proc/vmstat (pswpin and pswpout).
type SwapIO struct {
	Available     bool    `json:"available"`
	InPagesTotal  *uint64 `json:"in_pages_total"`
	OutPagesTotal *uint64 `json:"out_pages_total"`
}

// PSI holds the three Linux pressure-stall resources. Each some/full line
// has its own availability: CPU.Full is always unavailable on Linux, while
// CPU.Some and memory/I/O some/full keep their own observations.
type PSI struct {
	CPU    PSIResource `json:"cpu"`
	Memory PSIResource `json:"memory"`
	IO     PSIResource `json:"io"`
}

// PSIResource separates the two Linux PSI stall modes.
type PSIResource struct {
	Some PSIStall `json:"some"`
	Full PSIStall `json:"full"`
}

// PSIStall reports the pressure-stall averages of one some/full line. The
// averages are percentages over 10, 60 and 300 seconds; total is the
// cumulative stall time in microseconds. This is stall time, not CPU
// utilization. Linux has no system-level CPU `full` metric: the compatibility
// line in /proc/pressure/cpu always reads zero, so the snapshot reports
// CPU.Full as unavailable even when that line is present.
type PSIStall struct {
	Available     bool     `json:"available"`
	Avg10Percent  *float64 `json:"avg10_percent"`
	Avg60Percent  *float64 `json:"avg60_percent"`
	Avg300Percent *float64 `json:"avg300_percent"`
	TotalUSec     *uint64  `json:"total_usec"`
}

// FromSources builds a snapshot from bounded file texts. It is pure: the same
// inputs and time always produce the same JSON-ready value. On a non-Linux OS
// the schema is returned with every metric unavailable, with no invented data.
func FromSources(sources Sources, now time.Time, goos string) Snapshot {
	snap := Snapshot{
		Schema:     SchemaVersion,
		CapturedAt: now.UTC().Format(time.RFC3339),
		OS:         goos,
		Machine:    Machine{Memory: "unknown"},
	}
	if sources.HasCPUs && sources.CPUs >= 1 {
		cpus := sources.CPUs
		snap.Machine.CPUs = &cpus
	}
	// Load: raw vm.loadavg (macOS) first, then the /proc/loadavg text.
	if len(sources.LoadAvgRaw) > 0 {
		if load, ok := parseLoadAvgRaw(sources.LoadAvgRaw); ok {
			snap.Machine.LoadOneMinute = &load
		}
	} else if sources.HasLoadAvgText {
		if load, ok := parseLoadAvgText(sources.LoadAvgText); ok {
			snap.Machine.LoadOneMinute = &load
		}
	} else if text, ok := sources.Files[LoadAvgPath]; ok {
		if load, ok := parseLoadAvgText(text); ok {
			snap.Machine.LoadOneMinute = &load
		}
	}
	if sources.HasMemoryPressure && len(sources.MemoryPressureRaw) > 0 {
		if level, ok := parseMemoryPressureRaw(sources.MemoryPressureRaw); ok {
			snap.Machine.Memory = level
		}
	}
	// macOS totals: hw.memsize alone gives the total. The level
	// (a percentage of the memory available) only gates the
	// available memory, and so only check 3: without it the
	// total is still known and checks 1 and 2 work.
	if sources.HasMemSize && len(sources.MemSizeRaw) > 0 {
		if total, ok := parseMemSizeRaw(sources.MemSizeRaw); ok {
			snap.Machine.MemoryTotalBytes = int64Ptr(total)
			if sources.HasMemoryLevel && len(sources.MemoryLevelRaw) > 0 {
				if level, ok := parseMemoryLevelRaw(sources.MemoryLevelRaw); ok && level >= 0 && level <= 100 {
					snap.Machine.MemoryAvailableBytes = int64Ptr(total * int64(level) / 100)
				}
			}
		}
	}
	if goos != "linux" {
		return snap
	}
	if text, ok := sources.Files[MeminfoPath]; ok {
		// parseKBFields bounds every kB value, so these conversions fit.
		fields := parseKBFields(text, meminfoKeys...)
		if total, ok := fields["MemTotal"]; ok {
			snap.Memory.TotalBytes = int64Ptr(total * 1024)
			snap.Machine.MemoryTotalBytes = int64Ptr(total * 1024)
		}
		if available, ok := fields["MemAvailable"]; ok {
			snap.Memory.AvailableBytes = int64Ptr(available * 1024)
			snap.Machine.MemoryAvailableBytes = int64Ptr(available * 1024)
		}
		if total, haveTotal := fields["MemTotal"]; haveTotal && total > 0 {
			if available, haveAvail := fields["MemAvailable"]; haveAvail {
				percent := float64(available) / float64(total) * 100
				snap.Machine.MemoryAvailablePercent = &percent
			}
		}
		snap.Memory.Available = snap.Memory.TotalBytes != nil || snap.Memory.AvailableBytes != nil
		swapTotal, haveTotal := fields["SwapTotal"]
		swapFree, haveFree := fields["SwapFree"]
		if haveTotal {
			snap.Swap.TotalBytes = int64Ptr(swapTotal * 1024)
			snap.Swap.Available = true
		}
		if haveTotal && haveFree && swapFree <= swapTotal {
			snap.Swap.UsedBytes = int64Ptr((swapTotal - swapFree) * 1024)
		}
	}
	if text, ok := sources.Files[VMStatPath]; ok {
		fields := parseCountFields(text, "pswpin", "pswpout")
		if in, ok := fields["pswpin"]; ok {
			snap.SwapIO.InPagesTotal = uint64Ptr(in)
		}
		if out, ok := fields["pswpout"]; ok {
			snap.SwapIO.OutPagesTotal = uint64Ptr(out)
		}
		snap.SwapIO.Available = snap.SwapIO.InPagesTotal != nil || snap.SwapIO.OutPagesTotal != nil
	}
	snap.PSI.CPU = parsePSIResource(sources.Files[CPUPressurePath])
	// The kernel's /proc/pressure/cpu `full` line is a zero-valued backward
	// compatibility placeholder, not an observation (see the kernel's PSI
	// pressure-interface documentation). Never report it as measured data.
	snap.PSI.CPU.Full = PSIStall{}
	snap.PSI.Memory = parsePSIResource(sources.Files[MemoryPressurePath])
	snap.PSI.IO = parsePSIResource(sources.Files[IOPressurePath])
	return snap
}

func int64Ptr(value int64) *int64    { return &value }
func uint64Ptr(value uint64) *uint64 { return &value }
