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
