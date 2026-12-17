package doctor

// SOH-783 item 3b: doctor names the unregistered-copy volume — total
// size and count, this project and others — even without pressure, once
// the total passes 1 GB. The pressure lines stay unchanged.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// TestSoh783DoctorCopiesVolumeLine: the volume line appears above the
// 1 GB total and stays silent below it, with no copies at all, and when
// only registered copies exist (registered copies never count). The
// sizes come through the existing doctorCopiesSize seam, so the fixture
// stays small.
func TestSoh783DoctorCopiesVolumeLine(t *testing.T) {
	const mib = 1024 * 1024
	for _, tc := range []struct {
		name       string
		unregister int
		register   int
		size       int64
		want       string
	}{
		{name: "above-one-gb", unregister: 2, size: 600 * mib, want: "2 unregistered mutation copies, 1.2 GB total (this project and others)"},
		{name: "below-one-gb", unregister: 2, size: 400 * mib},
		{name: "no-copies"},
		{name: "registered-do-not-count", unregister: 1, register: 1, size: 600 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := paneContextFixture(t, doctorFootprintRules())
			parent := t.TempDir()
			env["TMPDIR"], env["SOHO_COPIES_DIR"], env["HERDR_WORKSPACE_ID"] = parent, parent, "ws"
			env["SOHO_PRESSURE_DISK_FREE_MIN_GB"] = "0"
			oldDisk, oldDevice, oldSize := platform.DiskFree, platform.DiskDevice, doctorCopiesSize
			t.Cleanup(func() {
				platform.DiskFree, platform.DiskDevice, doctorCopiesSize = oldDisk, oldDevice, oldSize
			})
			platform.DiskFree = func(string) (int64, int64, bool) { return 50, 100, true }
			platform.DiskDevice = func(string) (string, bool) { return "copy", true }
			doctorCopiesSize = func(context.Context, string) (int64, bool) { return tc.size, true }
			for i := 0; i < tc.unregister; i++ {
				if err := os.Mkdir(filepath.Join(parent, fmt.Sprintf("soho-mutation-u%d", i)), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.register > 0 {
				state := filepath.Join(env["SOHO_DIR"], "ws")
				if err := os.MkdirAll(state, 0700); err != nil {
					t.Fatal(err)
				}
				var rows strings.Builder
				for i := 0; i < tc.register; i++ {
					p := filepath.Join(parent, fmt.Sprintf("soho-mutation-r%d", i))
					if err := os.Mkdir(p, 0700); err != nil {
						t.Fatal(err)
					}
					rows.WriteString(p + "\towner\tpane\tcreated\tsource\torigin\n")
				}
				if err := os.WriteFile(core.CopiesFile(state), []byte(rows.String()), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := core.LoadConfig(env, cwd)
			var out bytes.Buffer
			doctorCopiesPressure(&cfg, env, cwd, &Say{Out: &out})
			got := out.String()
			if tc.want == "" {
				if strings.Contains(got, "unregistered mutation copies") {
					t.Fatalf("silent case gained a volume line:\n%s", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("output lacks %q:\n%s", tc.want, got)
			}
			if strings.Contains(got, "warn") {
				t.Fatalf("a no-pressure fixture gained the pressure warning:\n%s", got)
			}
		})
	}
}

// TestSoh783DoctorCopiesVolumeUnderPressure: with pressure the warning
// and the top-5 listing stay, and the volume line joins them.
func TestSoh783DoctorCopiesVolumeUnderPressure(t *testing.T) {
	env, cwd := paneContextFixture(t, doctorFootprintRules())
	parent := t.TempDir()
	env["TMPDIR"], env["SOHO_COPIES_DIR"], env["HERDR_WORKSPACE_ID"] = parent, parent, "ws"
	env["SOHO_PRESSURE_DISK_FREE_PERCENT"] = "15"
	env["SOHO_PRESSURE_DISK_FREE_MIN_GB"] = "0"
	oldDisk, oldDevice, oldSize := platform.DiskFree, platform.DiskDevice, doctorCopiesSize
	t.Cleanup(func() {
		platform.DiskFree, platform.DiskDevice, doctorCopiesSize = oldDisk, oldDevice, oldSize
	})
	platform.DiskFree = func(path string) (int64, int64, bool) {
		if path == parent {
			return 1, 100, true
		}
		return 50, 100, true
	}
	platform.DiskDevice = func(string) (string, bool) { return "copy", true }
	doctorCopiesSize = func(context.Context, string) (int64, bool) { return 600 * 1024 * 1024, true }
	copyPath := filepath.Join(parent, "soho-mutation-heavy")
	if err := os.Mkdir(copyPath, 0700); err != nil {
		t.Fatal(err)
	}
	secondPath := filepath.Join(parent, "soho-mutation-heavy-two")
	if err := os.Mkdir(secondPath, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := core.LoadConfig(env, cwd)
	var out bytes.Buffer
	doctorCopiesPressure(&cfg, env, cwd, &Say{Out: &out})
	got := out.String()
	if !strings.Contains(got, "warn") {
		t.Fatalf("pressure warning missing:\n%s", got)
	}
	if !strings.Contains(got, copyPath) || !strings.Contains(got, secondPath) {
		t.Fatalf("pressure listing missing the copies:\n%s", got)
	}
	if !strings.Contains(got, "2 unregistered mutation copies, 1.2 GB total") {
		t.Fatalf("volume line missing:\n%s", got)
	}
}
