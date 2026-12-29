package queue

import (
	"strconv"
	"testing"
)

// procStatLine builds a whole /proc/<pid>/stat line with the given
// values in their man 5 proc positions: pid, ppid, pgrp, starttime
// (field 22) and rss in pages (field 24).
func procStatLine(pid, ppid, pgrp int, starttime uint64, rssPages int64) string {
	// Build fields 3..24 explicitly: index i holds field i+3.
	vals := make([]string, 22)
	vals[0] = "S"                // field 3
	vals[1] = strconv.Itoa(ppid) // field 4
	vals[2] = strconv.Itoa(pgrp) // field 5
	for i := 3; i < len(vals); i++ {
		vals[i] = "0"
	}
	vals[19] = strconv.FormatUint(starttime, 10) // field 22
	vals[21] = strconv.FormatInt(rssPages, 10)   // field 24
	return strconv.Itoa(pid) + " (proc) " + joinFields(vals)
}

func joinFields(vals []string) string {
	out := ""
	for i, v := range vals {
		if i > 0 {
			out += " "
		}
		out += v
	}
	return out
}

// procStatLineCPU builds a line with distinct values in fields
// 14 to 17 (utime, stime, cutime, cstime).
func procStatLineCPU(pid, ppid, pgrp int, starttime uint64, rssPages int64, utime, stime, cutime, cstime uint64) string {
	vals := make([]string, 22)
	vals[0] = "S"
	vals[1] = strconv.Itoa(ppid)
	vals[2] = strconv.Itoa(pgrp)
	for i := 3; i < len(vals); i++ {
		vals[i] = "0"
	}
	vals[11] = strconv.FormatUint(utime, 10)  // field 14
	vals[12] = strconv.FormatUint(stime, 10)  // field 15
	vals[13] = strconv.FormatUint(cutime, 10) // field 16
	vals[14] = strconv.FormatUint(cstime, 10) // field 17
	vals[19] = strconv.FormatUint(starttime, 10)
	vals[21] = strconv.FormatInt(rssPages, 10)
	return strconv.Itoa(pid) + " (proc) " + joinFields(vals)
}

// E6: CPU is the sum of fields 14 to 17, in clock ticks.
func TestParseProcStatCPUFields(t *testing.T) {
	info, ok := parseProcStat(procStatLineCPU(5, 111, 222, 333, 44, 100, 200, 300, 400), 4096)
	if !ok {
		t.Fatal("CPU line rejected")
	}
	if info.CPU == nil || *info.CPU != 1000 {
		t.Fatalf("CPU=%v, want 1000 (100+200+300+400)", info.CPU)
	}
	// A sum past the uint64 range saturates instead of wrapping.
	big := uint64(1) << 63
	info, ok = parseProcStat(procStatLineCPU(5, 1, 1, 1, 1, big, big, 0, 0), 4096)
	if !ok || info.CPU == nil || *info.CPU != 1<<64-1 {
		t.Fatalf("overflow CPU ok=%v cpu=%v, want MaxUint64", ok, info.CPU)
	}
	// A cut line before field 17, and a non-number in field 17,
	// read as no process.
	vals := make([]string, 22)
	vals[0] = "S"
	vals[1] = "2"
	vals[2] = "3"
	for i := 3; i < len(vals); i++ {
		vals[i] = "0"
	}
	vals[19] = "5"
	vals[21] = "5"
	vals[14] = "xx"
	if _, ok := parseProcStat("1 (proc) "+joinFields(vals), 4096); ok {
		t.Fatal("non-number in field 17 accepted")
	}
	if _, ok := parseProcStat("1 (proc) S 2 3 0 0 0 0 0 0 0 0", 4096); ok {
		t.Fatal("line cut before field 17 accepted")
	}
}

// E1: a real-shaped line gives 990 pages of 4096 bytes.
func TestParseProcStatRealLine(t *testing.T) {
	info, ok := parseProcStat(procStatLine(1234, 42, 7, 123456, 990), 4096)
	if !ok {
		t.Fatal("real-shaped line rejected")
	}
	if info.PID != 1234 || info.PPID != 42 || info.PGID != 7 || info.Start != "123456" {
		t.Fatalf("info=%+v, want pid 1234 ppid 42 pgrp 7 start 123456", info)
	}
	if info.RSS != 990*4096 {
		t.Fatalf("RSS=%d, want 990 pages of 4096 bytes (%d)", info.RSS, 990*4096)
	}
	// A 16 KiB page size scales the same pages.
	info, ok = parseProcStat(procStatLine(1234, 42, 7, 123456, 990), 16384)
	if !ok || info.RSS != 990*16384 {
		t.Fatalf("16K page: info=%+v ok=%v, want RSS %d", info, ok, 990*16384)
	}
}

// F1.1: every other index of the line, compared with man 5 proc:
// distinct values in ppid, pgrp, starttime and rss, and zeros
// elsewhere, so a shifted index reads the wrong value.
func TestParseProcStatFieldIndices(t *testing.T) {
	info, ok := parseProcStat(procStatLine(5, 111, 222, 333333, 4444), 4096)
	if !ok {
		t.Fatal("line rejected")
	}
	if info.PPID != 111 || info.PGID != 222 || info.Start != "333333" || info.RSS != 4444*4096 {
		t.Fatalf("info=%+v, want ppid 111 pgrp 222 start 333333 rss 4444 pages", info)
	}
}

// A name with spaces and with ')' in it: the last ')' ends the name.
func TestParseProcStatNameWithSpacesAndParen(t *testing.T) {
	vals := make([]string, 22)
	vals[0] = "S"
	vals[1] = "42"
	vals[2] = "7"
	for i := 3; i < len(vals); i++ {
		vals[i] = "0"
	}
	vals[19] = "999999"
	vals[21] = "405504"
	line := "9 (weird ) name) " + joinFields(vals)
	info, ok := parseProcStat(line, 4096)
	if !ok {
		t.Fatal("name with spaces and ')' rejected")
	}
	if info.PPID != 42 || info.PGID != 7 || info.Start != "999999" || info.RSS != 405504*4096 {
		t.Fatalf("info=%+v, want ppid 42 pgrp 7 start 999999 rss 405504 pages", info)
	}
}

func TestParseProcStatRejectsBadLines(t *testing.T) {
	// A non-number in the starttime position (field 22, rest[19]).
	vals := make([]string, 22)
	vals[0] = "S"
	vals[1] = "2"
	vals[2] = "3"
	for i := 3; i < len(vals); i++ {
		vals[i] = "0"
	}
	vals[19] = "xx"
	vals[21] = "5"
	nonNumber := "1 (proc) " + joinFields(vals)
	for _, tc := range []struct {
		name string
		line string
	}{
		{"cut line", "1 (proc) S 2 3 0"},
		{"negative rss", procStatLine(1, 2, 3, 4, -1)},
		{"negative ppid", procStatLine(1, -2, 3, 4, 5)},
		{"negative pgrp", procStatLine(1, 2, -3, 4, 5)},
		{"non-number starttime", nonNumber},
		{"no parens", "1 S 2 3 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 5"},
		{"overflow rss", "1 (proc) S 2 3 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 4 9223372036854775807"},
	} {
		if _, ok := parseProcStat(tc.line, 4096); ok {
			t.Fatalf("%s accepted: %q", tc.name, tc.line)
		}
	}
	if _, ok := parseProcStat(procStatLine(1, 2, 3, 4, 5), 0); ok {
		t.Fatal("page size 0 accepted")
	}
}
