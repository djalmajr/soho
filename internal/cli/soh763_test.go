package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-763: the collection step of gc through the real legacy backend when
// the machine-wide pane listing fails. The existing failed-listing tests
// install gcCollectListingHook and bypass ListPanes, so mutant M4 (ignore
// panesRep.Err/panesRep.Valid in gcCollectListingFor) survived them. These
// cases run the legacy backend with a fake herdr whose `pane list` fails
// (non-zero exit) or prints invalid output, and assert the registered
// worktree and .tmp candidate stay kept with "could not check the live
// terminals" under gc and gc --yes, with nothing removed. The fake also
// answers `agent list` with no terminals: that is the trigger M4 would
// miss — a failed pane list ignored leaves the candidates evaluated on an
// empty, but valid, listing instead of kept.

// soh763PaneListCalls counts the fake herdr's machine-wide pane list calls
// (argv ["pane" "list"]), the read gcCollectListingFor issues through the
// real legacy backend.
func soh763PaneListCalls(t *testing.T, f *copiesFixture) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.env.Get("SOHO_FAKECLI_CONFIG"), "herdr.calls.jsonl"))
	if err != nil {
		t.Fatalf("read the fake herdr call log: %v", err)
	}
	n := 0
	for _, c := range calls {
		if len(c.Argv) == 2 && c.Argv[0] == "pane" && c.Argv[1] == "list" {
			n++
		}
	}
	return n
}

func TestSoh763LegacyFailedPaneListKeepsCandidates(t *testing.T) {
	agentListOK := fakecli.Rule{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`}
	cases := []struct {
		name  string
		rules []fakecli.Rule
	}{
		{
			"pane list fails",
			[]fakecli.Rule{
				{Argv: []string{"pane", "list"}, Code: 1, Stderr: "herdr: pane list failed\n"},
				agentListOK,
			},
		},
		{
			"pane list prints invalid output",
			[]fakecli.Rule{
				{Argv: []string{"pane", "list"}, Stdout: `{"result":{"unexpected":true}}`},
				agentListOK,
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newCopiesFixture(t, c.rules)
			f.stateDir(t)
			gcCollectOriginMain(t, f)
			wt := gcCollectAddWorktree(t, f, "legacy-list-fail-wt", "")
			task := filepath.Join(f.repo, ".tmp", "legacy-list-fail-task")
			if err := os.MkdirAll(task, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: task, Owner: "-", Pane: "t-gone", Created: "2026-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}

			wantWt := "gc: collect: kept worktree " + wt + " (could not check the live terminals)\n"
			wantTask := "gc: collect: kept tmp " + task + " (could not check the live terminals)\n"
			for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
				code, out, errOut := f.run(t, f.env, args...)
				if code != 0 {
					t.Fatalf("args=%v code=%d out=%q err=%q; want gc to succeed on a failed listing", args, code, out, errOut)
				}
				if !strings.Contains(out, wantWt) || !strings.Contains(out, wantTask) {
					t.Fatalf("args=%v out=%q err=%q; want both candidates kept with the failed-listing reason", args, out, errOut)
				}
				for _, path := range []string{wt, task} {
					if _, err := os.Lstat(path); err != nil {
						t.Fatalf("args=%v: %s was removed on a failed pane listing: %v", args, path, err)
					}
				}
				if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 || rows[0].Path != wt {
					t.Fatalf("args=%v worktree rows=%#v; want the line kept", args, rows)
				}
				if rows := gcCollectTmpRows(t, f); len(rows) != 1 || rows[0].Path != task {
					t.Fatalf("args=%v tmp rows=%#v; want the line kept", args, rows)
				}
			}
			// The failure came from the real legacy backend: the fake herdr
			// logged the machine-wide pane list gcCollectListingFor reads.
			if n := soh763PaneListCalls(t, f); n == 0 {
				t.Fatal("the fake herdr logged no pane list call; want the real legacy backend listing")
			}
		})
	}
}
