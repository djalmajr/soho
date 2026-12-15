package hostpressure

import "testing"

// SOH-747: each test below exceeds or malforms exactly one PSI bound that
// TestSoh509BoundaryVariants does not cover on its own (avg10>100 and a
// malformed `some` line after a valid one). Each asserts the rejected stall
// is unavailable with every value null while the neighbouring line keeps
// its own observation, so dropping that single bound in parsePSIResource
// leaves a value available and fails the test.

func TestSoh747Avg60Above100Unavailable(t *testing.T) {
	sources := fixtureSources()
	sources.Files[MemoryPressurePath] = "some avg10=1.00 avg60=100.01 avg300=1.00 total=10\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=33\n"
	snap := FromSources(sources, fixtureNow(), "linux")
	stall := snap.PSI.Memory.Some
	if stall.Available || stall.Avg10Percent != nil || stall.Avg60Percent != nil || stall.Avg300Percent != nil || stall.TotalUSec != nil {
		t.Fatalf("avg60>100: memory.some=%+v, want unavailable with null values", stall)
	}
	if !snap.PSI.Memory.Full.Available {
		t.Fatalf("avg60>100: memory.full lost: %+v", snap.PSI.Memory.Full)
	}
}

func TestSoh747Avg300Above100Unavailable(t *testing.T) {
	sources := fixtureSources()
	sources.Files[MemoryPressurePath] = "some avg10=1.00 avg60=1.00 avg300=100.01 total=10\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=33\n"
	snap := FromSources(sources, fixtureNow(), "linux")
	stall := snap.PSI.Memory.Some
	if stall.Available || stall.Avg10Percent != nil || stall.Avg60Percent != nil || stall.Avg300Percent != nil || stall.TotalUSec != nil {
		t.Fatalf("avg300>100: memory.some=%+v, want unavailable with null values", stall)
	}
	if !snap.PSI.Memory.Full.Available {
		t.Fatalf("avg300>100: memory.full lost: %+v", snap.PSI.Memory.Full)
	}
}

func TestSoh747MalformedFullAfterValidClearsReading(t *testing.T) {
	sources := fixtureSources()
	sources.Files[MemoryPressurePath] = "some avg10=3.50 avg60=0.00 avg300=0.00 total=99\nfull avg10=1.25 avg60=0.00 avg300=0.00 total=33\nfull garbage\n"
	snap := FromSources(sources, fixtureNow(), "linux")
	stall := snap.PSI.Memory.Full
	if stall.Available || stall.Avg10Percent != nil || stall.Avg60Percent != nil || stall.Avg300Percent != nil || stall.TotalUSec != nil {
		t.Fatalf("malformed full after valid: memory.full=%+v, want unavailable with null values", stall)
	}
	if !snap.PSI.Memory.Some.Available {
		t.Fatalf("malformed full after valid: memory.some lost: %+v", snap.PSI.Memory.Some)
	}
}
