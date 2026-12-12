package cli

import (
	"strings"
	"testing"
)

func TestDispatchBriefText(t *testing.T) {
	for _, tc := range []struct {
		name string
		arg  string
	}{
		{name: "brief text with newline", arg: "# Brief — x\n\nGoal…"},
		{name: "brief text with hash prefix only", arg: "# Brief — x"},
		{name: "brief text with newline only", arg: "first line\nsecond line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			code, out, stderr := f.run(t, "worker", tc.arg, "--no-wait")
			want := "soho: brief not found: the argument looks like the brief's text, not its path; pass the path of the brief file\n"
			if code != 2 || strings.TrimSpace(out) != "" || stderr != want {
				t.Fatalf("code=%d out=%q stderr=%q, want code 2, no stdout, stderr=%q", code, out, stderr, want)
			}
		})
	}
}

func TestDispatchBriefNotFound(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	code, out, stderr := f.run(t, "worker", "missing.md", "--no-wait")
	want := "soho: brief not found: missing.md\n"
	if code != 2 || strings.TrimSpace(out) != "" || stderr != want {
		t.Fatalf("code=%d out=%q stderr=%q, want code 2, no stdout, stderr=%q", code, out, stderr, want)
	}
}
