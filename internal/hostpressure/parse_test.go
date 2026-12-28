package hostpressure

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	fullMeminfo   = "MemTotal:       16384000 kB\nMemAvailable:    8192000 kB\nSwapTotal:        524288 kB\nSwapFree:         262144 kB\n"
	noSwapMeminfo = "MemTotal:       16384000 kB\nMemAvailable:    8192000 kB\nSwapTotal:             0 kB\nSwapFree:              0 kB\n"
	vmstatText    = "cpu  1 2 3 4\npswpin 123\npswpout 456\n"
	cpuPSIText    = "some avg10=0.12 avg60=1.34 avg300=2.45 total=6789\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=1234\n"
	memPSIText    = "some avg10=3.50 avg60=0.00 avg300=0.00 total=99\nfull avg10=1.25 avg60=0.00 avg300=0.00 total=33\n"
	ioPSIText     = "some avg10=0.00 avg60=0.00 avg300=0.00 total=1\nfull avg10=n/a avg60=n/a avg300=n/a total=0\n"
	captureTime   = "2026-11-24T11:59:33Z"
)

func fixtureSources() Sources {
	return Sources{Files: map[string]string{
		MeminfoPath:        fullMeminfo,
		VMStatPath:         vmstatText,
		CPUPressurePath:    cpuPSIText,
		MemoryPressurePath: memPSIText,
		IOPressurePath:     ioPSIText,
	}}
}

func fixtureNow() time.Time {
	return time.Date(2026, time.November, 24, 12, 59, 33, 0, time.FixedZone("away", 3600))
}

func requireValue[T any](t *testing.T, name string, value *T) T {
	t.Helper()
	if value == nil {
		t.Fatalf("%s is null, want a value", name)
	}
	return *value
}

func requireNull[T any](t *testing.T, name string, value *T) {
	t.Helper()
	if value != nil {
		t.Fatalf("%s=%v, want null", name, *value)
	}
}

func TestSoh509FromSourcesNormalLinux(t *testing.T) {
	snap := FromSources(fixtureSources(), fixtureNow(), "linux")
	if snap.Schema != SchemaVersion || snap.CapturedAt != captureTime || snap.OS != "linux" {
		t.Fatalf("envelope=%d %q %q", snap.Schema, snap.CapturedAt, snap.OS)
	}
	if !snap.Memory.Available || requireValue(t, "memory.available_bytes", snap.Memory.AvailableBytes) != 8192000*1024 ||
		requireValue(t, "memory.total_bytes", snap.Memory.TotalBytes) != 16384000*1024 {
		t.Fatalf("memory=%+v", snap.Memory)
	}
	if !snap.Swap.Available || requireValue(t, "swap.total_bytes", snap.Swap.TotalBytes) != 524288*1024 ||
		requireValue(t, "swap.used_bytes", snap.Swap.UsedBytes) != 262144*1024 {
		t.Fatalf("swap=%+v", snap.Swap)
	}
	if !snap.SwapIO.Available || requireValue(t, "swap_io.in_pages_total", snap.SwapIO.InPagesTotal) != 123 ||
		requireValue(t, "swap_io.out_pages_total", snap.SwapIO.OutPagesTotal) != 456 {
		t.Fatalf("swap_io=%+v", snap.SwapIO)
	}
	for name, stall := range map[string]PSIStall{"cpu.some": snap.PSI.CPU.Some,
		"memory.some": snap.PSI.Memory.Some, "memory.full": snap.PSI.Memory.Full, "io.some": snap.PSI.IO.Some} {
		if !stall.Available || stall.Avg10Percent == nil ||
			requireValue(t, name+".total_usec", stall.TotalUSec) == 0 {
			t.Fatalf("%s=%+v", name, stall)
		}
	}
	// The cpu fixture has a non-empty `full` compatibility line; Linux does
	// not define a system-level CPU full metric, so it stays unavailable.
	if snap.PSI.CPU.Full.Available || snap.PSI.CPU.Full.Avg10Percent != nil ||
		snap.PSI.CPU.Full.TotalUSec != nil {
		t.Fatalf("cpu.full=%+v, want unavailable with null values", snap.PSI.CPU.Full)
	}
	if snap.PSI.IO.Full.Available {
		t.Fatal("io.full must be unavailable when its line is malformed")
	}
	requireNull(t, "io.full.avg10_percent", snap.PSI.IO.Full.Avg10Percent)
	requireNull(t, "io.full.total_usec", snap.PSI.IO.Full.TotalUSec)
}

func TestSoh509FromSourcesNoSwapIsAvailable(t *testing.T) {
	sources := fixtureSources()
	sources.Files[MeminfoPath] = noSwapMeminfo
	snap := FromSources(sources, fixtureNow(), "linux")
	if !snap.Swap.Available || requireValue(t, "swap.total_bytes", snap.Swap.TotalBytes) != 0 ||
		requireValue(t, "swap.used_bytes", snap.Swap.UsedBytes) != 0 {
		t.Fatalf("swap=%+v", snap.Swap)
	}
}

func TestSoh509FromSourcesMissingSignalStaysUnavailable(t *testing.T) {
	snap := FromSources(Sources{}, fixtureNow(), "linux")
	if snap.Schema != 1 || snap.CapturedAt != captureTime || snap.OS != "linux" {
		t.Fatalf("envelope=%+v", snap)
	}
	if snap.Memory.Available || snap.Memory.TotalBytes != nil || snap.Memory.AvailableBytes != nil ||
		snap.Swap.Available || snap.Swap.TotalBytes != nil || snap.Swap.UsedBytes != nil ||
		snap.SwapIO.Available || snap.SwapIO.InPagesTotal != nil || snap.SwapIO.OutPagesTotal != nil {
		t.Fatalf("missing sources produced data: %+v", snap)
	}
	if snap.PSI.CPU.Some.Available || snap.PSI.Memory.Some.Available || snap.PSI.IO.Full.Available {
		t.Fatal("missing PSI files produced data")
	}
}

func TestSoh509FromSourcesMalformedLineKeepsIndependentFields(t *testing.T) {
	sources := fixtureSources()
	sources.Files[MeminfoPath] = "MemTotal:       16384000 kB\nMemAvailable:          n/a kB\nSwapTotal:        524288 kB\nSwapFree:               nope kB\n"
	sources.Files[VMStatPath] = "pswpin nope\npswpout 456\n"
	sources.Files[CPUPressurePath] = "some avg10=n/a avg60=0.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=1234\n"
	snap := FromSources(sources, fixtureNow(), "linux")
	if !snap.Memory.Available || requireValue(t, "memory.total_bytes", snap.Memory.TotalBytes) != 16384000*1024 {
		t.Fatalf("memory=%+v", snap.Memory)
	}
	requireNull(t, "memory.available_bytes", snap.Memory.AvailableBytes)
	if !snap.Swap.Available || requireValue(t, "swap.total_bytes", snap.Swap.TotalBytes) != 524288*1024 {
		t.Fatalf("swap=%+v", snap.Swap)
	}
	requireNull(t, "swap.used_bytes", snap.Swap.UsedBytes)
	if !snap.SwapIO.Available || requireValue(t, "swap_io.out_pages_total", snap.SwapIO.OutPagesTotal) != 456 {
		t.Fatalf("swap_io=%+v", snap.SwapIO)
	}
	requireNull(t, "swap_io.in_pages_total", snap.SwapIO.InPagesTotal)
	if snap.PSI.CPU.Some.Available {
		t.Fatal("malformed some line must be unavailable")
	}
	requireNull(t, "cpu.some.avg10_percent", snap.PSI.CPU.Some.Avg10Percent)
	if snap.PSI.CPU.Full.Available || snap.PSI.CPU.Full.Avg10Percent != nil || !snap.PSI.Memory.Some.Available {
		t.Fatal("CPU full compatibility value leaked while another valid PSI line was lost")
	}
}

// F4: a /proc/meminfo kB value must never be converted into a wrapped,
// negative byte count, and a rejected field must not erase valid neighbours.
func TestSoh509FromSourcesKBConversionBoundary(t *testing.T) {
	largest := int64(math.MaxInt64 / 1024)
	past := largest + 1
	validSwap := "SwapTotal:        524288 kB\nSwapFree:         262144 kB\n"
	mem := func(total, available string) string {
		return "MemTotal: " + total + " kB\nMemAvailable: " + available + " kB\n" + validSwap
	}
	swap := func(total, free string) string {
		return "MemTotal:       16384000 kB\nMemAvailable:    8192000 kB\nSwapTotal: " + total + " kB\nSwapFree: " + free + " kB\n"
	}
	cases := []struct {
		name    string
		meminfo string
		verify  func(*testing.T, Snapshot)
	}{
		{name: "highest representable memory kB", meminfo: mem(strconv.FormatInt(largest, 10), strconv.FormatInt(largest, 10)),
			verify: func(t *testing.T, snap Snapshot) {
				want := largest * 1024
				if got := requireNonNegativeBytes(t, "memory.total_bytes", snap.Memory.TotalBytes); got != want {
					t.Fatalf("memory.total_bytes=%d want=%d", got, want)
				}
				if got := requireNonNegativeBytes(t, "memory.available_bytes", snap.Memory.AvailableBytes); got != want {
					t.Fatalf("memory.available_bytes=%d want=%d", got, want)
				}
				requireSwapIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
		{name: "first kB past memory total", meminfo: mem(strconv.FormatInt(past, 10), "8192000"),
			verify: func(t *testing.T, snap Snapshot) {
				requireNull(t, "memory.total_bytes", snap.Memory.TotalBytes)
				if got := requireNonNegativeBytes(t, "memory.available_bytes", snap.Memory.AvailableBytes); got != 8192000*1024 {
					t.Fatalf("memory.available_bytes=%d", got)
				}
				if !snap.Memory.Available {
					t.Fatal("valid memory field lost its section availability")
				}
				requireSwapIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
		{name: "first kB past memory available", meminfo: mem("16384000", strconv.FormatInt(past, 10)),
			verify: func(t *testing.T, snap Snapshot) {
				if got := requireNonNegativeBytes(t, "memory.total_bytes", snap.Memory.TotalBytes); got != 16384000*1024 {
					t.Fatalf("memory.total_bytes=%d", got)
				}
				requireNull(t, "memory.available_bytes", snap.Memory.AvailableBytes)
				requireSwapIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
		{name: "highest representable swap kB", meminfo: swap(strconv.FormatInt(largest, 10), "0"),
			verify: func(t *testing.T, snap Snapshot) {
				want := largest * 1024
				if got := requireNonNegativeBytes(t, "swap.total_bytes", snap.Swap.TotalBytes); got != want {
					t.Fatalf("swap.total_bytes=%d want=%d", got, want)
				}
				if got := requireNonNegativeBytes(t, "swap.used_bytes", snap.Swap.UsedBytes); got != want {
					t.Fatalf("swap.used_bytes=%d want=%d", got, want)
				}
				requireMemoryIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
		{name: "first kB past swap total", meminfo: swap(strconv.FormatInt(past, 10), "0"),
			verify: func(t *testing.T, snap Snapshot) {
				requireNull(t, "swap.total_bytes", snap.Swap.TotalBytes)
				requireNull(t, "swap.used_bytes", snap.Swap.UsedBytes)
				if snap.Swap.Available {
					t.Fatal("no valid swap field should leave the section available")
				}
				requireMemoryIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
		{name: "first kB past swap free", meminfo: swap("524288", strconv.FormatInt(past, 10)),
			verify: func(t *testing.T, snap Snapshot) {
				if got := requireNonNegativeBytes(t, "swap.total_bytes", snap.Swap.TotalBytes); got != 524288*1024 {
					t.Fatalf("swap.total_bytes=%d", got)
				}
				requireNull(t, "swap.used_bytes", snap.Swap.UsedBytes)
				requireMemoryIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
		{name: "kB beyond int64", meminfo: mem("99999999999999999999", "8192000"),
			verify: func(t *testing.T, snap Snapshot) {
				requireNull(t, "memory.total_bytes", snap.Memory.TotalBytes)
				if got := requireNonNegativeBytes(t, "memory.available_bytes", snap.Memory.AvailableBytes); got != 8192000*1024 {
					t.Fatalf("memory.available_bytes=%d", got)
				}
				requireSwapIntact(t, snap)
				requireIntactNeighbours(t, snap)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sources := fixtureSources()
			sources.Files[MeminfoPath] = tc.meminfo
			snap := FromSources(sources, fixtureNow(), "linux")
			tc.verify(t, snap)
		})
	}
}

func requireNonNegativeBytes(t *testing.T, name string, value *int64) int64 {
	t.Helper()
	got := requireValue(t, name, value)
	if got < 0 {
		t.Fatalf("%s=%d, want a non-negative byte count", name, got)
	}
	return got
}

func requireSwapIntact(t *testing.T, snap Snapshot) {
	t.Helper()
	if !snap.Swap.Available || requireNonNegativeBytes(t, "swap.total_bytes", snap.Swap.TotalBytes) != 524288*1024 ||
		requireNonNegativeBytes(t, "swap.used_bytes", snap.Swap.UsedBytes) != 262144*1024 {
		t.Fatalf("swap=%+v", snap.Swap)
	}
}

func requireMemoryIntact(t *testing.T, snap Snapshot) {
	t.Helper()
	if !snap.Memory.Available || requireNonNegativeBytes(t, "memory.total_bytes", snap.Memory.TotalBytes) != 16384000*1024 ||
		requireNonNegativeBytes(t, "memory.available_bytes", snap.Memory.AvailableBytes) != 8192000*1024 {
		t.Fatalf("memory=%+v", snap.Memory)
	}
}

func requireIntactNeighbours(t *testing.T, snap Snapshot) {
	t.Helper()
	if !snap.SwapIO.Available || requireValue(t, "swap_io.in_pages_total", snap.SwapIO.InPagesTotal) != 123 ||
		requireValue(t, "swap_io.out_pages_total", snap.SwapIO.OutPagesTotal) != 456 {
		t.Fatalf("swap_io=%+v", snap.SwapIO)
	}
	if !snap.PSI.CPU.Some.Available || !snap.PSI.Memory.Some.Available || !snap.PSI.Memory.Full.Available {
		t.Fatalf("PSI stall rows changed: %+v", snap.PSI)
	}
	if snap.PSI.CPU.Full.Available || snap.PSI.CPU.Full.Avg10Percent != nil {
		t.Fatalf("cpu.full=%+v", snap.PSI.CPU.Full)
	}
}

func TestSoh509FromSourcesUnsupportedOSIsSchemaOnly(t *testing.T) {
	snap := FromSources(fixtureSources(), fixtureNow(), "darwin")
	if snap.Schema != 1 || snap.CapturedAt != captureTime || snap.OS != "darwin" {
		t.Fatalf("envelope=%+v", snap)
	}
	want := Snapshot{Schema: 1, CapturedAt: captureTime, OS: "darwin", Machine: Machine{Memory: "unknown"}}
	if !reflect.DeepEqual(snap, want) {
		t.Fatalf("unsupported OS=%+v want=%+v", snap, want)
	}
}

// F2 (SOH-509 review): the reviewer's boundary probe, ported as one
// subtest per variant. Each asserts the guide contract: the affected
// field is null/unavailable, independent fields keep their values, and
// nothing wraps to zero or a plausible-looking number.
func TestSoh509BoundaryVariants(t *testing.T) {
	with := func(mut func(map[string]string)) Snapshot {
		sources := fixtureSources()
		mut(sources.Files)
		return FromSources(sources, fixtureNow(), "linux")
	}

	t.Run("V1_psi_avg_above_100_unavailable", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[CPUPressurePath] = "some avg10=100.01 avg60=1.34 avg300=2.45 total=6789\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=1234\n"
		})
		if snap.PSI.CPU.Some.Available || snap.PSI.CPU.Some.Avg10Percent != nil {
			t.Errorf("V1 avg>100: cpu.some=%+v, want unavailable/null", snap.PSI.CPU.Some)
		}
		if !snap.PSI.Memory.Full.Available {
			t.Errorf("V1: memory.full lost")
		}
	})

	t.Run("V8_psi_avg_exactly_100_available", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[CPUPressurePath] = "some avg10=100 avg60=100.00 avg300=100 total=5\n"
		})
		if !snap.PSI.CPU.Some.Available || snap.PSI.CPU.Some.Avg10Percent == nil || *snap.PSI.CPU.Some.Avg10Percent != 100 {
			t.Errorf("V8 avg==100: cpu.some=%+v, want available 100", snap.PSI.CPU.Some)
		}
	})

	t.Run("V2_psi_total_overflow_unavailable", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[MemoryPressurePath] = "some avg10=3.50 avg60=0.00 avg300=0.00 total=99\nfull avg10=1.25 avg60=0.00 avg300=0.00 total=99999999999999999999\n"
		})
		if snap.PSI.Memory.Full.Available || snap.PSI.Memory.Full.TotalUSec != nil {
			t.Errorf("V2 total overflow: memory.full=%+v, want unavailable/null", snap.PSI.Memory.Full)
		}
		if !snap.PSI.Memory.Some.Available {
			t.Errorf("V2: memory.some lost")
		}
	})

	t.Run("V3_swapfree_above_swaptotal_used_null", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[MeminfoPath] = "MemTotal: 16384000 kB\nMemAvailable: 8192000 kB\nSwapTotal: 100 kB\nSwapFree: 200 kB\n"
		})
		if !snap.Swap.Available || snap.Swap.TotalBytes == nil || *snap.Swap.TotalBytes != 100*1024 || snap.Swap.UsedBytes != nil {
			t.Errorf("V3 swapfree>total: swap=%+v, want total=102400 used=null available=true", snap.Swap)
		}
	})

	t.Run("V4_negative_meminfo_null", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[MeminfoPath] = "MemTotal: 16384000 kB\nMemAvailable: -5 kB\nSwapTotal: 524288 kB\nSwapFree: 262144 kB\n"
		})
		if snap.Memory.AvailableBytes != nil || snap.Memory.TotalBytes == nil {
			t.Errorf("V4 negative: memory=%+v, want available_bytes=null total set", snap.Memory)
		}
	})

	t.Run("V5_malformed_psi_line_after_valid_unavailable", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[CPUPressurePath] = "some avg10=0.12 avg60=1.34 avg300=2.45 total=6789\nsome garbage\n"
		})
		if snap.PSI.CPU.Some.Available {
			t.Errorf("V5 malformed-after-valid: cpu.some=%+v, want unavailable", snap.PSI.CPU.Some)
		}
	})

	t.Run("V6_vmstat_extra_field_null", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[VMStatPath] = "pswpin 123 extra\npswpout 456\n"
		})
		if snap.SwapIO.InPagesTotal != nil || snap.SwapIO.OutPagesTotal == nil || *snap.SwapIO.OutPagesTotal != 456 {
			t.Errorf("V6 vmstat extra field: swap_io=%+v, want in=null out=456", snap.SwapIO)
		}
	})

	t.Run("V7_meminfo_missing_kb_unit_null", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[MeminfoPath] = "MemTotal: 16384000 kB\nMemAvailable: 8192000\nSwapTotal: 524288 kB\nSwapFree: 262144 kB\n"
		})
		if snap.Memory.AvailableBytes != nil || snap.Memory.TotalBytes == nil {
			t.Errorf("V7 missing kB: memory=%+v, want available_bytes=null total set", snap.Memory)
		}
	})

	// Untried variants named by the review: duplicate valid lines are
	// last-wins in the parser (the kernel does not duplicate, but a
	// duplicated fixture must not resurrect a superseded value), and
	// meminfo may separate fields with tabs.
	t.Run("V9_duplicate_valid_meminfo_last_wins", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[MeminfoPath] = "MemTotal: 16384000 kB\nMemAvailable: 1111 kB\nMemAvailable: 2222 kB\nSwapTotal: 524288 kB\nSwapFree: 262144 kB\n"
		})
		if got := requireValue(t, "memory.available_bytes", snap.Memory.AvailableBytes); got != 2222*1024 {
			t.Errorf("V9 duplicate meminfo: available_bytes=%d, want last-wins %d", got, 2222*1024)
		}
	})

	t.Run("V9_duplicate_valid_psi_last_wins", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[CPUPressurePath] = "some avg10=1.00 avg60=1.00 avg300=1.00 total=11\nsome avg10=2.00 avg60=1.34 avg300=2.45 total=22\n"
		})
		if !snap.PSI.CPU.Some.Available || requireValue(t, "cpu.some.total_usec", snap.PSI.CPU.Some.TotalUSec) != 22 {
			t.Errorf("V9 duplicate psi: cpu.some=%+v, want last-wins total=22", snap.PSI.CPU.Some)
		}
	})

	t.Run("V10_tab_separated_meminfo", func(t *testing.T) {
		snap := with(func(f map[string]string) {
			f[MeminfoPath] = "MemTotal:\t16384000\tkB\nMemAvailable:\t8192000\tkB\nSwapTotal:\t524288\tkB\nSwapFree:\t262144\tkB\n"
		})
		if got := requireValue(t, "memory.total_bytes", snap.Memory.TotalBytes); got != 16384000*1024 {
			t.Errorf("V10 tab-separated: total_bytes=%d, want %d", got, 16384000*1024)
		}
		if got := requireValue(t, "memory.available_bytes", snap.Memory.AvailableBytes); got != 8192000*1024 {
			t.Errorf("V10 tab-separated: available_bytes=%d, want %d", got, 8192000*1024)
		}
	})
}

func TestSoh509ReadBounded(t *testing.T) {
	if _, ok := readBounded(filepath.Join(t.TempDir(), "missing")); ok {
		t.Fatal("missing file reported as read")
	}
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("some avg10=0.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, ok := readBounded(small); !ok || text != "some avg10=0.00\n" {
		t.Fatalf("small read=%q ok=%v", text, ok)
	}
	large := filepath.Join(dir, "large")
	if err := os.WriteFile(large, []byte(strings.Repeat("x", maxSourceBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, ok := readBounded(large); ok || text != "" {
		t.Fatalf("oversized read accepted: len=%d ok=%v", len(text), ok)
	}
}
