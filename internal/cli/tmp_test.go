package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestTmpCommand covers every line of the SOH-581 "Input and response"
// table that concerns `soho tmp`: create, print, register, the upsert of a
// repeated call, the exit-2 refusals that create nothing, and the hostile
// registry lines that are ignored with a warning.
func TestTmpCommand(t *testing.T) {
	t.Run("creates, prints the absolute path and registers the line", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		code, out, errOut := f.run(t, f.env, "tmp", "gate-1")
		want := filepath.Join(f.repo, ".tmp", "gate-1") + string(filepath.Separator)
		if code != 0 || out != want+"\n" || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q; want the printed path %q", code, out, errOut, want)
		}
		info, err := os.Stat(filepath.Join(f.repo, ".tmp", "gate-1"))
		if err != nil || !info.IsDir() {
			t.Fatalf("the directory was not created: %v", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Fatalf("mode=%v; want 0700", info.Mode().Perm())
		}
		rows, warnings, err := core.ReadTmps(f.stateDir(t), f.repo)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("rows=%#v warnings=%v err=%v", rows, warnings, err)
		}
		if len(rows) != 1 || rows[0].Path != filepath.Join(f.repo, ".tmp", "gate-1") || rows[0].Owner != "worker" || rows[0].Pane != "p-worker" {
			t.Fatalf("rows=%#v; want the registered row of the calling agent", rows)
		}
	})

	t.Run("the second call prints the same path and does not duplicate the line", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		firstCode, firstOut, _ := f.run(t, f.env, "tmp", "gate-1")
		secondCode, secondOut, errOut := f.run(t, f.env, "tmp", "gate-1")
		if firstCode != 0 || secondCode != 0 || firstOut != secondOut || secondOut == "" || errOut != "" {
			t.Fatalf("first: code=%d out=%q; second: code=%d out=%q err=%q; want the same path and no error", firstCode, firstOut, secondCode, secondOut, errOut)
		}
		rows, _, err := core.ReadTmps(f.stateDir(t), f.repo)
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows=%#v err=%v; want the single line", rows, err)
		}
	})

	t.Run("refuses names outside the rule with exit 2 and creates nothing", func(t *testing.T) {
		bad := []string{"../x", "", "A", "a/b", "..", ".", "a b", "-x", "--force", strings.Repeat("a", 65)}
		for _, name := range bad {
			f := newCopiesFixture(t, []fakecli.Rule{})
			code, out, errOut := f.run(t, f.env, "tmp", name)
			if code != 2 || out != "" || !strings.Contains(errOut, tmpUsage) {
				t.Fatalf("name=%q: code=%d out=%q err=%q; want the exit-2 usage refusal", name, code, out, errOut)
			}
			if _, err := os.Stat(filepath.Join(f.repo, ".tmp")); !os.IsNotExist(err) {
				t.Fatalf("name=%q created .tmp: %v", name, err)
			}
			if _, err := os.Stat(core.TmpFile(f.stateDir(t))); !os.IsNotExist(err) {
				t.Fatalf("name=%q wrote the registry: %v", name, err)
			}
		}
	})

	t.Run("refuses a missing name and extra arguments", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		if code, _, errOut := f.run(t, f.env, "tmp"); code != 2 || !strings.Contains(errOut, tmpUsage) {
			t.Fatalf("no name: code=%d err=%q", code, errOut)
		}
		if code, _, errOut := f.run(t, f.env, "tmp", "a", "b"); code != 2 || !strings.Contains(errOut, tmpUsage) {
			t.Fatalf("two names: code=%d err=%q", code, errOut)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("refuses a destination that exists and is not a directory", func(t *testing.T) {
			f := newCopiesFixture(t, []fakecli.Rule{})
			if err := os.MkdirAll(filepath.Join(f.repo, ".tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(f.repo, ".tmp", "gate-1")
			if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := f.run(t, f.env, "tmp", "gate-1")
			if code != 2 || out != "" || !strings.Contains(errOut, "exists and is not a directory") {
				t.Fatalf("file: code=%d out=%q err=%q", code, out, errOut)
			}
			target := filepath.Join(f.tmp, "link-target")
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(f.repo, ".tmp", "link-1")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			code, out, errOut = f.run(t, f.env, "tmp", "link-1")
			if code != 2 || out != "" || !strings.Contains(errOut, "exists and is not a directory") {
				t.Fatalf("symlink: code=%d out=%q err=%q", code, out, errOut)
			}
		})
	}

	// The review fix F2: when .tmp is a symlink pointing outside the project
	// root, tmp refuses with exit 2 and creates nothing outside.
	if runtime.GOOS != "windows" {
		t.Run("a .tmp symlink refuses and creates nothing outside", func(t *testing.T) {
			f := newCopiesFixture(t, []fakecli.Rule{})
			outside := filepath.Join(f.root, "outside-tmp")
			if err := os.MkdirAll(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(f.repo, ".tmp")); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := f.run(t, f.env, "tmp", "gate-1")
			if code != 2 || out != "" || !strings.Contains(errOut, "not a real directory") {
				t.Fatalf("code=%d out=%q err=%q; want the exit-2 symlink refusal", code, out, errOut)
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("the refused tmp created %d entries outside the project root", len(entries))
			}
			if _, err := os.Stat(core.TmpFile(f.stateDir(t))); !os.IsNotExist(err) {
				t.Fatalf("the refused tmp wrote the registry: %v", err)
			}
		})
	}

	t.Run("ignores malformed and outside registry lines with a warning", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		sd := f.stateDir(t)
		raw := "path\towner\tpane\tcreated\n" +
			"malformed\n" +
			"/outside\t-\t-\t2026-01-01T00:00:00Z\n" +
			filepath.Join(f.repo, ".tmp", "gate-1") + "\tworker\tp-worker\t2026-01-01T00:00:00Z\n"
		if err := os.WriteFile(core.TmpFile(sd), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := f.run(t, f.env, "tmp", "gate-1")
		if code != 0 || out == "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(errOut, "tmp.tsv: ignored the malformed line") || !strings.Contains(errOut, "its path is outside") {
			t.Fatalf("err=%q; want the two warnings", errOut)
		}
		rows, _, err := core.ReadTmps(sd, f.repo)
		if err != nil || len(rows) != 1 || rows[0].Path != filepath.Join(f.repo, ".tmp", "gate-1") {
			t.Fatalf("rows=%#v err=%v; want the single in-scope row", rows, err)
		}
	})

	t.Run("SOHO_NOWRITE=1 refuses because it writes", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		env := f.env.Clone()
		env["SOHO_NOWRITE"] = "1"
		code, out, errOut := f.run(t, env, "tmp", "gate-1")
		if code != 2 || out != "" || !strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(f.repo, ".tmp")); !os.IsNotExist(err) {
			t.Fatalf("the refused call created .tmp: %v", err)
		}
	})
}
