package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedRetiredPlacarSlice writes the accepted dispatch pair (composed brief +
// sidecar) of one agent into the fixture state dir: the shape that made the
// former closing release print a scoreboard row (SOH-584 fatia 3, retired by
// SOH-679).
func seedRetiredPlacarSlice(t *testing.T, state, agent string) {
	t.Helper()
	briefs := filepath.Join(state, "briefs")
	if err := os.MkdirAll(briefs, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := "20261201T100000"
	if err := os.WriteFile(filepath.Join(briefs, agent+"-"+ts+".md"), []byte("Type: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := `{"version":1,"kind":"grok","model":"grok-4.7","effort":"","submission":"accepted","role":"implementer"}`
	if err := os.WriteFile(filepath.Join(briefs, agent+"-"+ts+".dispatch.json"), []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestPlacarIsAnUnknownCommand: the retired scoreboard command is an ordinary
// unknown command — same exit code and the same diagnostic as an invented
// word, `help placar` included, under both transports — and its usage entry is
// gone (SOH-679).
func TestPlacarIsAnUnknownCommand(t *testing.T) {
	t.Run("same diagnostic as an invented command", func(t *testing.T) {
		env, cwd := commandFixture(t)
		code, out, errOut := runIn(t, []string{"placar"}, env, cwd)
		inventedCode, inventedOut, inventedErr := runIn(t, []string{"frobnicate"}, env, cwd)
		if code != inventedCode || inventedCode != 2 {
			t.Fatalf("placar exits %d, the invented command exits %d; want both 2", code, inventedCode)
		}
		if out != "" || inventedOut != "" {
			t.Fatalf("placar stdout=%q, invented stdout=%q; want both empty", out, inventedOut)
		}
		if want := "soho: unknown command 'placar'\n"; errOut != want {
			t.Fatalf("placar stderr=%q; want %q", errOut, want)
		}
		if !strings.HasPrefix(inventedErr, "soho: unknown command 'frobnicate'") {
			t.Fatalf("invented command stderr=%q; want the unknown-command message", inventedErr)
		}
	})

	t.Run("help placar is unknown too", func(t *testing.T) {
		env, cwd := commandFixture(t)
		code, out, errOut := runIn(t, []string{"help", "placar"}, env, cwd)
		if code != 2 || out != "" || errOut != "soho: unknown command 'placar'\n" {
			t.Fatalf("help placar: code=%d out=%q err=%q; want exit 2 with the unknown-command message", code, out, errOut)
		}
	})

	t.Run("transport=hc keeps the unknown diagnostic", func(t *testing.T) {
		// A command left registered but refused by the hc entry guard dies
		// with the guard's own line, never with this one.
		f := newHcGuardFixture(t)
		code, out, errOut := f.run(t, "placar")
		if code != 2 || out != "" || errOut != "soho: unknown command 'placar'\n" {
			t.Fatalf("hc placar: code=%d out=%q err=%q; want exit 2 with the unknown-command message", code, out, errOut)
		}
	})

	t.Run("the usage text does not list it", func(t *testing.T) {
		env, cwd := commandFixture(t)
		code, out, errOut := runIn(t, []string{"help"}, env, cwd)
		if code != 0 || errOut != "" {
			t.Fatalf("help: code=%d stderr=%q", code, errOut)
		}
		if strings.Contains(out, "placar") {
			t.Fatalf("the usage text still lists placar:\n%s", out)
		}
	})
}

// TestReleaseClosePrintsNoPlacarReminder: a closing release of an
// implementer whose slice used to produce a scoreboard row exits 0, prints
// `released <agent>` and no scoreboard line — with --close and with --force
// (SOH-679).
func TestReleaseClosePrintsNoPlacarReminder(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		setup func(*testing.T, *releaseFixture)
		want  string
	}{
		{"close keeps its output", []string{"worker", "--close"}, func(t *testing.T, f *releaseFixture) {
			addReleaseReport(t, f.state, "worker", false)
		}, "closed pane p-worker\nreleased worker\n"},
		{"force keeps its output", []string{"worker", "--force"}, func(t *testing.T, f *releaseFixture) {}, "released worker\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseFixture(t, "", "")
			tc.setup(t, f)
			seedRetiredPlacarSlice(t, f.state, "worker")
			r := f.run(t, tc.args...)
			if r.code != 0 || r.stdout != tc.want || strings.Contains(r.stderr, "placar") {
				t.Fatalf("release code=%d stdout=%q stderr=%q; want exit 0 with %q", r.code, r.stdout, r.stderr, tc.want)
			}
			for _, line := range strings.Split(r.stdout, "\n") {
				if strings.Contains(line, "placar") {
					t.Fatalf("the release still prints a scoreboard line: %q", line)
				}
			}
		})
	}
}
