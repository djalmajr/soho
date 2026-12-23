package gittree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
)

// staleFixture is one real Git repository with a committed base and a bound
// edit-role sidecar, audited through the function that wait calls.
type staleFixture struct{ *baselineFixture }

func newStaleFixture(t *testing.T, base map[string]string) *staleFixture {
	t.Helper()
	f := newBaselineFixture(t)
	for name, content := range base {
		f.repo.write(t, name, content)
	}
	f.repo.run(t, "add", "-A")
	f.repo.run(t, "commit", "-q", "-m", "stale base")
	f.head = f.repo.run(t, "rev-parse", "HEAD")
	return &staleFixture{f}
}

func (f *staleFixture) change(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		f.repo.write(t, name, content)
	}
}

func (f *staleFixture) audit(t *testing.T, report string) StaleValues {
	t.Helper()
	got, ok := AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, report, (&auditMatcher{}).match)
	if !ok {
		t.Fatal("audit unavailable")
	}
	if got.Total < len(got.Hits) {
		t.Fatalf("total %d below %d hits", got.Total, len(got.Hits))
	}
	return got
}

// staleKeys renders hits as "source path:line".
func staleKeys(got StaleValues) []string {
	out := []string{}
	for _, hit := range got.Hits {
		out = append(out, fmt.Sprintf("%s %s:%d", hit.Source, hit.Path, hit.Line))
	}
	return out
}

type staleCase struct {
	name   string
	base   map[string]string
	change map[string]string
	report string
	want   []string
}

func runStaleCases(t *testing.T, cases []staleCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStaleFixture(t, tc.base)
			f.auditBound(t, auditMarker)
			f.change(t, tc.change)
			if tc.want == nil {
				tc.want = []string{}
			}
			if got := staleKeys(f.audit(t, tc.report)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hits:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

const (
	staleFlow     = ".github/workflows/check.yml"
	staleOldLimit = "$timeout = if ($IsWindows) { '60m' } else { '30m' }"
	staleNewLimit = "$timeout = if ($IsWindows) { '90m' } else { '30m' }"
	staleGoOld    = "package a\n\nconst msg = \"the worker stopped before its report\"\n"
	staleGoNew    = "package a\n\nconst msg = \"the worker ended with no report\"\n"
	staleOldText  = "the worker stopped before its report"
)

func TestStaleValuesLine(t *testing.T) {
	runStaleCases(t, []staleCase{
		{
			name: "workflow line pinned by an unchanged Go test",
			base: map[string]string{
				staleFlow:              "jobs:\n          " + staleOldLimit + "\n",
				"cmd/contract_test.go": "package cmd\n\nvar native = \"          " + staleOldLimit + "\\n\"\n",
			},
			change: map[string]string{staleFlow: "jobs:\n          " + staleNewLimit + "\n"},
			want:   []string{"line cmd/contract_test.go:3"},
		},
		{
			name: "double quotes of the line are escaped in the Go string",
			base: map[string]string{
				staleFlow:              "    if: github.event_name == \"pull_request\"\n",
				"cmd/contract_test.go": "package cmd\n\nvar want = \"    if: github.event_name == \\\"pull_request\\\"\"\n",
			},
			change: map[string]string{staleFlow: "    if: github.event_name == \"push\"\n"},
			want:   []string{"line cmd/contract_test.go:3"},
		},
		{
			name:   "the same code line in another file is an idiom",
			base:   map[string]string{"a.go": "package a\n\nfor _, row := range readAllTheRows() {\n", "b.go": "package a\n\nfor _, row := range readAllTheRows() {\n"},
			change: map[string]string{"a.go": "package a\n"},
		},
		{
			name:   "code line quoted in the same language counts",
			base:   map[string]string{"a.go": "package a\n\nfor _, row := range readAllTheRows() {\n", "b_test.go": "package a\n\nvar w = \"for _, row := range readAllTheRows() {\"\n"},
			change: map[string]string{"a.go": "package a\n"},
			want:   []string{"line b_test.go:3"},
		},
		{
			name:   "CRLF",
			base:   map[string]string{"conf.yml": "limit_for_the_build: sixty\r\nkeep: 1\r\n", "docs.yml": "  limit_for_the_build: sixty\r\n"},
			change: map[string]string{"conf.yml": "limit_for_the_build: ninety\r\nkeep: 1\r\n"},
			want:   []string{"line docs.yml:1"},
		},
		{
			name:   "a value that starts with a dash and has pattern characters",
			base:   map[string]string{"conf.yml": "- --run=^Test(A|B).*$ --verbose [x]\n", "docs.md": "Use `- --run=^Test(A|B).*$ --verbose [x]` here\n", "near.md": "- --run=^TestAB --verbose x\n"},
			change: map[string]string{"conf.yml": "- none\n"},
			want:   []string{"line docs.md:1"},
		},
		{
			name:   "a very long line is not searched",
			base:   map[string]string{"conf.yml": "k: " + strings.Repeat("long text ", 200) + "\n", "docs.md": "k: " + strings.Repeat("long text ", 200) + "\n"},
			change: map[string]string{"conf.yml": "k: 1\n"},
		},
		{
			name:   "short, license and import lines are not specific",
			base:   map[string]string{"conf.yml": "retries: 7\n# Copyright 2020 The Example Authors\n", "a.go": "package a\n\nimport \"example.org/some/long/package\"\n", "docs.md": "retries: 7\n# Copyright 2020 The Example Authors\nimport \"example.org/some/long/package\"\n"},
			change: map[string]string{"conf.yml": "x: 1\n", "a.go": "package a\n"},
		},
	})
}

func TestStaleValuesString(t *testing.T) {
	runStaleCases(t, []staleCase{
		{
			name: "changed message in a document and a test",
			base: map[string]string{
				"a.go":          staleGoOld,
				"docs/guide.md": "# Guide\n\nIt prints: " + staleOldText + ".\n",
				"b_test.go":     "package a\n\nvar want = \"soho: " + staleOldText + "\"\n",
			},
			change: map[string]string{"a.go": staleGoNew},
			want:   []string{"string b_test.go:3", "string docs/guide.md:3"},
		},
		{
			name: "absence assertions keep the old label",
			base: map[string]string{
				"ui/view.tsx":  "export const v = <Button label=\"Cancel appointment\" />\n",
				"ui/a.spec.ts": "await expect(page.getByText('Cancel appointment')).not.toBeVisible()\n",
				"ui/b.spec.ts": "await expect(page.getByText(\"Cancel appointment\")).toHaveCount(0)\n",
				"ui/c.spec.ts": "expect(queryByText(`Cancel appointment`)).toBeNull()\n",
			},
			change: map[string]string{"ui/view.tsx": "export const v = <Button label=\"Cancel visit\" />\n"},
			want: []string{
				"string ui/a.spec.ts:1",
				"string ui/b.spec.ts:1",
				"string ui/c.spec.ts:1",
			},
		},
		{
			name: "single, double and back quotes",
			base: map[string]string{
				"a.ts":    "one('first removed message here')\ntwo(\"second removed message here\")\nthree(`third removed message here`)\n",
				"docs.md": "first removed message here\nsecond removed message here\nthird removed message here\n",
			},
			change: map[string]string{"a.ts": "none()\n"},
			want: []string{
				"string docs.md:1",
				"string docs.md:2",
				"string docs.md:3",
			},
		},
		{
			name:   "escaped quotes",
			base:   map[string]string{"a.ts": "say(\"the file \\\"main\\\" is not there\")\n", "docs.md": "It says: the file \"main\" is not there\n"},
			change: map[string]string{"a.ts": "say()\n"},
			want:   []string{"string docs.md:1"},
		},
		{
			name:   "template string: the text around the placeholder",
			base:   map[string]string{"a.ts": "say(`${n} appointments were cancelled by ${who}`)\n", "a.spec.ts": "see('3 appointments were cancelled by Ana')\n"},
			change: map[string]string{"a.ts": "say()\n"},
			want:   []string{"string a.spec.ts:1"},
		},
		{
			name:   "a string over two lines",
			base:   map[string]string{"a.ts": "say(`the first half of the text\n  the second half of the text`)\n", "docs.md": "x the first half of the text\nx the second half of the text y\n"},
			change: map[string]string{"a.ts": "say()\n"},
			want:   []string{"string docs.md:1", "string docs.md:2"},
		},
		{
			name:   "non-ASCII text",
			base:   map[string]string{"a.ts": "say('Não foi possível concluir a ação')\n", "docs.md": "Aviso: Não foi possível concluir a ação.\n"},
			change: map[string]string{"a.ts": "say('Falhou')\n"},
			want:   []string{"string docs.md:1"},
		},
		{
			name:   "a short phrase inside other code text is a coincidence",
			base:   map[string]string{"a.go": "package a\n\nvar e = \"must be a string\"\n", "b.go": "package a\n\n// every entry must be a string here\n"},
			change: map[string]string{"a.go": "package a\n"},
		},
		{
			name:   "a longer word is another value",
			base:   map[string]string{"a.ts": "id('appointment-cancel-button')\n", "docs.md": "appointment-cancel-buttons\nxappointment-cancel-button\n"},
			change: map[string]string{"a.ts": "id('x')\n"},
		},
	})
}

func TestStaleValuesDeclared(t *testing.T) {
	base := map[string]string{
		"store/schema.go":      "package store\n\nconst schema = 116\n",
		"store/schema_test.go": "package store\n\nvar pin = 116\nvar other = 1160\n",
	}
	change := map[string]string{"store/schema.go": "package store\n\nconst schema = 117\n"}
	runStaleCases(t, []staleCase{
		{name: "declared number finds the second pin", base: base, change: change, report: "## Changed values\n\n- `116` → `117`\n", want: []string{"declared store/schema_test.go:3"}},
		{name: "undeclared number gives nothing", base: map[string]string{
			"store/schema.go": base["store/schema.go"], "store/schema_test.go": base["store/schema_test.go"], "docs.md": "The schema is 116.\n",
		}, change: change, report: "# Report\n\nThe schema went from 116 to 117.\n"},
		{
			name:   "a declared value in many files still counts",
			base:   map[string]string{"a.txt": "old-id\n", "b.txt": "old-id\n", "c.txt": "old-id\n", "d.txt": "old-id\n", "e.txt": "old-id\n"},
			change: map[string]string{"a.txt": "x\n"},
			report: "## Changed values\n\n- removed `old-id`\n",
			want:   []string{"declared b.txt:1", "declared c.txt:1", "declared d.txt:1", "declared e.txt:1"},
		},
	})
}

func TestStaleValuesQuiet(t *testing.T) {
	text := "It prints: " + staleOldText + ".\n"
	runStaleCases(t, []staleCase{
		{
			name:   "moved to another changed file",
			base:   map[string]string{"a.go": staleGoOld, "b.go": "package a\n", "docs.md": text},
			change: map[string]string{"a.go": staleGoNew, "b.go": staleGoOld},
		},
		{
			name:   "moved to a new untracked file",
			base:   map[string]string{"a.go": staleGoOld, "docs.md": text},
			change: map[string]string{"a.go": staleGoNew, "new.go": staleGoOld},
		},
		{
			name:   "still inside a longer added line",
			base:   map[string]string{"a.go": staleGoOld, "docs.md": text},
			change: map[string]string{"a.go": "package a\n\nconst msg = \"soho: " + staleOldText + " (again)\"\n"},
		},
		{
			name:   "in many files",
			base:   map[string]string{"a.go": staleGoOld, "1.md": text, "2.md": text, "3.md": text, "4.md": text},
			change: map[string]string{"a.go": staleGoNew},
		},
		{
			name:   "in three files, control",
			base:   map[string]string{"a.go": staleGoOld, "1.md": text, "2.md": text, "3.md": text},
			change: map[string]string{"a.go": staleGoNew},
			want:   []string{"string 1.md:1", "string 2.md:1", "string 3.md:1"},
		},
		{
			name:   "the changed file itself",
			base:   map[string]string{"a.go": staleGoOld + "\n// " + text},
			change: map[string]string{"a.go": staleGoNew + "\n// " + text},
		},
		{
			name:   "a test drops a text that the product still has",
			base:   map[string]string{"a_test.go": staleGoOld, "a.go": "package a\n\nconst msg = \"" + staleOldText + "\"\n"},
			change: map[string]string{"a_test.go": staleGoNew},
		},
		{
			name:   "a second copy in another test, control",
			base:   map[string]string{"a_test.go": staleGoOld, "b_test.go": "package a\n\nvar w = f(\"" + staleOldText + "\")\n"},
			change: map[string]string{"a_test.go": staleGoNew},
			want:   []string{"string b_test.go:3"},
		},
	})
}

func TestStaleValuesAnswered(t *testing.T) {
	base := map[string]string{
		"a.go": staleGoOld,
		"1.md": staleOldText + "\nkeep\n" + staleOldText + "\n",
		"2.md": staleOldText + "\n",
	}
	change := map[string]string{"a.go": staleGoNew}
	first, third, second := "string 1.md:1", "string 1.md:3", "string 2.md:1"
	runStaleCases(t, []staleCase{
		{name: "blocked by scope answers its file", base: base, change: change, report: "- [partial] docs blocked-by-scope: 1.md:1 — update the text\n", want: []string{second}},
		{name: "a line in Sweep answers only that line", base: base, change: change, report: "## Sweep\n\n- `1.md:1`: quotes the old release\n", want: []string{third, second}},
		{name: "a file in Changed values with a reason", base: base, change: change, report: "## Changed values\n\n- `" + staleOldText + "` → `x`: `2.md` is a record of the past\n",
			want: []string{"declared 1.md:1", "declared 1.md:3"}},
		{name: "a mention without a reason", base: base, change: change, report: "## Sweep\n\n- `1.md`\n- `2.md:1`\n", want: []string{first, third, second}},
		{name: "a mention in another section", base: base, change: change, report: "## Files changed\n\n- `1.md` keeps the old text\n- `2.md` keeps the old text\n", want: []string{first, third, second}},
		{name: "another file with a longer name", base: base, change: change, report: "## Sweep\n\n- `docs/2.md` keeps the old text\n", want: []string{first, third, second}},
	})
}

func TestStaleValuesRemovedFile(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"dir/a b.ts": "say('" + staleOldText + "')\n", "docs.md": staleOldText + "\n"})
	f.auditBound(t, auditMarker)
	if err := os.Remove(filepath.Join(f.tree, "dir", "a b.ts")); err != nil {
		t.Fatal(err)
	}
	want := []string{"string docs.md:1"}
	if got := staleKeys(f.audit(t, "")); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %q, want %q", got, want)
	}
}

// Only regular tracked text files are searched: not a binary file, a symlink,
// a submodule or an untracked file that was there at dispatch.
func TestStaleValuesFileKinds(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "blob.bin": "\x00\x01" + staleOldText + "\n", "docs.md": staleOldText + "\n"})
	sub := filepath.Join(f.tree, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	f.repo.gitIn(t, sub, "init", "-q")
	f.repo.writeIn(t, sub, "in.md", staleOldText+"\n")
	f.repo.gitIn(t, sub, "add", "-A")
	f.repo.gitIn(t, sub, "commit", "-q", "-m", "sub")
	if runtime.GOOS != "windows" {
		if err := os.Symlink("docs.md", filepath.Join(f.tree, "link.md")); err != nil {
			t.Fatal(err)
		}
	}
	f.repo.run(t, "add", "-A")
	f.repo.run(t, "commit", "-q", "-m", "kinds")
	f.repo.run(t, "config", "submodule.recurse", "true")
	f.head = f.repo.run(t, "rev-parse", "HEAD")
	f.repo.write(t, "before.txt", staleOldText+"\n")
	f.auditBound(t, auditMarker)
	f.change(t, map[string]string{"a.go": staleGoNew})
	want := []string{"string docs.md:1"}
	if got := staleKeys(f.audit(t, "")); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %q, want %q", got, want)
	}
}

// The report lives in a state directory that this project does not ignore; the
// old text it quotes is not an added line.
func TestStaleValuesStateDirInsideTheTree(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "docs.md": staleOldText + "\n"})
	f.sidecar = filepath.Join(f.tree, "state", "briefs", "worker.dispatch.json")
	f.auditBound(t, auditMarker)
	f.change(t, map[string]string{"a.go": staleGoNew, "state/reports/worker.md": "the old text was `" + staleOldText + "`\n"})
	if got := staleKeys(f.audit(t, "")); len(got) != 1 {
		t.Fatalf("hits = %q, want the one in docs.md", got)
	}
}

func TestStaleValuesCaps(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"a.go": "package a\n", "docs.md": strings.Repeat("old-id\n", 130)})
	f.auditBound(t, auditMarker)
	got := f.audit(t, "## Changed values\n\n- removed `old-id`\n")
	if len(got.Hits) != 100 || got.Total != 130 {
		t.Fatalf("hits = %d total = %d, want 100 of 130", len(got.Hits), got.Total)
	}
}

// A value whose matches fill the capture bound must not hide the others.
func TestStaleValuesHugeOutput(t *testing.T) {
	common := "the common text of this fixture"
	f := newStaleFixture(t, map[string]string{
		"a.ts":    "say('" + common + "')\nsay('" + staleOldText + "')\n",
		"big.txt": strings.Repeat(common+strings.Repeat(" filler", 280)+"\n", 600),
		"docs.md": staleOldText + "\n",
	})
	f.auditBound(t, auditMarker)
	f.change(t, map[string]string{"a.ts": "none()\n"})
	want := []string{"string docs.md:1"}
	if got := staleKeys(f.audit(t, "")); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %q, want %q", got, want)
	}
}

// Every missing proof is silent; the control with the full proof is not.
func TestStaleValuesUnavailable(t *testing.T) {
	setup := func(t *testing.T) *staleFixture {
		f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "docs.md": staleOldText + "\n"})
		f.auditBound(t, auditMarker)
		f.change(t, map[string]string{"a.go": staleGoNew})
		return f
	}
	yes := (&auditMatcher{}).match
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *staleFixture) (StaleValues, bool)
		ok   bool
	}{
		{"control", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", yes)
		}, true},
		{"no matcher", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", nil)
		}, false},
		{"origin moved during the audit", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", (&auditMatcher{results: []bool{true, false}}).match)
		}, false},
		{"budget ended", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			return AuditStaleValues(expired, f.repo.env, f.sidecar, f.tree, "", yes)
		}, false},
		{"no origin", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			o := f.fields()
			o.Set("git_snapshot", baselineSnapshot(t, f.repo.env, f.tree))
			f.write(t, o)
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", yes)
		}, false},
		{"read-only role", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			o := f.fields()
			o.Set("role", "reviewer")
			o.Set("git_snapshot", jsonjs.O())
			BindGuardSnapshotOrigin(o, auditMarker)
			f.write(t, o)
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", yes)
		}, false},
		{"another commit", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			f.repo.run(t, "commit", "-q", "-am", "task commit")
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", yes)
		}, false},
		{"a cut diff", func(t *testing.T, f *staleFixture) (StaleValues, bool) {
			f.change(t, map[string]string{"README.md": strings.Repeat("a long added line of text\n", 60000)})
			return AuditStaleValues(context.Background(), f.repo.env, f.sidecar, f.tree, "", yes)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.run(t, setup(t))
			if got.TimedOut != (tc.name == "budget ended") {
				t.Fatalf("TimedOut = %v", got.TimedOut)
			}
			if ok != tc.ok || ok != (got.Total == 1) || !ok && got.Hits != nil {
				t.Fatalf("got %+v ok=%v, want ok=%v", got, ok, tc.ok)
			}
		})
	}
}

// Lines removed from a path that was already dirty at dispatch are not the
// task's.
func TestStaleValuesDirtyAtDispatch(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "docs.md": staleOldText + "\n"})
	f.change(t, map[string]string{"a.go": staleGoNew})
	f.auditBound(t, auditMarker)
	if got := f.audit(t, ""); got.Total != 0 {
		t.Fatalf("hits = %q, want none", staleKeys(got))
	}
}

// Every kind of skipped file, each as the only other copy, against the control
// with an ordinary name.
func TestStaleValuesSkippedFiles(t *testing.T) {
	text := "It prints: " + staleOldText + ".\n"
	for name, want := range map[string]bool{
		"docs.md": true, "ui/history.go": true, "ui/notice.ts": true, "changes.yml": true, "license.py": true, "ui/copying.css": true,
		"CHANGELOG.md": false, "CHANGELOG": false, "history.txt": false, "CHANGES.rst": false, "NOTICE": false, "LICENSE.md": false, "COPYING": false,
		"vendor/x/a.txt": false, "node_modules/x/a.txt": false, "third_party/a.txt": false, "x/testdata/old.txt": false,
		"fixtures/a.txt": false, "__snapshots__/a.txt": false, "golden/a.txt": false, "dist/a.txt": false, "generated/a.txt": false,
		"yarn.lock": false, "package-lock.json": false, "pnpm-lock.yaml": false, "a.snap": false, "a.golden": false,
		"app.min.txt": false, "api.gen.txt": false, "api.generated.txt": false, "a.pb.go": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := text
			if strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".py") || strings.HasSuffix(name, ".css") {
				body = "say(\"" + staleOldText + "\")\n"
			}
			f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, name: body})
			f.auditBound(t, auditMarker)
			f.change(t, map[string]string{"a.go": staleGoNew})
			if got := f.audit(t, ""); (got.Total == 1) != want || got.Total > 1 {
				t.Fatalf("hits = %q, want a hit: %v", staleKeys(got), want)
			}
		})
	}
	for name, mark := range map[string]string{
		"go mark": "// Code generated by x. DO NOT EDIT.\n", "at mark": "# @generated\n", "by hand": "# Do not edit by hand\n",
	} {
		t.Run("generated "+name, func(t *testing.T) {
			t.Parallel()
			f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "only.txt": mark + text})
			f.auditBound(t, auditMarker)
			f.change(t, map[string]string{"a.go": staleGoNew})
			if got := f.audit(t, ""); got.Total != 0 {
				t.Fatalf("hits = %q, want none", staleKeys(got))
			}
		})
	}
}

// Files that do not count leave before the rules about the value.
func TestStaleValuesSkippedBeforeCommon(t *testing.T) {
	text := "It prints: " + staleOldText + ".\n"
	gen := "// Code generated by x. DO NOT EDIT.\n" + text
	test := map[string]string{"a_test.go": staleGoOld, "b_test.go": "package a\n\nvar w = f(\"" + staleOldText + "\")\n"}
	with := func(extra string, body string) map[string]string {
		return map[string]string{"a_test.go": test["a_test.go"], "b_test.go": test["b_test.go"], extra: body}
	}
	want := []string{"string b_test.go:3"}
	runStaleCases(t, []staleCase{
		{
			name:   "skipped files do not make a value common",
			base:   map[string]string{"a.go": staleGoOld, "docs.md": text, "CHANGELOG.md": text, "x/testdata/1.txt": text, "x/testdata/2.txt": text, "g.txt": gen},
			change: map[string]string{"a.go": staleGoNew},
			want:   []string{"string docs.md:1"},
		},
		{name: "a changelog is not the product", base: with("CHANGELOG.md", text), change: map[string]string{"a_test.go": staleGoNew}, want: want},
		{name: "a generated file is not the product", base: with("gen.go", gen), change: map[string]string{"a_test.go": staleGoNew}, want: want},
		{
			name:   "a test and the product both lose the value",
			base:   map[string]string{"a_test.go": staleGoOld, "b.go": staleGoOld, "docs.md": text},
			change: map[string]string{"a_test.go": staleGoNew, "b.go": staleGoNew},
			want:   []string{"string docs.md:1"},
		},
	})
}

// An answer on a declared line holds for every form of the hit it names.
func TestStaleValuesDeclaredAnswer(t *testing.T) {
	base := map[string]string{staleFlow: staleOldLimit + "\n", "docs/old.md": "The release ran:\n" + staleOldLimit + "\n"}
	change := map[string]string{staleFlow: staleNewLimit + "\n"}
	line := "line docs/old.md:2"
	runStaleCases(t, []staleCase{
		{name: "the declared value is inside the derived one", base: base, change: change, report: "## Changed values\n\n- `60m` → `90m`: `docs/old.md:2` describes the old release\n"},
		{name: "F2.1 the second value of the line", base: base, change: change, report: "## Changed values\n\n- `17` → `18`, `60m` → `90m`: `docs/old.md:2` describes the old release\n"},
		{name: "a part of a word", base: base, change: change, report: "## Changed values\n\n- `60` → `90`: `docs/old.md:2` describes the old release\n", want: []string{line}},
		{name: "an unrelated value", base: base, change: change, report: "## Changed values\n\n- `17` → `18`: `docs/old.md:2` describes the old release\n", want: []string{line}},
		{name: "another line", base: base, change: change, report: "## Changed values\n\n- `60m` → `90m`: `docs/old.md:1` describes the old release\n", want: []string{"declared docs/old.md:2"}},
	})
}

func TestStaleValuesAnswerPaths(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "docs/a.md": staleOldText + "\n"})
	f.auditBound(t, auditMarker)
	f.change(t, map[string]string{"a.go": staleGoNew})
	for path, want := range map[string]int{
		"docs/a.md:1": 0, "./docs/a.md:1": 0, filepath.Join(f.tree, "docs", "a.md") + ":1": 0,
		"../docs/a.md:1": 1, "/other/docs/a.md:1": 1, "x/./docs/a.md:1": 1,
	} {
		if got := f.audit(t, "## Sweep\n\n- `"+path+"`: describes the old release\n"); got.Total != want {
			t.Errorf("answer for %s: %d hits, want %d", path, got.Total, want)
		}
		if got := f.audit(t, "## Sweep\n\n- "+path+"\n"); got.Total != 1 {
			t.Errorf("answer for %s without a reason: %d hits, want 1", path, got.Total)
		}
	}
}

func TestStaleValuesCandidateCap(t *testing.T) {
	var lines strings.Builder
	for i := range 450 {
		fmt.Fprintf(&lines, "removed_setting_number_%d: enabled\n", i)
	}
	runStaleCases(t, []staleCase{{
		name:   "many removed lines leave room for a string",
		base:   map[string]string{"a.yml": lines.String(), "z.go": staleGoOld, "docs.md": staleOldText + "\nremoved_setting_number_7: enabled\n"},
		change: map[string]string{"a.yml": "x: 1\n", "z.go": staleGoNew},
		want:   []string{"line docs.md:2", "string docs.md:1"},
	}})
}

func TestStaleValuesControlCharacters(t *testing.T) {
	for name, mark := range map[string]string{"C0": "\x1b", "DEL": "\x7f", "C1": "\u009b", "override": "\u202e", "isolate": "\u2066", "mark": "\u200f", "line separator": "\u2028"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			value := "the worker " + mark + " stopped early"
			f := newStaleFixture(t, map[string]string{"a.yml": "x: '" + value + "'\n", "docs.md": value + "\n"})
			f.auditBound(t, auditMarker)
			f.change(t, map[string]string{"a.yml": "x: 1\n"})
			if got := f.audit(t, "## Changed values\n\n- removed `"+value+"`\n"); got.Total != 0 {
				t.Fatalf("hits = %q, want none", staleKeys(got))
			}
		})
	}
}

func TestStaleValuesProse(t *testing.T) {
	runStaleCases(t, []staleCase{
		{
			name:   "a code span leaves the prose and the code keeps the name",
			base:   map[string]string{"a.md": "Call `AuditRemovedBehaviorNow` first.\n", "a.go": "package a\n\nfunc AuditRemovedBehaviorNow() {}\n"},
			change: map[string]string{"a.md": "Call it first.\n"},
		},
		{
			name:   "the same span in another document",
			base:   map[string]string{"a.md": "Call `AuditRemovedBehaviorNow` first.\n", "b.md": "See AuditRemovedBehaviorNow.\n"},
			change: map[string]string{"a.md": "Call it first.\n"},
			want:   []string{"string b.md:1"},
		},
		{
			name:   "a name that the code lost too",
			base:   map[string]string{"a.md": "Call `AuditRemovedBehaviorNow` first.\n", "a.go": "package a\n\nvar n = \"AuditRemovedBehaviorNow\"\n", "b.go": "package a\n\nvar m = \"AuditRemovedBehaviorNow\"\n"},
			change: map[string]string{"a.md": "Call it first.\n", "a.go": "package a\n"},
			want:   []string{"string b.go:3"},
		},
		{
			name:   "a paragraph wrapped again",
			base:   map[string]string{"a.md": "> The worker writes its report and\n> then ends its turn at once.\n", "b.md": "> The worker writes its report and\n"},
			change: map[string]string{"a.md": "> The worker writes\n> its report and then ends its\n> turn at once.\n"},
		},
		{
			name:   "a plain paragraph wrapped again",
			base:   map[string]string{"a.md": "The worker writes its report and\nthen ends its turn at once.\n", "b.md": "The worker writes its report and\n"},
			change: map[string]string{"a.md": "The worker writes\nits report and then ends its\nturn at once.\n"},
		},
		{
			name:   "a paragraph with another text",
			base:   map[string]string{"a.md": "The worker writes its report and\nthen ends its turn at once.\n", "b.md": "The worker writes its report and\n"},
			change: map[string]string{"a.md": "The worker sends\nits report and then ends its\nturn at once.\n"},
			want:   []string{"line b.md:1"},
		},
	})
}

func TestStaleValuesAddedWords(t *testing.T) {
	runStaleCases(t, []staleCase{{
		name:   "a longer word is not the old value",
		base:   map[string]string{"a.ts": "id('appointment-cancel')\n", "a.spec.ts": "see('appointment-cancel')\n"},
		change: map[string]string{"a.ts": "id('appointment-cancels')\n"},
		want:   []string{"string a.spec.ts:1"},
	}, {
		name:   "after an escaped line break in the added line",
		base:   map[string]string{"a.go": "package a\n\nvar b = \"# Head\\nthe text of the fixture\\nend\"\n", "docs.md": "the text of the fixture\n"},
		change: map[string]string{"a.go": "package a\n\nvar b = \"# Head\\nthe text of the fixture\\nmore\"\n"},
	}, {
		name:   "after an escaped line break in the unchanged file",
		base:   map[string]string{"a.go": staleGoOld, "b.go": "package a\n\nvar b = \"Head\\n" + staleOldText + "\\n\"\n"},
		change: map[string]string{"a.go": staleGoNew},
		want:   []string{"string b.go:3"},
	}})
}

// A binary or very large new file is skipped alone: the small one after it
// still counts as added, and the rest of the audit goes on.
func TestStaleValuesSkipsOneNewFile(t *testing.T) {
	const second = "the second message of this fixture"
	for name, body := range map[string]string{
		"large": strings.Repeat("a line of a very large file\n", 200000), "binary": "\x00\x01 " + staleOldText + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newStaleFixture(t, map[string]string{"a.ts": "say('" + staleOldText + "')\nsay('" + second + "')\n", "docs.md": staleOldText + "\n" + second + "\n"})
			f.auditBound(t, auditMarker)
			f.change(t, map[string]string{"a.ts": "none()\n", "0-first": body, "1-next.txt": second + "\n"})
			want := []string{"string docs.md:1"}
			if got := staleKeys(f.audit(t, "")); !reflect.DeepEqual(got, want) {
				t.Fatalf("hits = %q, want %q", got, want)
			}
		})
	}
}

// From is the first removed line that held the text, with its number before
// the change, or the report for a declared value.
func TestStaleValuesFrom(t *testing.T) {
	filler := strings.Repeat("x: 1\n", 9)
	for _, tc := range []struct {
		name   string
		base   map[string]string
		change map[string]string
		remove string
		report string
		want   []string
	}{
		{
			name:   "a whole line",
			base:   map[string]string{staleFlow: "a: 1\nb: 2\n" + staleOldLimit + "\n", "docs.md": staleOldLimit + "\n"},
			change: map[string]string{staleFlow: "new: 0\nnew: 1\na: 1\nb: 2\n" + staleNewLimit + "\n"},
			want:   []string{"docs.md:1 <- " + staleFlow + ":3"},
		},
		{
			name:   "a string inside a line",
			base:   map[string]string{"a.go": staleGoOld, "docs.md": staleOldText + "\n"},
			change: map[string]string{"a.go": "package a\n\n// one\n// two\nconst msg = \"\"\n"},
			want:   []string{"docs.md:1 <- a.go:3"},
		},
		{
			name:   "a removed file",
			base:   map[string]string{"dir/a b.ts": "one()\nsay('" + staleOldText + "')\n", "docs.md": staleOldText + "\n"},
			remove: "dir/a b.ts",
			want:   []string{"docs.md:1 <- dir/a b.ts:2"},
		},
		{
			name:   "the third hunk",
			base:   map[string]string{"a.yml": "k: 'an ordinary first text'\n" + filler + "k: 'an ordinary second text'\n" + filler + "k: '" + staleOldText + "'\n", "docs.md": staleOldText + "\n"},
			change: map[string]string{"a.yml": "k: 1\nn: 1\nn: 2\n" + filler + "k: 2\n" + filler + "k: 3\n"},
			want:   []string{"docs.md:1 <- a.yml:21"},
		},
		{
			name:   "removed in two places of a file and in another file",
			base:   map[string]string{"a.yml": "x: 1\nk: '" + staleOldText + "'\n" + filler + "k: '" + staleOldText + "'\n", "b.yml": "k: '" + staleOldText + "'\n", "docs.md": staleOldText + "\n"},
			change: map[string]string{"a.yml": "x: 1\n" + filler, "b.yml": "k: 1\n"},
			want:   []string{"docs.md:1 <- a.yml:2"},
		},
		{
			name:   "first as a string, then as a whole line",
			base:   map[string]string{"a.yml": "k: '" + staleOldText + "'\n" + filler + staleOldText + "\n", "docs.md": staleOldText + "\n"},
			change: map[string]string{"a.yml": filler},
			want:   []string{"docs.md:1 <- a.yml:1"},
		},
		{
			name:   "a declared value",
			base:   map[string]string{"a.go": staleGoOld, "docs.md": staleOldText + "\n"},
			change: map[string]string{"a.go": staleGoNew},
			report: "## Changed values\n\n- removed `" + staleOldText + "`\n",
			want:   []string{"docs.md:1 <- report"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStaleFixture(t, tc.base)
			f.auditBound(t, auditMarker)
			f.change(t, tc.change)
			if tc.remove != "" {
				if err := os.Remove(filepath.Join(f.tree, filepath.FromSlash(tc.remove))); err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			for _, hit := range f.audit(t, tc.report).Hits {
				got = append(got, fmt.Sprintf("%s:%d <- %s", hit.Path, hit.Line, hit.From))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hits = %q, want %q", got, tc.want)
			}
		})
	}
}

// A path is shown as it is, also when it holds the old value: it is the place
// to fix. An answer that copies it silences the hit.
func TestStaleValuesPathIsReal(t *testing.T) {
	const label = "login-form-of-the-app"
	for _, tc := range []struct {
		name, value, path string
		line              int
		derived           bool
	}{
		{name: "declared name of a folder and a file", value: "wait", path: "internal/wait/wait.go", line: 3},
		{name: "declared name inside a word", value: "wait", path: "docs/waiting.md", line: 1},
		{name: "declared test id", value: "login-form", path: "e2e/login-form.spec.ts", line: 1},
		{name: "declared folder", value: "docs", path: "docs/guide.md", line: 1},
		{name: "derived string", value: label, path: "e2e/" + label + ".spec.ts", line: 1, derived: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "parts/" + tc.value + ".yml"
			f := newStaleFixture(t, map[string]string{
				source:  "x: 1\nk: '" + tc.value + "'\n",
				tc.path: strings.Repeat("\n", tc.line-1) + "see('" + tc.value + "')\n",
			})
			f.auditBound(t, auditMarker)
			// F1.1: the origin is a deleted file named after the value.
			if err := os.Remove(filepath.Join(f.tree, filepath.FromSlash(source))); err != nil {
				t.Fatal(err)
			}
			report, want := "## Changed values\n\n- removed `"+tc.value+"`\n", StaleValue{Path: tc.path, Line: tc.line, Source: "declared", From: "report"}
			if tc.derived {
				report, want = "", StaleValue{Path: tc.path, Line: tc.line, Source: "string", From: source + ":2"}
			}
			got := f.audit(t, report)
			if !reflect.DeepEqual(got.Hits, []StaleValue{want}) {
				t.Fatalf("hits = %+v, want %+v", got.Hits, want)
			}
			answer := fmt.Sprintf("\n## Sweep\n\n- `%s:%d` describes the old release\n", got.Hits[0].Path, got.Hits[0].Line)
			if got := f.audit(t, report+answer); got.Total != 0 {
				t.Fatalf("the answer that copies the path left %+v", got.Hits)
			}
		})
	}
}

// The outputs show a control character of a path as an escape; an answer or a
// blocked-by-scope marker that copies that form holds too.
func TestStaleValuesAnswerCopiesTheEscapedPath(t *testing.T) {
	f := newStaleFixture(t, map[string]string{"a.go": staleGoOld, "docs/a\u009bb.md": staleOldText + "\n"})
	f.auditBound(t, auditMarker)
	f.change(t, map[string]string{"a.go": staleGoNew})
	for report, want := range map[string]int{
		"": 1,
		"## Sweep\n\n- `docs/a\\u009bb.md:1` describes the old release\n":       0,
		"## Sweep\n\n- `docs/a\\u009bb.md:2` describes the old release\n":       1,
		"- [partial] blocked-by-scope: docs/a\\u009bb.md:1 — update the text\n": 0,
	} {
		if got := f.audit(t, report); got.Total != want {
			t.Errorf("report %q: %d hits, want %d", report, got.Total, want)
		}
	}
}

// Every import line stays silent; the same path in an ordinary line does not.
func TestStaleValuesImports(t *testing.T) {
	const path = "example.org/some/long/package"
	for _, tc := range []struct {
		name, file, line string
		hit              bool
	}{
		{"Go", "a.go", "import \"" + path + "\"", false},
		{"Go name", "a.go", "import pkg \"" + path + "\"", false},
		{"Go group", "a.go", "\t\"" + path + "\"", false},
		{"Go group name", "a.go", "\tpkg \"" + path + "\"", false},
		{"Go return", "a.go", "\treturn \"" + path + "\"", true},
		{"Go case", "a.go", "\tcase \"" + path + "\":", true},
		{"Go assignment", "a.go", "const p = \"" + path + "\"", true},
		{"JavaScript", "a.ts", "import { long } from '" + path + "'", false},
		{"JavaScript end", "a.ts", "} from '" + path + "'", false},
		{"JavaScript require", "a.js", "const long = require('" + path + "')", false},
		{"JavaScript return", "a.ts", "  return '" + path + "'", true},
		{"JavaScript throw", "a.ts", "  throw '" + path + "'", true},
		{"JavaScript case", "a.ts", "  case '" + path + "':", true},
		{"JavaScript assignment", "a.ts", "const p = '" + path + "'", true},
		{"Python", "a.py", "from some.long.package import example_name  # '" + path + "'", false},
		{"Python return", "a.py", "    return '" + path + "'", true},
		{"Rust", "a.rs", "use some::long::package::example; // \"" + path + "\"", false},
		{"Rust return", "a.rs", "    return \"" + path + "\";", true},
		{"Java", "A.java", "import org.example.some.long.Package; // \"" + path + "\"", false},
		{"Java return", "A.java", "    return \"" + path + "\";", true},
		{"C#", "A.cs", "using Example.Some.LongPackage; // \"" + path + "\"", false},
		{"C# return", "A.cs", "    return \"" + path + "\";", true},
		{"PHP", "a.php", "require_once '" + path + "';", false},
		{"PHP use", "a.php", "use Example\\Some\\LongPackage; // '" + path + "'", false},
		{"PHP return", "a.php", "    return '" + path + "';", true},
		{"Ruby", "a.rb", "require_relative '" + path + "'", false},
		{"Ruby return", "a.rb", "  return '" + path + "'", true},
		{"Lua", "a.lua", "local long = require('" + path + "')", false},
		{"Lua return", "a.lua", "  return '" + path + "'", true},
		{"Dart", "a.dart", "import '" + path + "';", false},
		{"Dart return", "a.dart", "  return '" + path + "';", true},
		{"C", "a.c", "#include \"" + path + "\"", false},
		{"C return", "a.c", "    return \"" + path + "\";", true},
		{"another language", "a.yml", "import '" + path + "'", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStaleFixture(t, map[string]string{tc.file: "x\n" + tc.line + "\n", "docs.md": "See " + strings.TrimSpace(tc.line) + "\nand " + path + "\n"})
			f.auditBound(t, auditMarker)
			f.change(t, map[string]string{tc.file: "x\n"})
			if got := f.audit(t, ""); (got.Total > 0) != tc.hit {
				t.Fatalf("hits = %q, want a hit: %v", staleKeys(got), tc.hit)
			}
		})
	}
}

func TestStaleValuesEscapes(t *testing.T) {
	old := map[string]string{"a.go": staleGoOld}
	change := map[string]string{"a.go": staleGoNew}
	in := func(name, line string) map[string]string {
		return map[string]string{"a.go": old["a.go"], name: line + "\n"}
	}
	runStaleCases(t, []staleCase{
		{name: "tab", base: in("b.ts", `say("x\t`+staleOldText+`")`), change: change, want: []string{"string b.ts:1"}},
		{name: "carriage return", base: in("b.ts", `say("x\r`+staleOldText+`")`), change: change, want: []string{"string b.ts:1"}},
		{name: "an escaped backslash before the letter", base: in("b.ts", `say("x\\n`+staleOldText+`")`), change: change},
		{name: "three backslashes", base: in("b.ts", `say("x\\\n`+staleOldText+`")`), change: change, want: []string{"string b.ts:1"}},
		{name: "another letter", base: in("b.ts", `say("x\d`+staleOldText+`")`), change: change},
		{name: "PowerShell", base: in("b.ps1", "Write-Host \"x`n"+staleOldText+"\""), change: change, want: []string{"string b.ps1:1"}},
		{name: "PowerShell escaped back quote", base: in("b.ps1", "Write-Host \"x``n"+staleOldText+"\""), change: change},
		{name: "PowerShell tab", base: in("b.ps1", "Write-Host \"x`t"+staleOldText+"\""), change: change, want: []string{"string b.ps1:1"}},
		{name: "PowerShell escape character", base: in("b.ps1", "Write-Host \"x`e"+staleOldText+"\""), change: change, want: []string{"string b.ps1:1"}},
		{name: "a code span after a closed string", base: in("b.md", "The \"x\" and `n"+staleOldText+"` text"), change: change},
		{name: "a code span is not an escape", base: in("b.md", "The `n"+staleOldText+"` text"), change: change},
		{
			name:   "a removed PowerShell string",
			base:   map[string]string{"a.ps1": "Write-Host \"x`n" + staleOldText + "`n\"\n", "docs.md": staleOldText + "\n"},
			change: map[string]string{"a.ps1": "exit\n"},
			want:   []string{"string docs.md:1"},
		},
	})
}
