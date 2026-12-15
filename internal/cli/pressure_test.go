package cli

import (
	"encoding/json"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
)

const pressureCapture = "2026-11-24T11:59:33Z"

// pressureRun drives the same entry point a shell uses, capturing stdout and
// stderr exactly as the process would emit them.
func pressureRun(t *testing.T, env platform.Env, args ...string) (code int, out, errOut string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var stdout, stderr strings.Builder
	platform.Stdout, platform.Stderr = &stdout, &stderr
	defer func() {
		platform.Stdout, platform.Stderr = oldOut, oldErr
		out, errOut = stdout.String(), stderr.String()
	}()
	code = Run(append([]string{"pressure"}, args...), env)
	return
}

// pressureFixture replaces only the OS read boundary. The CLI test never
// sets a production environment override and never touches /proc.
func pressureFixture(t *testing.T, sources hostpressure.Sources, goos string) *int {
	t.Helper()
	oldCollect, oldNow := hostpressure.Collect, platform.Now
	now := time.Date(2026, time.November, 24, 12, 59, 33, 0, time.FixedZone("away", 3600))
	calls := 0
	hostpressure.Collect = func(got time.Time) hostpressure.Snapshot {
		calls++
		if !got.Equal(now) {
			t.Errorf("collect got time %v, want %v", got, now)
		}
		return hostpressure.FromSources(sources, got, goos)
	}
	platform.Now = func() time.Time { return now }
	t.Cleanup(func() { hostpressure.Collect, platform.Now = oldCollect, oldNow })
	return &calls
}

func pressureSources() hostpressure.Sources {
	return hostpressure.Sources{Files: map[string]string{
		hostpressure.MeminfoPath:        "MemTotal:       16384000 kB\nMemAvailable:    8192000 kB\nSwapTotal:        524288 kB\nSwapFree:         262144 kB\n",
		hostpressure.VMStatPath:         "pswpin 123\npswpout 456\n",
		hostpressure.CPUPressurePath:    "some avg10=0.12 avg60=1.34 avg300=2.45 total=6789\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=1234\n",
		hostpressure.MemoryPressurePath: "some avg10=3.50 avg60=0.00 avg300=0.00 total=99\nfull avg10=1.25 avg60=0.00 avg300=0.00 total=33\n",
		hostpressure.IOPressurePath:     "some avg10=0.00 avg60=0.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=2\n",
	}}
}

func pressureDoc(t *testing.T, out string) map[string]any {
	t.Helper()
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout is not one JSON line: %q", out)
	}
	dec := json.NewDecoder(strings.NewReader(out))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("extra stdout after document: %v", err)
	}
	if doc["schema"] != float64(hostpressure.SchemaVersion) {
		t.Fatalf("schema=%v", doc["schema"])
	}
	at, ok := doc["captured_at"].(string)
	if !ok {
		t.Fatalf("captured_at=%v", doc["captured_at"])
	}
	parsed, err := time.Parse(time.RFC3339, at)
	if err != nil || parsed.Location() != time.UTC {
		t.Fatalf("captured_at=%q err=%v location=%v", at, err, parsed.Location())
	}
	return doc
}

func pressureFixtureTime(t *testing.T, doc map[string]any) {
	t.Helper()
	if doc["captured_at"] != pressureCapture {
		t.Fatalf("captured_at=%v, want %q", doc["captured_at"], pressureCapture)
	}
}

func pressureField(t *testing.T, doc map[string]any, path ...string) any {
	t.Helper()
	var current any = doc
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("%q is not an object: %v", key, current)
		}
		current, ok = object[key]
		if !ok {
			t.Fatalf("missing field %q in %v", key, object)
		}
	}
	return current
}

func pressureNumber(t *testing.T, doc map[string]any, path ...string) float64 {
	t.Helper()
	value, ok := pressureField(t, doc, path...).(float64)
	if !ok {
		t.Fatalf("%v is not a number: %v", path, pressureField(t, doc, path...))
	}
	return value
}

func pressureNull(t *testing.T, doc map[string]any, path ...string) {
	t.Helper()
	if value := pressureField(t, doc, path...); value != nil {
		t.Fatalf("%v=%v, want null", path, value)
	}
}

func TestSoh509PressureCLIFixtures(t *testing.T) {
	cases := []struct {
		name    string
		sources hostpressure.Sources
		goos    string
		verify  func(*testing.T, map[string]any)
	}{
		{name: "normal", sources: pressureSources(), goos: "linux", verify: func(t *testing.T, doc map[string]any) {
			if pressureField(t, doc, "memory", "available") != true || pressureField(t, doc, "swap", "available") != true ||
				pressureField(t, doc, "swap_io", "available") != true {
				t.Fatal("a valid measurement reported unavailable")
			}
			if got := pressureNumber(t, doc, "memory", "available_bytes"); got != 8192000*1024 {
				t.Fatalf("memory.available_bytes=%v", got)
			}
			if got := pressureNumber(t, doc, "swap", "used_bytes"); got != 262144*1024 {
				t.Fatalf("swap.used_bytes=%v", got)
			}
			if got := pressureNumber(t, doc, "swap_io", "in_pages_total"); got != 123 {
				t.Fatalf("swap_io.in_pages_total=%v", got)
			}
			if got := pressureNumber(t, doc, "psi", "cpu", "some", "avg10_percent"); got != 0.12 {
				t.Fatalf("cpu.some.avg10_percent=%v", got)
			}
			if pressureField(t, doc, "psi", "cpu", "some", "available") != true {
				t.Fatal("cpu.some lost availability")
			}
			if pressureField(t, doc, "psi", "cpu", "full", "available") != false {
				t.Fatal("cpu.full compatibility line must not be reported as observed")
			}
			pressureNull(t, doc, "psi", "cpu", "full", "avg10_percent")
			pressureNull(t, doc, "psi", "cpu", "full", "total_usec")
			if pressureField(t, doc, "psi", "memory", "full", "available") != true ||
				pressureNumber(t, doc, "psi", "memory", "full", "avg10_percent") != 1.25 {
				t.Fatal("memory.full lost its observed value")
			}
			if pressureField(t, doc, "psi", "io", "full", "available") != true ||
				pressureNumber(t, doc, "psi", "io", "full", "total_usec") != 2 {
				t.Fatal("io.full lost its observed value")
			}
		}},
		{name: "no swap", sources: func() hostpressure.Sources {
			s := pressureSources()
			s.Files[hostpressure.MeminfoPath] = "MemTotal: 16384000 kB\nMemAvailable: 8192000 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n"
			return s
		}(), goos: "linux", verify: func(t *testing.T, doc map[string]any) {
			if pressureField(t, doc, "swap", "available") != true || pressureNumber(t, doc, "swap", "total_bytes") != 0 ||
				pressureNumber(t, doc, "swap", "used_bytes") != 0 {
				t.Fatalf("disabled swap=%v", pressureField(t, doc, "swap"))
			}
		}},
		{name: "missing signal", sources: hostpressure.Sources{}, goos: "linux", verify: func(t *testing.T, doc map[string]any) {
			for _, group := range []string{"memory", "swap", "swap_io"} {
				if pressureField(t, doc, group, "available") != false {
					t.Fatalf("%s reported available without a source", group)
				}
			}
			pressureNull(t, doc, "memory", "total_bytes")
			pressureNull(t, doc, "swap", "used_bytes")
			pressureNull(t, doc, "swap_io", "out_pages_total")
			if pressureField(t, doc, "psi", "cpu", "some", "available") != false {
				t.Fatal("missing PSI reported available")
			}
			pressureNull(t, doc, "psi", "io", "full", "avg10_percent")
		}},
		{name: "malformed line", sources: func() hostpressure.Sources {
			s := pressureSources()
			s.Files[hostpressure.MeminfoPath] = "MemTotal: 16384000 kB\nMemAvailable: n/a kB\nSwapTotal: 524288 kB\nSwapFree: nope kB\n"
			s.Files[hostpressure.CPUPressurePath] = "some avg10=n/a avg60=0.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=0.11 avg300=0.22 total=1234\n"
			return s
		}(), goos: "linux", verify: func(t *testing.T, doc map[string]any) {
			if pressureNumber(t, doc, "memory", "total_bytes") != 16384000*1024 {
				t.Fatal("valid memory total was lost")
			}
			pressureNull(t, doc, "memory", "available_bytes")
			pressureNull(t, doc, "swap", "used_bytes")
			if pressureField(t, doc, "psi", "cpu", "some", "available") != false {
				t.Fatal("malformed some line reported available")
			}
			pressureNull(t, doc, "psi", "cpu", "some", "avg10_percent")
			if pressureField(t, doc, "psi", "cpu", "full", "available") != false {
				t.Fatal("cpu.full compatibility line must stay unavailable")
			}
			pressureNull(t, doc, "psi", "cpu", "full", "avg10_percent")
			if pressureField(t, doc, "psi", "memory", "full", "available") != true {
				t.Fatal("valid memory.full line lost to a malformed cpu line")
			}
		}},
		{name: "unavailable backend", sources: hostpressure.Sources{Files: map[string]string{}}, goos: "linux", verify: func(t *testing.T, doc map[string]any) {
			if doc["os"] != "linux" {
				t.Fatalf("os=%v", doc["os"])
			}
			for _, group := range []string{"memory", "swap", "swap_io"} {
				if pressureField(t, doc, group, "available") != false {
					t.Fatalf("%s=%v", group, pressureField(t, doc, group))
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := pressureFixture(t, tc.sources, tc.goos)
			// An empty env proves no Herdr identity, config or state is needed;
			// an empty cwd proves no file is created for the snapshot.
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			if err := os.Chdir(root); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(cwd) })
			code, out, errOut := pressureRun(t, platform.Env{}, "--json")
			if code != 0 || errOut != "" {
				t.Fatalf("exit=%d stderr=%q stdout=%q", code, errOut, out)
			}
			doc := pressureDoc(t, out)
			pressureFixtureTime(t, doc)
			tc.verify(t, doc)
			if *calls != 1 {
				t.Fatalf("collect calls=%d, want 1", *calls)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("snapshot wrote to cwd: entries=%v err=%v", entries, err)
			}
		})
	}
}

func TestSoh509PressureCLINowriteMisuseAndHelp(t *testing.T) {
	for _, nowrite := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "nowrite"}[nowrite], func(t *testing.T) {
			env := platform.Env{}
			if nowrite {
				env["SOHO_NOWRITE"] = "1"
			}
			calls := pressureFixture(t, pressureSources(), "linux")
			code, out, errOut := pressureRun(t, env, "--json")
			doc := pressureDoc(t, out)
			pressureFixtureTime(t, doc)
			if code != 0 || errOut != "" || doc["schema"] != float64(1) || *calls != 1 {
				t.Fatalf("valid exit=%d out=%q err=%q calls=%d", code, out, errOut, *calls)
			}
			for _, args := range [][]string{{}, {"--json", "extra"}, {"--json", "--json"}, {"--JSON"}, {"--text"}, {"--help", "--json"}, {"-h", "extra"}} {
				code, out, errOut := pressureRun(t, env, args...)
				if code != 2 || out != "" || errOut != "soho: usage: soho pressure --json\n" {
					t.Fatalf("args=%v exit=%d out=%q err=%q", args, code, out, errOut)
				}
			}
			if *calls != 1 {
				t.Fatalf("misuse called collect %d times", *calls)
			}
			for _, flag := range []string{"--help", "-h"} {
				code, out, errOut := pressureRun(t, env, flag)
				if code != 0 || errOut != "" || out != commandHelp("pressure") {
					t.Fatalf("%s exit=%d out=%q err=%q", flag, code, out, errOut)
				}
			}
			if *calls != 1 {
				t.Fatalf("help called collect %d times", *calls)
			}
		})
	}
}

func TestSoh509PressureCLIContractRegistration(t *testing.T) {
	if !knownCommands["pressure"] || !nowriteReadInvocation([]string{"pressure", "--json"}) ||
		nowriteReadInvocation([]string{"pressure", "--json", "extra"}) {
		t.Fatal("pressure command shape registration is inconsistent")
	}
	if !strings.Contains(commandHelp("pressure"), "soho pressure --json") {
		t.Fatalf("help=%q", commandHelp("pressure"))
	}
}

func TestSoh509PressureCLINativeUnsupportedOS(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("native Linux is exercised by the orchestrator")
	}
	code, out, errOut := pressureRun(t, platform.Env{}, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, errOut, out)
	}
	doc := pressureDoc(t, out)
	for _, group := range []string{"memory", "swap", "swap_io"} {
		if pressureField(t, doc, group, "available") != false {
			t.Fatalf("%s=%v", group, pressureField(t, doc, group))
		}
	}
}
