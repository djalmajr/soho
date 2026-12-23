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

// staleKeys renders hits as "source path:line value".
func staleKeys(got StaleValues) []string {
	out := []string{}
	for _, hit := range got.Hits {
		out = append(out, fmt.Sprintf("%s %s:%d %s", hit.Source, hit.Path, hit.Line, hit.Value))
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
			want:   []string{"line cmd/contract_test.go:3 " + staleOldLimit},
		},
		{
			name: "double quotes of the line are escaped in the Go string",
			base: map[string]string{
				staleFlow:              "    if: github.event_name == \"pull_request\"\n",
				"cmd/contract_test.go": "package cmd\n\nvar want = \"    if: github.event_name == \\\"pull_request\\\"\"\n",
			},
			change: map[string]string{staleFlow: "    if: github.event_name == \"push\"\n"},
			want:   []string{`line cmd/contract_test.go:3 if: github.event_name == "pull_request"`},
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
			want:   []string{"line b_test.go:3 for _, row := range readAllTheRows() {"},
		},
		{
			name:   "CRLF",
			base:   map[string]string{"conf.yml": "limit_for_the_build: sixty\r\nkeep: 1\r\n", "docs.yml": "  limit_for_the_build: sixty\r\n"},
			change: map[string]string{"conf.yml": "limit_for_the_build: ninety\r\nkeep: 1\r\n"},
			want:   []string{"line docs.yml:1 limit_for_the_build: sixty"},
		},
		{
			name:   "a value that starts with a dash and has pattern characters",
			base:   map[string]string{"conf.yml": "- --run=^Test(A|B).*$ --verbose [x]\n", "docs.md": "Use `- --run=^Test(A|B).*$ --verbose [x]` here\n", "near.md": "- --run=^TestAB --verbose x\n"},
			change: map[string]string{"conf.yml": "- none\n"},
			want:   []string{"line docs.md:1 - --run=^Test(A|B).*$ --verbose [x]"},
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
			want:   []string{"string b_test.go:3 " + staleOldText, "string docs/guide.md:3 " + staleOldText},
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
				"string ui/a.spec.ts:1 Cancel appointment",
				"string ui/b.spec.ts:1 Cancel appointment",
				"string ui/c.spec.ts:1 Cancel appointment",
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
				"string docs.md:1 first removed message here",
				"string docs.md:2 second removed message here",
				"string docs.md:3 third removed message here",
			},
		},
		{
			name:   "escaped quotes",
			base:   map[string]string{"a.ts": "say(\"the file \\\"main\\\" is not there\")\n", "docs.md": "It says: the file \"main\" is not there\n"},
			change: map[string]string{"a.ts": "say()\n"},
			want:   []string{`string docs.md:1 the file \"main\" is not there`},
		},
		{
			name:   "template string: the text around the placeholder",
			base:   map[string]string{"a.ts": "say(`${n} appointments were cancelled by ${who}`)\n", "a.spec.ts": "see('3 appointments were cancelled by Ana')\n"},
			change: map[string]string{"a.ts": "say()\n"},
			want:   []string{"string a.spec.ts:1 appointments were cancelled by"},
		},
		{
			name:   "a string over two lines",
			base:   map[string]string{"a.ts": "say(`the first half of the text\n  the second half of the text`)\n", "docs.md": "x the first half of the text\nx the second half of the text y\n"},
			change: map[string]string{"a.ts": "say()\n"},
			want:   []string{"string docs.md:1 the first half of the text", "string docs.md:2 the second half of the text"},
		},
		{
			name:   "non-ASCII text",
			base:   map[string]string{"a.ts": "say('Não foi possível concluir a ação')\n", "docs.md": "Aviso: Não foi possível concluir a ação.\n"},
			change: map[string]string{"a.ts": "say('Falhou')\n"},
			want:   []string{"string docs.md:1 Não foi possível concluir a ação"},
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
		{name: "declared number finds the second pin", base: base, change: change, report: "## Changed values\n\n- `116` → `117`\n", want: []string{"declared store/schema_test.go:3 116"}},
		{name: "undeclared number gives nothing", base: map[string]string{
			"store/schema.go": base["store/schema.go"], "store/schema_test.go": base["store/schema_test.go"], "docs.md": "The schema is 116.\n",
		}, change: change, report: "# Report\n\nThe schema went from 116 to 117.\n"},
		{
			name:   "a declared value in many files still counts",
			base:   map[string]string{"a.txt": "old-id\n", "b.txt": "old-id\n", "c.txt": "old-id\n", "d.txt": "old-id\n", "e.txt": "old-id\n"},
			change: map[string]string{"a.txt": "x\n"},
			report: "## Changed values\n\n- removed `old-id`\n",
			want:   []string{"declared b.txt:1 old-id", "declared c.txt:1 old-id", "declared d.txt:1 old-id", "declared e.txt:1 old-id"},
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
			want:   []string{"string 1.md:1 " + staleOldText, "string 2.md:1 " + staleOldText, "string 3.md:1 " + staleOldText},
		},
		{
			name: "files that do not count",
			base: map[string]string{
				"a.go": staleGoOld, "CHANGELOG.md": text, "vendor/x/a.txt": text, "x/testdata/old.txt": text,
				"gen.txt": "// Code generated by x. DO NOT EDIT.\n" + text,
			},
			change: map[string]string{"a.go": staleGoNew},
		},
		{
			name:   "a lock file",
			base:   map[string]string{"a.go": staleGoOld, "yarn.lock": text},
			change: map[string]string{"a.go": staleGoNew},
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
			want:   []string{"string b_test.go:3 " + staleOldText},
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
	first, third, second := "string 1.md:1 "+staleOldText, "string 1.md:3 "+staleOldText, "string 2.md:1 "+staleOldText
	runStaleCases(t, []staleCase{
		{name: "blocked by scope answers its file", base: base, change: change, report: "- [partial] docs blocked-by-scope: 1.md:1 — update the text\n", want: []string{second}},
		{name: "a line in Sweep answers only that line", base: base, change: change, report: "## Sweep\n\n- `1.md:1`: quotes the old release\n", want: []string{third, second}},
		{name: "a file in Changed values with a reason", base: base, change: change, report: "## Changed values\n\n- `" + staleOldText + "` → `x`: `2.md` is a record of the past\n",
			want: []string{"declared 1.md:1 " + staleOldText, "declared 1.md:3 " + staleOldText}},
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
	want := []string{"string docs.md:1 " + staleOldText}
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
	want := []string{"string docs.md:1 " + staleOldText}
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

func TestStaleValuesSecretIsHidden(t *testing.T) {
	// Built at run time so that no scanner reads a credential here.
	for name, secret := range map[string]string{
		"known prefix":  "ghp" + "_" + strings.Repeat("a1B2", 9),
		"key and value": "client_secret: " + strings.Repeat("hunter", 3),
		"mixed word":    strings.Repeat("Zx9Kq", 6),
	} {
		t.Run(name, func(t *testing.T) {
			f := newStaleFixture(t, map[string]string{"a.yml": "value: '" + secret + "'\n", "docs.md": "x " + secret + " y\n"})
			f.auditBound(t, auditMarker)
			f.change(t, map[string]string{"a.yml": "value: ''\n"})
			got := f.audit(t, "## Changed values\n\n- removed `"+secret+"`\n")
			if want := []string{"declared docs.md:1 [redacted]"}; !reflect.DeepEqual(staleKeys(got), want) {
				t.Fatalf("hits = %q, want %q", staleKeys(got), want)
			}
		})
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
	want := []string{"string docs.md:1 " + staleOldText}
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
