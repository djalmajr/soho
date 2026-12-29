//go:build darwin

package queue

import "testing"

// E6: the macOS reader gives no processor time of finished
// children, so every row reads as unknown (CPU nil), never zero.
func TestSeenDarwinReaderGivesNoCPU(t *testing.T) {
	entries, err := parsePsTable("  10   1  10  100 Mon Dec 28 00:00:00 2026\n")
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
	if entries[0].CPU != nil {
		t.Fatalf("CPU=%v, want nil (unknown on macOS)", *entries[0].CPU)
	}
}
