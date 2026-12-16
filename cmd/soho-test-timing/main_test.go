package main

import (
	"fmt"
	"strings"
	"testing"
)

const soh282Fixture = `{"Action":"run","Package":"example.com/alpha","Test":"TestSlow"}
{"Action":"pass","Package":"example.com/alpha","Test":"TestSlow","Elapsed":1.2}
{"Action":"run","Package":"example.com/beta","Test":"TestOnly"}
{"Action":"pass","Package":"example.com/beta","Test":"TestBad","Elapsed":0.7}
{"Action":"fail","Package":"example.com/alpha","Test":"TestBad","Elapsed":0.7}
{"Action":"pass","Package":"example.com/alpha","Test":"TestMid/first","Elapsed":0.5}
{"Action":"pass","Package":"example.com/beta","Test":"TestOnly","Elapsed":0.3}
{"Action":"skip","Package":"example.com/alpha","Test":"TestMid/second","Elapsed":0.02}
{"Action":"pass","Package":"example.com/alpha","Test":"TestFast","Elapsed":0.1}
{"Action":"pass","Package":"example.com/beta","Elapsed":0.31}
{"Action":"pass","Package":"example.com/alpha","Elapsed":2}
`

func TestSoh282TimingPrintsSlowestAndCounts(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-top", "2"}, strings.NewReader(soh282Fixture), &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	want := "package example.com/alpha elapsed=2.000s tests=5\n" +
		"  1.200s TestSlow\n" +
		"  0.700s TestBad\n" +
		"package example.com/beta elapsed=0.310s tests=2\n" +
		"  0.700s TestBad\n" +
		"  0.300s TestOnly\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestSoh282TimingDefaultsToTop30(t *testing.T) {
	var fixture strings.Builder
	for i := 0; i < 35; i++ {
		fmt.Fprintf(&fixture, "{\"Action\":\"pass\",\"Package\":\"example.com/p\",\"Test\":\"Test%02d\",\"Elapsed\":%.2f}\n", i, float64(i)*0.01)
	}
	fixture.WriteString("{\"Action\":\"pass\",\"Package\":\"example.com/p\",\"Elapsed\":3.5}\n")

	var out strings.Builder
	if err := run(nil, strings.NewReader(fixture.String()), &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 31 {
		t.Fatalf("lines = %d, want 31 (header + top 30):\n%s", len(lines), out.String())
	}
	if lines[0] != "package example.com/p elapsed=3.500s tests=35" {
		t.Fatalf("header = %q", lines[0])
	}
	if lines[1] != "  0.340s Test34" {
		t.Fatalf("slowest = %q, want the 0.34s test first", lines[1])
	}
	if lines[30] != "  0.050s Test05" {
		t.Fatalf("last listed = %q, want the 30th slowest (0.05s Test05)", lines[30])
	}
}

func TestSoh282TimingTieBreaksByName(t *testing.T) {
	fixture := "{\"Action\":\"pass\",\"Package\":\"example.com/p\",\"Test\":\"TestB\",\"Elapsed\":0.5}\n" +
		"{\"Action\":\"pass\",\"Package\":\"example.com/p\",\"Test\":\"TestA\",\"Elapsed\":0.5}\n" +
		"{\"Action\":\"pass\",\"Package\":\"example.com/p\",\"Elapsed\":1}\n"
	var out strings.Builder
	if err := run(nil, strings.NewReader(fixture), &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	want := "package example.com/p elapsed=1.000s tests=2\n  0.500s TestA\n  0.500s TestB\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestSoh282TimingRejectsBadInput(t *testing.T) {
	for name, tc := range map[string]struct {
		args  []string
		input string
	}{
		"malformed json": {nil, "{\"Action\":\"pass\"\n"},
		"negative top":   {[]string{"-top", "-1"}, soh282Fixture},
		"positional arg": {[]string{"extra"}, soh282Fixture},
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			if err := run(tc.args, strings.NewReader(tc.input), &out); err == nil {
				t.Fatalf("run(%v) = nil error, output %q; want error", tc.args, out.String())
			}
		})
	}
}

func TestSoh282TimingEmptyInputPrintsNothing(t *testing.T) {
	var out strings.Builder
	if err := run(nil, strings.NewReader("\n\n"), &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	if out.String() != "" {
		t.Fatalf("output = %q, want empty", out.String())
	}
}
