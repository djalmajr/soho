package cli

// SOH-991 and SOH-992 over the real commands: the list that `- inherit:
// previous brief` adds, in the sidecar, in the prompt, in wait and in the Git
// audit, and the model_cap warning of a worker that comes back.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const soh991Inherit = "- inherit: previous brief\n"

// soh991Recorded is git_previous_owned of the dispatch of report.
func soh991Recorded(t *testing.T, f *dispatchArrivalFixture, report string) any {
	t.Helper()
	return headSidecar(t, dispatch.DispatchSidecar(filepath.Join(f.root, "state", "ws", "briefs", filepath.Base(report))))["git_previous_owned"]
}

// soh991Agree checks one dispatch that is open: the prompt block is want, in
// that order, wait refuses a blocked-by-scope marker for each path of want and
// for no other, and the Git audit puts every other changed file outside.
func soh991Agree(t *testing.T, f *dispatchArrivalFixture, prompt, report string, want ...string) {
	t.Helper()
	if got := soh961Block(prompt); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("block = %q, want %q", got, want)
	}
	all := []string{"dir/a.go", "dir/b.go", "dir/a_test.go", "other/z.go"}
	body := ""
	for _, file := range all {
		reopenDispatchWrite(t, filepath.Join(f.root, file), "edited for "+report+"\n")
		body += "- [partial] x blocked-by-scope: " + file + ":1 — edit\n"
	}
	body += "\n## Files changed\n"
	for _, file := range all {
		body += "- `" + file + "`\n"
	}
	said := soh961Settle(t, f, report, body)
	outside := soh961Outside(said)
	for _, file := range all {
		listed := strings.Contains("|"+strings.Join(want, "|")+"|", "|"+file+"|")
		if strings.Contains(said, "marks '"+file+"' blocked by scope") != listed {
			t.Errorf("wait: %s listed = %t\n%s", file, !listed, said)
		}
		if strings.Contains(outside, file) == listed {
			t.Errorf("Git audit: %s listed = %t: %q", file, !listed, outside)
		}
	}
}

// soh991Chain sends task A (dir/a.go), settles it and sends its correction B
// (dir/b.go and the inherited list), which stays open.
func soh991Chain(t *testing.T, f *dispatchArrivalFixture) (prompt, report string) {
	t.Helper()
	_, first, _ := soh961Dispatch(t, f, soh961Brief(f, "- dir/a.go"))
	soh961Settle(t, f, first, "## Files changed\nNone.\n")
	prompt, report, _ = soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/b.go"))
	return prompt, report
}

func TestSoh991AmendmentInheritsTheOpenTask(t *testing.T) {
	for _, tc := range []struct {
		name       string
		amendments []string
		want       []string // nil: the prompt has no block
	}{
		{"own items and the directive", []string{soh991Inherit + "- other/z.go"}, []string{"other/z.go", "dir/b.go", "dir/a.go"}},
		{"the directive alone", []string{soh991Inherit}, []string{"dir/b.go", "dir/a.go"}},
		{"an amendment of an amendment", []string{soh991Inherit + "- other/z.go", soh991Inherit + "- dir/a_test.go"}, []string{"dir/a_test.go", "other/z.go", "dir/b.go", "dir/a.go"}},
		{"after an amendment that replaced the list", []string{"- other/z.go", soh991Inherit + "- dir/a_test.go"}, []string{"dir/a_test.go", "other/z.go"}},
		{"after an amendment without the section", []string{soh991Inherit + "- other/z.go", "", soh991Inherit}, []string{"other/z.go", "dir/b.go", "dir/a.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh961Fixture(t)
			prompt, report := soh991Chain(t, f)
			for _, owned := range tc.amendments {
				body := "# Note\nNo scope here.\n"
				if owned != "" {
					body = "# Owned files\n" + owned + "\n"
				}
				prompt, report, _ = soh961Dispatch(t, f, body, "--amend")
			}
			soh991Agree(t, f, prompt, report, tc.want...)
		})
	}
}

// An amendment without the section keeps the whole list for the Git audit,
// and for the correction that follows it.
func TestSoh991AmendmentWithoutTheSection(t *testing.T) {
	f := soh961Fixture(t)
	soh991Chain(t, f)
	soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- other/z.go\n", "--amend")
	_, report, _ := soh961Dispatch(t, f, "# Note\nNo scope here.\n", "--amend")
	for _, file := range []string{"dir/a.go", "dir/b.go", "dir/a_test.go", "other/z.go"} {
		reopenDispatchWrite(t, filepath.Join(f.root, file), "edited\n")
	}
	outside := soh961Outside(soh961Settle(t, f, report, "## Files changed\n- `dir/a.go`\n"))
	if !strings.Contains(outside, "dir/a_test.go") || strings.Contains(outside, "dir/a.go") || strings.Contains(outside, "dir/b.go") || strings.Contains(outside, "other/z.go") {
		t.Fatalf("outside = %q, want only dir/a_test.go", outside)
	}
	prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit))
	soh991Agree(t, f, prompt, report, "other/z.go", "dir/b.go", "dir/a.go")
}

// F1.1: a bare name is inherited as the path that it was for the task that
// listed it, also when that file moved since.
func TestSoh991BareNameKeepsItsPath(t *testing.T) {
	f := soh961Fixture(t)
	_, report, _ := soh961Dispatch(t, f, soh961Brief(f, "- z.go"))
	soh961Settle(t, f, report, "## Files changed\nNone.\n")
	headGit(t, f.env, f.root, "mv", "other/z.go", "dir/z.go")
	headGit(t, f.env, f.root, "commit", "-m", "move")
	prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/b.go"))
	if got := soh991Recorded(t, f, report); !reflect.DeepEqual(got, []any{"other/z.go"}) {
		t.Fatalf("record = %v, want the path of the first task", got)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "other"), 0o700); err != nil {
		t.Fatal(err)
	}
	soh991Agree(t, f, prompt, report, "dir/b.go", "other/z.go")
}

func TestSoh991CorrectionOfACorrection(t *testing.T) {
	f := soh961Fixture(t)
	_, report := soh991Chain(t, f)
	soh961Settle(t, f, report, "## Files changed\nNone.\n")
	prompt, report, stderr := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- other/z.go"))
	if strings.Contains(stderr, "no previous task") {
		t.Fatalf("the lint denies the previous task: %s", stderr)
	}
	soh991Agree(t, f, prompt, report, "other/z.go", "dir/b.go", "dir/a.go")
	// A long chain repeats items on purpose: the record stays at three.
	for range 3 {
		_, report, _ = soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/a.go\n- dir/b.go"))
		soh961Settle(t, f, report, "## Files changed\nNone.\n")
	}
	if got := soh991Recorded(t, f, report); !reflect.DeepEqual(got, []any{"dir/a.go", "dir/b.go", "other/z.go"}) {
		t.Fatalf("record = %v, want each item once", got)
	}
}

// The second send has the list of the first one, also when an amendment
// changed the task between them.
func TestSoh991ResendKeepsTheFirstList(t *testing.T) {
	for _, tc := range []struct{ name, amendment string }{
		{"at once", ""},
		{"after an amendment that adds", "# Owned files\n" + soh991Inherit + "- other/z.go\n"},
		{"after an amendment that replaces", "# Owned files\n- other/z.go\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh961Fixture(t)
			_, first := soh991Chain(t, f)
			if tc.amendment != "" {
				soh961Dispatch(t, f, tc.amendment, "--amend")
			}
			var prompt, report string
			for range 2 { // the third send too
				prompt, report, _ = soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/b.go"), "--resend")
				if got, want := soh991Recorded(t, f, report), soh991Recorded(t, f, first); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(got, []any{"dir/a.go"}) {
					t.Fatalf("record = %v, first send = %v", got, want)
				}
			}
			soh991Agree(t, f, prompt, report, "dir/b.go", "dir/a.go")
		})
	}
	t.Run("another brief is a correction", func(t *testing.T) {
		f := soh961Fixture(t)
		soh991Chain(t, f)
		prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- other/z.go"), "--resend")
		soh991Agree(t, f, prompt, report, "other/z.go", "dir/b.go", "dir/a.go")
	})
	t.Run("a first task has nothing to inherit", func(t *testing.T) {
		f := soh961Fixture(t)
		body := soh961Brief(f, soh991Inherit+"- dir/b.go")
		soh961Dispatch(t, f, body)
		_, report, stderr := soh961Dispatch(t, f, body, "--resend")
		if got := soh991Recorded(t, f, report); got != nil || !strings.Contains(stderr, "no previous task in this worktree; list the paths in the brief\n") {
			t.Fatalf("record = %v stderr=%s", got, stderr)
		}
	})
	t.Run("an amendment sent again", func(t *testing.T) {
		f := soh961Fixture(t)
		soh991Chain(t, f)
		body := "# Owned files\n" + soh991Inherit + "- other/z.go\n"
		_, first, _ := soh961Dispatch(t, f, body, "--amend")
		prompt, report, _ := soh961Dispatch(t, f, body, "--amend", "--resend")
		if got, want := soh991Recorded(t, f, report), soh991Recorded(t, f, first); !reflect.DeepEqual(got, want) {
			t.Fatalf("record = %v, first send = %v", got, want)
		}
		soh991Agree(t, f, prompt, report, "other/z.go", "dir/b.go", "dir/a.go")
	})
}

// F1.3: an amendment with the bytes of the brief is another send.
func TestSoh991ResendTellsTheFormApart(t *testing.T) {
	f := soh961Fixture(t)
	soh991Chain(t, f)
	body := soh961Brief(f, soh991Inherit+"- dir/b.go")
	_, amended, _ := soh961Dispatch(t, f, body, "--amend")
	_, report, _ := soh961Dispatch(t, f, body, "--resend")
	if got := soh991Recorded(t, f, amended); !reflect.DeepEqual(got, []any{"dir/b.go", "dir/a.go"}) {
		t.Fatalf("amendment record = %v", got)
	}
	if got := soh991Recorded(t, f, report); !reflect.DeepEqual(got, []any{"dir/a.go"}) {
		t.Fatalf("record = %v, want the one of the first plain send", got)
	}
}

// F2.1: without the record of the first send the list is the one of the open
// task: the send goes on, and says it once.
func TestSoh991ResendWarnsAboutAnUnreadableRecord(t *testing.T) {
	const warning = "soho: warning: dispatch: --resend could not read the record of an earlier send of this task; the inherited Owned files may include files of a later amendment; list the paths in the brief to be sure\n"
	amendment := "# Owned files\n" + soh991Inherit + "- other/z.go\n"
	resend := func(t *testing.T, f *dispatchArrivalFixture, owned string, warns int) (prompt, report string) {
		t.Helper()
		prompt, report, stderr := soh961Dispatch(t, f, soh961Brief(f, owned), "--resend")
		if strings.Count(stderr, warning) != warns || strings.Count(stderr, "--resend could not") != warns {
			t.Fatalf("want %d warnings: %s", warns, stderr)
		}
		return prompt, report
	}
	record := func(f *dispatchArrivalFixture, report string) string {
		return dispatch.DispatchSidecar(filepath.Join(f.root, "state", "ws", "briefs", filepath.Base(report)))
	}
	for name, content := range map[string]string{"missing": "", "cut": "{", "not an object": `["../../x"]`, "without the digest": `{"git_previous_owned":["../../x"]}`} {
		t.Run(name, func(t *testing.T) {
			f := soh961Fixture(t)
			_, first := soh991Chain(t, f)
			soh961Dispatch(t, f, amendment, "--amend")
			if err := os.Remove(record(f, first)); err != nil {
				t.Fatal(err)
			}
			if content != "" {
				reopenDispatchWrite(t, record(f, first), content)
			}
			prompt, report := resend(t, f, soh991Inherit+"- dir/b.go", 1)
			soh991Agree(t, f, prompt, report, "dir/b.go", "other/z.go", "dir/a.go")
		})
	}
	t.Run("without permission", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("the mode does not stop this reader")
		}
		f := soh961Fixture(t)
		_, first := soh991Chain(t, f)
		soh961Dispatch(t, f, amendment, "--amend")
		if err := os.Chmod(record(f, first), 0); err != nil {
			t.Fatal(err)
		}
		resend(t, f, soh991Inherit+"- dir/b.go", 1)
	})
	t.Run("two unreadable members", func(t *testing.T) {
		f := soh961Fixture(t)
		_, first := soh991Chain(t, f)
		_, second, _ := soh961Dispatch(t, f, amendment, "--amend")
		soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- dir/a_test.go\n", "--amend")
		reopenDispatchWrite(t, record(f, first), "{")
		reopenDispatchWrite(t, record(f, second), "{")
		resend(t, f, soh991Inherit+"- dir/b.go", 1)
	})
	t.Run("nothing is inherited", func(t *testing.T) {
		f := soh961Fixture(t)
		_, first := soh991Chain(t, f)
		if err := os.Remove(record(f, first)); err != nil {
			t.Fatal(err)
		}
		// The lint says that there is no previous task; that is the one warning.
		prompt, report := resend(t, f, soh991Inherit+"- dir/b.go", 0)
		soh991Agree(t, f, prompt, report, "dir/b.go")
	})
	t.Run("the first send is readable", func(t *testing.T) {
		f := soh961Fixture(t)
		soh991Chain(t, f)
		_, amended, _ := soh961Dispatch(t, f, amendment, "--amend")
		reopenDispatchWrite(t, record(f, amended), "{")
		prompt, report := resend(t, f, soh991Inherit+"- dir/b.go", 0)
		soh991Agree(t, f, prompt, report, "dir/b.go", "dir/a.go")
	})
	t.Run("an edited brief", func(t *testing.T) {
		f := soh961Fixture(t)
		soh991Chain(t, f)
		soh961Dispatch(t, f, amendment, "--amend")
		resend(t, f, soh991Inherit+"- dir/a_test.go", 0)
	})
	t.Run("a brief that does not inherit", func(t *testing.T) {
		f := soh961Fixture(t)
		_, first := soh991Chain(t, f)
		soh961Dispatch(t, f, amendment, "--amend")
		reopenDispatchWrite(t, record(f, first), "{")
		resend(t, f, "- dir/b.go", 0)
	})
}

// A resent amendment without the section reads the section of the last one that
// has it, so it needs the list of the open task, not the one it had before.
func TestSoh991ResentAmendmentWithoutTheSection(t *testing.T) {
	f := soh961Fixture(t)
	soh991Chain(t, f)
	const note = "# Note\nNo scope here.\n"
	soh961Dispatch(t, f, note, "--amend")
	soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- other/z.go\n", "--amend")
	soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- dir/a_test.go\n", "--amend")
	soh961Dispatch(t, f, note, "--amend", "--resend")
	prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit))
	soh991Agree(t, f, prompt, report, "dir/a_test.go", "other/z.go", "dir/b.go", "dir/a.go")
}

// The brief of the open task is gone: the amendment has what its sidecar kept,
// in the prompt and in the audit.
func TestSoh991AmendmentOfAnUnreadableTask(t *testing.T) {
	f := soh961Fixture(t)
	soh991Chain(t, f)
	_, report, _ := soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- other/z.go\n", "--amend")
	if err := os.Remove(filepath.Join(f.root, "state", "ws", "briefs", filepath.Base(report))); err != nil {
		t.Fatal(err)
	}
	prompt, report, _ := soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- dir/a_test.go\n", "--amend")
	soh991Agree(t, f, prompt, report, "dir/a_test.go", "dir/b.go", "dir/a.go")
}

// The lint finds the directive under a configured heading as the readers do.
func TestSoh991LintReadsTheConfiguredHeading(t *testing.T) {
	f := soh961Fixture(t)
	f.env["SOHO_BRIEF_LINT_ALIASES"] = "Owned files=My paths"
	body := strings.Replace(soh961Brief(f, soh991Inherit), "# Owned files", "# My paths", 1)
	_, _, stderr := soh961Dispatch(t, f, "Scope query: git grep -l base\n"+body)
	if !strings.Contains(stderr, "no previous task in this worktree") || !strings.Contains(stderr, "Scope query not compared") || strings.Contains(stderr, "names no path") {
		t.Fatalf("stderr = %s", stderr)
	}
}

// A sidecar of v0.8.11 holds the inherited part alone: it is read as it is.
func TestSoh991OldSidecarIsReadAsItIs(t *testing.T) {
	f := soh961Fixture(t)
	_, report := soh991Chain(t, f)
	_, amended, _ := soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- other/z.go\n", "--amend")
	path := dispatch.DispatchSidecar(filepath.Join(f.root, "state", "ws", "briefs", filepath.Base(amended)))
	side := headSidecar(t, path)
	side["git_previous_owned"] = soh991Recorded(t, f, report) // what v0.8.11 copied
	raw, err := json.Marshal(side)
	if err != nil {
		t.Fatal(err)
	}
	reopenDispatchWrite(t, path, string(raw))
	prompt, next, _ := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit))
	soh991Agree(t, f, prompt, next, "other/z.go", "dir/a.go")
}

// The list belongs to one worktree, and a read-only task or one without the
// section hands down nothing.
func TestSoh991NothingToInherit(t *testing.T) {
	t.Run("another worktree in the middle", func(t *testing.T) {
		f := soh961Fixture(t)
		_, report := soh991Chain(t, f)
		soh961Settle(t, f, report, "## Files changed\nNone.\n")
		other := t.TempDir()
		headInit(t, f.env, other)
		reopenDispatchWrite(t, filepath.Join(other, "x.go"), "base\n")
		headGit(t, f.env, other, "add", "x.go")
		headGit(t, f.env, other, "commit", "-m", "fixture")
		moved := strings.Replace(soh961Brief(f, soh991Inherit+"- x.go"), "Worktree: "+f.root, "Worktree: "+other, 1)
		prompt, report, stderr := soh961Dispatch(t, f, moved)
		if got := soh961Block(prompt); strings.Join(got, "|") != "x.go" || soh991Recorded(t, f, report) != nil || !strings.Contains(stderr, "no previous task in this worktree") {
			t.Fatalf("block=%q record=%v stderr=%s", got, soh991Recorded(t, f, report), stderr)
		}
		soh961Settle(t, f, report, "## Files changed\nNone.\n")
		prompt, report, _ = soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/b.go"))
		if soh991Recorded(t, f, report) != nil {
			t.Fatalf("the first worktree's list came back: %v", soh991Recorded(t, f, report))
		}
		soh991Agree(t, f, prompt, report, "dir/b.go")
	})
	for name, first := range map[string]string{"a task without the section": "", "a read-only task": "reviewer"} {
		t.Run(name, func(t *testing.T) {
			f := soh961Fixture(t)
			body := strings.Split(soh961Brief(f, ""), "# Owned files")[0]
			extra := []string{}
			if first != "" {
				extra = []string{"--role", first}
			}
			_, report, _ := soh961Dispatch(t, f, body, extra...)
			soh961Settle(t, f, report, "## Files changed\nNone.\n")
			prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/b.go"))
			soh991Agree(t, f, prompt, report, "dir/b.go")
		})
	}
}

// soh991Peer adds a worker 'peer' that is still editing the owned items, with
// the inherited list that its dispatch recorded.
func soh991Peer(t *testing.T, f *dispatchArrivalFixture, owned string, inherited ...string) {
	t.Helper()
	sd := filepath.Join(f.root, "state", "ws")
	raw, err := os.ReadFile(filepath.Join(sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range strings.Split(string(raw), "\n") {
		if cols := strings.Split(row, "\t"); cols[0] == "worker" {
			cols[0], cols[1] = "peer", "w0test:p0b"
			reopenDispatchWrite(t, filepath.Join(sd, "agents.tsv"), strings.TrimRight(string(raw), "\n")+"\n"+strings.Join(cols, "\t")+"\n")
		}
	}
	record, err := json.Marshal(map[string]any{"git_tree": f.root, "git_previous_owned": inherited})
	if err != nil {
		t.Fatal(err)
	}
	composed := filepath.Join(sd, "briefs", "peer-1.md")
	reopenDispatchWrite(t, composed, "# Brief\n\n"+soh961Brief(f, owned)+"\n# Report contract\n")
	reopenDispatchWrite(t, dispatch.DispatchSidecar(composed), string(record))
	reopenDispatchWrite(t, core.LastReportPath(sd, "peer"), filepath.Join(sd, "reports", "peer-1.md")+"\n")
}

// The overlap warning reads the same list, under a configured heading too.
func TestSoh991OverlapReadsTheWholeList(t *testing.T) {
	for _, heading := range []string{"# Owned files", "# My paths"} {
		t.Run(heading, func(t *testing.T) {
			f := soh961Fixture(t)
			f.env["SOHO_BRIEF_LINT_ALIASES"] = "Owned files=My paths"
			_, report := soh991Chain(t, f)
			soh961Settle(t, f, report, "## Files changed\nNone.\n")
			soh991Peer(t, f, "- dir/a.go")
			body := strings.Replace(soh961Brief(f, soh991Inherit+"- other/z.go"), "# Owned files", heading, 1)
			prompt, report, stderr := soh961Dispatch(t, f, body)
			if !strings.Contains(stderr, "owns files that 'peer' is still editing: dir/a.go") {
				t.Fatalf("no overlap for the inherited dir/a.go: %s", stderr)
			}
			soh991Agree(t, f, prompt, report, "other/z.go", "dir/b.go", "dir/a.go")
		})
	}
}

// F1.2: the overlap of a second send reads the list of the first one, without
// the file that an amendment added.
func TestSoh991ResendOverlapReadsTheFirstList(t *testing.T) {
	for owned, warns := range map[string]bool{"- other/z.go": false, "- dir/a.go": true} {
		t.Run(owned, func(t *testing.T) {
			f := soh961Fixture(t)
			soh991Chain(t, f)
			soh961Dispatch(t, f, "# Owned files\n"+soh991Inherit+"- other/z.go\n", "--amend")
			soh991Peer(t, f, owned)
			_, _, stderr := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+"- dir/b.go"), "--resend")
			if strings.Contains(stderr, "is still editing") != warns {
				t.Fatalf("overlap = %t, want %t: %s", !warns, warns, stderr)
			}
		})
	}
}

// F3.1: "new tests" is no file, so it crosses nothing; a real file still does.
func TestSoh991OverlapSkipsNewTests(t *testing.T) {
	const newTests = "\x00new tests"
	for _, tc := range []struct {
		name, first, mine, peer string
		peerInherits            []string
		want                    string
	}{
		{"nothing else in common", "- dir/a.go\n- new tests", "- dir/b.go", soh991Inherit + "- other/z.go", []string{newTests}, ""},
		{"a file in common besides it", "- dir/a.go\n- new tests", "- dir/b.go", soh991Inherit + "- other/z.go", []string{newTests, "dir/a.go"}, "dir/a.go"},
		{"the peer owns a glob", "- new tests", "- dir/b.go", "- *", nil, ""},
		{"this brief owns a glob", "- dir/a.go", "- *", soh991Inherit + "- other/z.go", []string{newTests}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh961Fixture(t)
			_, report, _ := soh961Dispatch(t, f, soh961Brief(f, tc.first))
			soh961Settle(t, f, report, "## Files changed\nNone.\n")
			soh991Peer(t, f, tc.peer, tc.peerInherits...)
			_, _, stderr := soh961Dispatch(t, f, soh961Brief(f, soh991Inherit+tc.mine))
			_, got, _ := strings.Cut(stderr, "owns files that 'peer' is still editing: ")
			if got, _, _ = strings.Cut(got, "\n"); got != tc.want {
				t.Fatalf("overlap = %q, want %q", got, tc.want)
			}
		})
	}
}

// addHcRules puts rules after the ones that the fixture's fake hc has.
func addHcRules(t *testing.T, bin string, rules []fakecli.Rule) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(bin, "hc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	writeLifecycleRules(t, bin, append(script.Rules, rules...))
}

// reopen --redispatch closes the task and sends its brief to a new worker,
// which has the list of the first send.
func TestSoh991RedispatchKeepsTheFirstList(t *testing.T) {
	f := newReopenHcFixture(t)
	git := waitingGitOnlyDir(t)
	f.env["PATH"] += string(os.PathListSeparator) + git
	f.env["SOHO_BRIEF_LINT"], f.env["SOHO_METRICS"] = "warn", "off"
	headInit(t, f.env, f.cwd)
	reopenDispatchWrite(t, filepath.Join(f.cwd, "a.go"), "base\n")
	headGit(t, f.env, f.cwd, "add", "a.go")
	headGit(t, f.env, f.cwd, "commit", "-m", "fixture")
	brief := filepath.Join(f.root, "brief.md")
	send := func(owned string) string {
		t.Helper()
		reopenDispatchWrite(t, brief, "Worktree: "+f.cwd+"\n# Goal\nWork.\n# Owned files\n"+owned+"\n")
		code, out, stderr := f.run(t, "dispatch", "worker", brief, "--no-wait")
		if code != 0 {
			t.Fatalf("dispatch = %d %s %s", code, out, stderr)
		}
		report, _ := dispatchOutputField(t, out, "report")
		reopenDispatchWrite(t, report, "## Files changed\nNone.\n")
		composed, _ := dispatchOutputField(t, out, "composed_prompt")
		return composed
	}
	record := func(composed string) any {
		return headSidecar(t, dispatch.DispatchSidecar(composed))["git_previous_owned"]
	}
	send("- a.go")
	first := send(soh991Inherit + "- b.go")
	code, out, stderr := f.run(t, "reopen", "worker", "--kind", "claude", "--redispatch")
	if code != 0 || strings.Contains(stderr, "no previous task") {
		t.Fatalf("reopen = %d %s %s", code, out, stderr)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	composed, _ := dispatchOutputField(t, lines[len(lines)-1], "composed_prompt")
	raw, err := os.ReadFile(composed)
	if err != nil {
		t.Fatal(err)
	}
	if got := soh961Block(string(raw)); strings.Join(got, "|") != "b.go|a.go" {
		t.Fatalf("block = %q", got)
	}
	if got, want := record(composed), record(first); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(got, []any{"a.go"}) {
		t.Fatalf("record = %v, first send = %v", got, want)
	}
}

// Release closes the task, so the worker that comes back has no previous one.
func TestSoh991ReleaseEndsTheList(t *testing.T) {
	f := newAdoptFixture(t)
	f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
	f.env["SOHO_BRIEF_LINT"] = "warn"
	headInit(t, f.env, f.root)
	headGit(t, f.env, f.root, "commit", "--allow-empty", "-m", "fixture")
	reopenDispatchWrite(t, f.brief, "Worktree: "+f.root+"\n# Goal\nWork.\n# Owned files\n- a.go\n")
	code, out, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
	if code != 0 {
		t.Fatalf("dispatch = %d %s %s", code, out, stderr)
	}
	report, _ := dispatchOutputField(t, out, "report")
	reopenDispatchWrite(t, report, "## Files changed\nNone.\n")
	f.release(t)
	reopenDispatchWrite(t, f.brief, "Worktree: "+f.root+"\n# Goal\nWork.\n# Owned files\n"+soh991Inherit+"- b.go\n")
	code, out, stderr = runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
	composed, _ := dispatchOutputField(t, out, "composed_prompt")
	raw, err := os.ReadFile(composed)
	if err != nil {
		t.Fatal(err)
	}
	if got := soh961Block(string(raw)); code != 0 || strings.Join(got, "|") != "b.go" || !strings.Contains(stderr, "no previous task") {
		t.Fatalf("code=%d block=%q stderr=%s", code, got, stderr)
	}
}

// SOH-992: the warning once, stdout and the exit code as without the cap.
func TestSoh991DispatchWarnsAboutTheModelCap(t *testing.T) {
	const want = "soho: warning: dispatch: model 'gpt-5' already has 1 live workers (model_cap 1)\n"
	for _, tc := range []struct {
		name, limit, model string
		warns              int
	}{{"over the cap", "1", "gpt-5", 1}, {"the only worker on the model", "1", "gpt-6", 0}, {"off", "off", "gpt-5", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.env["SOHO_MODEL_CAP"] = tc.limit
			f.release(t)
			f.writeRoster(t, strings.Replace(adoptRow("other", "t8", "implementer", f.root), "gpt-5", tc.model, 1))
			code, out, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
			if code != 0 || strings.Count(stderr, want) != tc.warns || strings.Count(stderr, "model_cap") != tc.warns || strings.Contains(out, "model_cap") {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			if core.RosterLine(f.sd, "worker") != f.row || len(hcSends(f.hcCalls(t))) != 1 {
				t.Fatalf("the worker did not get the task: %q", core.RosterRows(f.sd))
			}
		})
	}
}

func TestSoh991ReopenWarnsAboutTheModelCap(t *testing.T) {
	for _, tc := range []struct {
		name, limit string
		args        []string
		code        int
		want        string // the one line that names the cap
	}{
		{"the new worker", "1", nil, 0, "soho: warning: spawn: model 'claude-opus-5-5' already has 1 live workers (model_cap 1)"},
		{"stopped before the new worker", "1", []string{"--kind", "omp"}, 2, "soho: warning: reopen: model 'claude-opus-5-5' already has 1 live workers (model_cap 1)"},
		{"off", "off", nil, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			f.env["SOHO_MODEL_CAP"] = tc.limit
			row := func(name, pane string) string {
				return strings.Join([]string{name, pane, "claude", "implementer", "anthropic", "1", f.cwd, "now", "claude-opus-5-5", "ask", "implementer", "build", "", "", "high", "none"}, "\t") + "\n"
			}
			reopenDispatchWrite(t, filepath.Join(f.sd, "agents.tsv"), row("worker", "t7")+row("other", "t8"))
			addHcRules(t, f.bin, []fakecli.Rule{
				{Argv: []string{"get", "other", "--json"}, Stdout: `{"address":"t8","name":"other","state":"live","turn":1,"reported":true,"status":{"state":"idle"}}`},
				{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + adoptTerminal("t7", "worker", "t1", "idle", "claude-code") + `]}`},
			})
			if code, _, stderr := f.run(t, "release", "worker"); code != 0 {
				t.Fatalf("release: %d %s", code, stderr)
			}
			code, out, stderr := runCommandOutput(t, append([]string{"reopen", "worker"}, tc.args...), f.env)
			lines := []string{}
			for _, line := range strings.Split(stderr, "\n") {
				if strings.Contains(line, "model_cap") {
					lines = append(lines, line)
				}
			}
			if code != tc.code || strings.Join(lines, "\n") != tc.want || strings.Contains(out, "model_cap") {
				t.Fatalf("code=%d out=%q cap lines=%q\n%s", code, out, lines, stderr)
			}
			if core.RosterLine(f.sd, "worker") == "" {
				t.Fatal("the worker is not in the team")
			}
		})
	}
}
