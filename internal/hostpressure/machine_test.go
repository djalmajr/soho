package hostpressure

import (
	"encoding/binary"
	"testing"
	"time"
)

func loadRaw(load, scale int32) []byte {
	raw := make([]byte, 20)
	binary.LittleEndian.PutUint32(raw[0:4], uint32(load))
	binary.LittleEndian.PutUint32(raw[16:20], uint32(scale))
	return raw
}

func TestMachineLinuxLoadAndMemoryPercent(t *testing.T) {
	sources := fixtureSources()
	sources.Files[LoadAvgPath] = "60.2 50.0 40.0 1/234 5678\n"
	sources.CPUs, sources.HasCPUs = 12, true
	snap := FromSources(sources, fixtureNow(), "linux")
	if snap.Machine.LoadOneMinute == nil || *snap.Machine.LoadOneMinute != 60.2 {
		t.Fatalf("load_one_minute=%v", snap.Machine.LoadOneMinute)
	}
	if snap.Machine.CPUs == nil || *snap.Machine.CPUs != 12 {
		t.Fatalf("cpus=%v", snap.Machine.CPUs)
	}
	// 8192000 / 16384000 = 50%
	if snap.Machine.MemoryAvailablePercent == nil || *snap.Machine.MemoryAvailablePercent != 50 {
		t.Fatalf("memory_available_percent=%v", snap.Machine.MemoryAvailablePercent)
	}
	if snap.Machine.Memory != "unknown" {
		t.Fatalf("memory=%q, want unknown on Linux", snap.Machine.Memory)
	}
	// The raw totals the fit checks need come from the same meminfo:
	// MemTotal 16384000 kB and MemAvailable 8192000 kB.
	if snap.Machine.MemoryTotalBytes == nil || *snap.Machine.MemoryTotalBytes != 16384000*1024 {
		t.Fatalf("memory_total_bytes=%v, want %d", snap.Machine.MemoryTotalBytes, 16384000*1024)
	}
	if snap.Machine.MemoryAvailableBytes == nil || *snap.Machine.MemoryAvailableBytes != 8192000*1024 {
		t.Fatalf("memory_available_bytes=%v, want %d", snap.Machine.MemoryAvailableBytes, 8192000*1024)
	}
}

// TestMachineDarwinTotals: hw.memsize alone gives the total;
// kern.memorystatus_level (a percentage of the memory available)
// only gates the available memory. Without it, or with an
// out-of-range level, the total stays known and only the
// available memory is null.
func TestMachineDarwinTotals(t *testing.T) {
	memSize := make([]byte, 8)
	binary.LittleEndian.PutUint64(memSize, 64<<30)
	level := make([]byte, 4)
	binary.LittleEndian.PutUint32(level, 25)
	snap := FromSources(Sources{MemSizeRaw: memSize, HasMemSize: true, MemoryLevelRaw: level, HasMemoryLevel: true, CPUs: 8, HasCPUs: true}, fixtureNow(), "darwin")
	if snap.Machine.MemoryTotalBytes == nil || *snap.Machine.MemoryTotalBytes != 64<<30 {
		t.Fatalf("memory_total_bytes=%v, want %d", snap.Machine.MemoryTotalBytes, 64<<30)
	}
	if snap.Machine.MemoryAvailableBytes == nil || *snap.Machine.MemoryAvailableBytes != 16<<30 {
		t.Fatalf("memory_available_bytes=%v, want %d (25%% of 64 GiB)", snap.Machine.MemoryAvailableBytes, 16<<30)
	}
	// The kernel's hw.memsize buffer is variable length: a 7-byte
	// form of the same 64 GiB reads the same.
	snap = FromSources(Sources{MemSizeRaw: []byte{0, 0, 0, 0, 0x10, 0, 0}, HasMemSize: true, MemoryLevelRaw: level, HasMemoryLevel: true, CPUs: 8, HasCPUs: true}, fixtureNow(), "darwin")
	if snap.Machine.MemoryTotalBytes == nil || *snap.Machine.MemoryTotalBytes != 64<<30 {
		t.Fatalf("seven-byte memory_total_bytes=%v, want %d", snap.Machine.MemoryTotalBytes, 64<<30)
	}
	for _, tc := range []struct {
		name      string
		src       Sources
		wantTotal bool
		wantAvail bool
	}{
		{"level missing", Sources{MemSizeRaw: memSize, HasMemSize: true}, true, false},
		{"level over 100", Sources{MemSizeRaw: memSize, HasMemSize: true, MemoryLevelRaw: func() []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, 101); return b }(), HasMemoryLevel: true}, true, false},
		{"size missing", Sources{MemoryLevelRaw: level, HasMemoryLevel: true}, false, false},
		{"size zero", Sources{MemSizeRaw: make([]byte, 8), HasMemSize: true, MemoryLevelRaw: level, HasMemoryLevel: true}, false, false},
		{"size empty", Sources{MemSizeRaw: nil, HasMemSize: true, MemoryLevelRaw: level, HasMemoryLevel: true}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := FromSources(tc.src, fixtureNow(), "darwin")
			if (snap.Machine.MemoryTotalBytes != nil) != tc.wantTotal || (snap.Machine.MemoryAvailableBytes != nil) != tc.wantAvail {
				t.Fatalf("totals=%v/%v, want total=%v available=%v", snap.Machine.MemoryTotalBytes, snap.Machine.MemoryAvailableBytes, tc.wantTotal, tc.wantAvail)
			}
		})
	}
}

func TestMachineLoadAvgTextVariants(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		ok   bool
	}{
		{"empty", "", false},
		{"one field", "1.5", false},
		{"text", "busy 1 1 1 1", false},
		{"nan", "nan 1 1 1 1", false},
		{"negative", "-1.0 1 1 1 1", false},
		{"inf", "inf 1 1 1 1", false},
		{"valid", "2.5 1 1 1/234 5678", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := Sources{Files: map[string]string{LoadAvgPath: tc.text}, CPUs: 4, HasCPUs: true}
			snap := FromSources(sources, fixtureNow(), "linux")
			if tc.ok && (snap.Machine.LoadOneMinute == nil || *snap.Machine.LoadOneMinute != 2.5) {
				t.Fatalf("load=%v, want 2.5", snap.Machine.LoadOneMinute)
			}
			if !tc.ok && snap.Machine.LoadOneMinute != nil {
				t.Fatalf("load=%v, want null", *snap.Machine.LoadOneMinute)
			}
		})
	}
}

func TestMachineLoadAvgRawVariants(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want float64
		ok   bool
	}{
		{"empty", nil, 0, false},
		{"cut short", loadRaw(10240, 2048)[:10], 0, false},
		{"scale zero", loadRaw(10240, 0), 0, false},
		{"scaled", loadRaw(10240, 2048), 5, true},
		{"negative", loadRaw(-1, 2048), 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := FromSources(Sources{LoadAvgRaw: tc.raw, CPUs: 4, HasCPUs: true}, fixtureNow(), "darwin")
			if tc.ok && (snap.Machine.LoadOneMinute == nil || *snap.Machine.LoadOneMinute != tc.want) {
				t.Fatalf("load=%v, want %v", snap.Machine.LoadOneMinute, tc.want)
			}
			if !tc.ok && snap.Machine.LoadOneMinute != nil {
				t.Fatalf("load=%v, want null", *snap.Machine.LoadOneMinute)
			}
		})
	}
}

func TestMachineMemoryPressureLevels(t *testing.T) {
	for _, tc := range []struct {
		raw  []byte
		want string
		ok   bool
	}{
		{[]byte{1, 0, 0}, "normal", true},
		{[]byte{2, 0, 0}, "warn", true},
		{[]byte{4, 0, 0}, "critical", true},
		{[]byte{3, 0, 0}, "", false},
		{nil, "", false},
	} {
		snap := FromSources(Sources{MemoryPressureRaw: tc.raw, HasMemoryPressure: tc.raw != nil, CPUs: 2, HasCPUs: true}, fixtureNow(), "darwin")
		if tc.ok && snap.Machine.Memory != tc.want {
			t.Fatalf("memory=%q, want %q", snap.Machine.Memory, tc.want)
		}
		if !tc.ok && snap.Machine.Memory != "unknown" {
			t.Fatalf("memory=%q, want unknown", snap.Machine.Memory)
		}
	}
}

func TestMachineCollectDarwinPlausible(t *testing.T) {
	if testing.Short() {
		t.Skip("real reader")
	}
	// This test file runs on every OS; only darwin has the real reader.
	// On other platforms Collect returns an unknown load, which is also
	// a plausible (non-negative-or-null) answer, so assert only shape.
	snap := Collect(time.Now())
	if snap.Machine.Memory != "normal" && snap.Machine.Memory != "warn" && snap.Machine.Memory != "critical" && snap.Machine.Memory != "unknown" {
		t.Fatalf("memory=%q", snap.Machine.Memory)
	}
	if snap.Machine.LoadOneMinute != nil && *snap.Machine.LoadOneMinute < 0 {
		t.Fatalf("load=%v, want non-negative", *snap.Machine.LoadOneMinute)
	}
	if snap.Machine.CPUs != nil && *snap.Machine.CPUs < 1 {
		t.Fatalf("cpus=%d, want at least 1", *snap.Machine.CPUs)
	}
}
