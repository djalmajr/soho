package ompevents

import "testing"

const openingSession = "01a21f47-1491-71d6-88da-04729910c367"

func openingRecord(t *testing.T, typ, session, prev string, pid int64, generation string) Record {
	t.Helper()
	return Record{V: 1, Type: typ, PID: pid, Session: session, Terminal: "t7",
		Generation: generation, TS: 100, Prev: prev}
}

func TestOpeningCoreSession(t *testing.T) {
	const gen = "abcdef0123456789abcdef0123456789"
	const pid = int64(54449)
	start := openingRecord(t, "session_start", openingSession, "", pid, gen)
	if got, ok := OpeningCoreSession([]Record{start}, "t7", pid, gen); !ok || got != openingSession {
		t.Fatalf("opening session=%q ok=%v", got, ok)
	}
	sameSessionEvent := openingRecord(t, "input", openingSession, "", pid, gen)
	if got, ok := OpeningCoreSession([]Record{start, sameSessionEvent}, "t7", pid, gen); !ok || got != openingSession {
		t.Fatalf("anchored history rejected: %q ok=%v", got, ok)
	}
	for _, tc := range []struct {
		name    string
		records []Record
		pid     int64
		gen     string
	}{
		{name: "session switch", records: []Record{start, openingRecord(t, "session_switch", "01a21f47-1b84-74f3-b8d8-e034e5987ae9", openingSession, pid, gen)}, pid: pid, gen: gen},
		{name: "wrong pid", records: []Record{start}, pid: pid + 1, gen: gen},
		{name: "replaced generation", records: []Record{start}, pid: pid, gen: "ffffffffffffffffffffffffffffffff"},
		{name: "missing start", records: nil, pid: pid, gen: gen},
		{name: "record before start", records: []Record{sameSessionEvent, start}, pid: pid, gen: gen},
		{name: "foreign valid uuid", records: []Record{start, openingRecord(t, "input", "01a21f47-1b84-74f3-b8d8-e034e5987ae9", "", pid, gen)}, pid: pid, gen: gen},
		{name: "second start", records: []Record{start, openingRecord(t, "session_start", openingSession, "", pid, gen)}, pid: pid, gen: gen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := OpeningCoreSession(tc.records, "t7", tc.pid, tc.gen); ok || got != "" {
				t.Fatalf("accepted %s: %q", tc.name, got)
			}
		})
	}
	// CurrentCoreSession keeps its old behavior: a linked switch is valid.
	switched := openingRecord(t, "session_switch", "01a21f47-1b84-74f3-b8d8-e034e5987ae9", openingSession, pid, gen)
	if got, ok := CurrentCoreSession([]Record{start, switched}, "t7", pid, gen); !ok || got != switched.Session {
		t.Fatalf("legacy current session changed: %q ok=%v", got, ok)
	}
}
