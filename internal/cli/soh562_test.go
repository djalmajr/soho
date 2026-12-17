package cli

// SOH-562 stage a: the round identity record of the dispatch sidecars. The
// fixtures drive the real dispatch entry point with the fake worker, so the
// recorded fields are the ones the rewrite chain (attempt → accepted →
// not-received) leaves on the sidecar; the lint cases run the same
// BriefLintFindings dispatch lints with.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/rounds"
)

// soh562BriefBase is a structurally complete brief (no lint fault of its
// own under warn or strict) the cases extend with their declaration lines.
const soh562BriefBase = "# Goal\nDo the slice.\n# Expected result\nThe record proves it.\n# Forbidden\nNo commit or push.\n# Report\nWrite the report.\n# Owned files\n- None.\n"

// soh562WriteBrief writes one brief body to the fixture's brief path and
// returns its bytes, the digest input the sidecar records.
func soh562WriteBrief(t *testing.T, path, body string) []byte {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return []byte(body)
}

// soh562Sidecar returns the sidecar of the dispatch whose brief digest is
// brief, decoded as a plain object so the assertions read the recorded
// fields directly.
func soh562Sidecar(t *testing.T, state string, brief []byte) map[string]any {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(state, "ws", "briefs", "worker-*.dispatch.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no dispatch sidecar: %v", err)
	}
	digest := sha256Hex(brief)
	for _, path := range paths {
		var side map[string]any
		if err := json.Unmarshal([]byte(mustRead(t, path)), &side); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if side["brief_sha256"] == digest {
			return side
		}
	}
	t.Fatalf("no sidecar carries the brief digest %s among %v", digest, paths)
	return nil
}

// soh562Slice reads the sidecar's slice record as key and declared flag.
func soh562Slice(t *testing.T, side map[string]any) (key string, declared bool) {
	t.Helper()
	value, ok := side["slice"]
	if !ok {
		t.Fatalf("the sidecar carries no slice record: %#v", side)
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("the slice record is %T, want an object", value)
	}
	keyValue, ok := object["key"].(string)
	if !ok || keyValue == "" {
		t.Fatalf("the slice record carries no key: %#v", object)
	}
	declaredValue, ok := object["declared"].(bool)
	if !ok {
		t.Fatalf("the slice record carries no declared flag: %#v", object)
	}
	return keyValue, declaredValue
}

// soh562Int reads an integer field of a decoded sidecar.
func soh562Int(t *testing.T, side map[string]any, key string) int {
	t.Helper()
	value, ok := side[key]
	if !ok {
		t.Fatalf("the sidecar carries no %s: %#v", key, side)
	}
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("%s is %T, want a number", key, value)
	}
	return int(number)
}

// TestSoh562RoundIdentityRecordsRoundsForDeclaredSlice covers E1: two briefs
// of the same declared slice — the first without a Review: line, the second
// with one — record rounds 1 and 2 in the state dir, the review-role brief
// records the reviewer role kind, and the round record survives the
// accepted and not-received rewrites of the attempt. The second brief also
// declares a Worktree: line: the sidecar records it and keeps it through the
// same rewrite chain.
func TestSoh562RoundIdentityRecordsRoundsForDeclaredSlice(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	review := filepath.Join(f.root, "review-F1.md")
	if err := os.WriteFile(review, []byte("# Review\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := soh562WriteBrief(t, f.brief, "Slice: soh562-demo\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("first dispatch: code=%d out=%s stderr=%s", code, out, errText)
	}
	side := soh562Sidecar(t, f.state, first)
	if side["submission"] != "accepted" || side["arrival"] != "not-received" {
		t.Fatalf("the attempt did not go through both rewrites: %#v", side)
	}
	key, declared := soh562Slice(t, side)
	if key != "soh562-demo" || !declared {
		t.Fatalf("slice record = %q declared %v, want soh562-demo declared", key, declared)
	}
	if got := soh562Int(t, side, "round"); got != 1 {
		t.Fatalf("first brief round = %d, want 1", got)
	}
	if side["role_kind"] != "author" {
		t.Fatalf("role_kind = %v, want author", side["role_kind"])
	}
	if side["session"] != "now" {
		t.Fatalf("session = %v, want the roster's recorded session", side["session"])
	}
	if _, present := side["worktree"]; present {
		t.Fatalf("a brief without a Worktree: line recorded worktree %v", side["worktree"])
	}
	report, _ := side["report"].(string)
	taskReport, _ := side["task_report"].(string)
	if !strings.HasPrefix(report, filepath.Join(f.state, "ws", "reports")) || !strings.HasSuffix(report, ".md") {
		t.Fatalf("report = %v, want the round's report path under the state reports dir", side["report"])
	}
	if !strings.HasSuffix(taskReport, ".current.md") {
		t.Fatalf("task_report = %v, want the task's stable report", side["task_report"])
	}

	// The second brief of the same slice, with a Review: line and a declared
	// Worktree: line, dispatched to the review role: round 2, the reviewer
	// role kind, and the declared worktree on the sidecar.
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(f.root, "roles", "reviewer.md"), []byte("---\nname: Reviewer\nmode: read-only\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tw0test:p0a\tcodex\treviewer\topenai\t0\t\tnow\tgpt-5\ttask\treviewer\t\t\t\thigh\n"
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	second := soh562WriteBrief(t, f.brief, "Slice: soh562-demo\nReview: "+review+"\nWorktree: "+tree+"\n"+soh562BriefBase)
	code, out, errText = f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("second dispatch: code=%d out=%s stderr=%s", code, out, errText)
	}
	side = soh562Sidecar(t, f.state, second)
	if side["submission"] != "accepted" || side["arrival"] != "not-received" {
		t.Fatalf("the second attempt did not go through both rewrites: %#v", side)
	}
	if got, _ := side["worktree"].(string); got != tree {
		t.Fatalf("worktree = %v after the accepted and not-received rewrites, want the declared %s", side["worktree"], tree)
	}
	key, declared = soh562Slice(t, side)
	if key != "soh562-demo" || !declared {
		t.Fatalf("second slice record = %q declared %v, want soh562-demo declared", key, declared)
	}
	if got := soh562Int(t, side, "round"); got != 2 {
		t.Fatalf("second brief round = %d, want 2 (one more than the highest recorded round)", got)
	}
	if side["role_kind"] != "reviewer" {
		t.Fatalf("role_kind = %v, want reviewer", side["role_kind"])
	}

	// The read-only list reads the same records: the slice's rounds, oldest
	// first, 1 then 2.
	sd := filepath.Join(f.state, "ws")
	listed := rounds.List(sd, "soh562-demo")
	if len(listed) != 2 || listed[0].Round != 1 || listed[1].Round != 2 {
		t.Fatalf("rounds.List = %#v, want the two recorded rounds oldest first", listed)
	}
	if listed[0].RoleKind != "author" || listed[1].RoleKind != "reviewer" {
		t.Fatalf("listed role kinds = %q, %q, want author, reviewer", listed[0].RoleKind, listed[1].RoleKind)
	}
}

// TestSoh562WorktreeDeclarationRecordsAndSurvives covers the correction
// round's F1: the two variants of the Worktree: record the finding names —
// a brief that declares Worktree: puts the declared absolute path on the
// sidecar's worktree key, and the accepted and not-received rewrites of the
// same dispatch keep it (the read-back branch of
// sidecarDispatchRoundIdentity).
func TestSoh562WorktreeDeclarationRecordsAndSurvives(t *testing.T) {
	t.Run("the declared worktree reaches the sidecar", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		tree := t.TempDir()
		brief := soh562WriteBrief(t, f.brief, "Worktree: "+tree+"\n"+soh562BriefBase)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 {
			t.Fatalf("dispatch: code=%d out=%s stderr=%s", code, out, errText)
		}
		side := soh562Sidecar(t, f.state, brief)
		if got, _ := side["worktree"].(string); got != tree {
			t.Fatalf("worktree = %v, want the declared %s", side["worktree"], tree)
		}
	})
	t.Run("the worktree survives the accepted and not-received rewrites", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		tree := t.TempDir()
		brief := soh562WriteBrief(t, f.brief, "Worktree: "+tree+"\n"+soh562BriefBase)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 {
			t.Fatalf("dispatch: code=%d out=%s stderr=%s", code, out, errText)
		}
		side := soh562Sidecar(t, f.state, brief)
		if side["submission"] != "accepted" || side["arrival"] != "not-received" {
			t.Fatalf("the sidecar did not go through both rewrites: %#v", side)
		}
		if got, _ := side["worktree"].(string); got != tree {
			t.Fatalf("worktree = %v after both rewrites, want the declared %s", side["worktree"], tree)
		}
	})
}

// TestSoh562DerivedSliceKeySharesTaskLineage covers E2: without a Slice:
// line the dispatch derives the slice key from the task lineage — the stem
// of the task's stable report — so the original brief and its amendment
// share the derived key, flagged as derived, and the amendment keeps its
// own round record.
func TestSoh562DerivedSliceKeySharesTaskLineage(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	first := soh562WriteBrief(t, f.brief, soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("first dispatch: code=%d out=%s stderr=%s", code, out, errText)
	}
	side := soh562Sidecar(t, f.state, first)
	firstKey, declared := soh562Slice(t, side)
	if declared {
		t.Fatalf("a brief without a Slice: line recorded a declared slice key %q", firstKey)
	}
	if got := soh562Int(t, side, "round"); got != 1 {
		t.Fatalf("first brief round = %d, want 1", got)
	}
	taskReport, _ := side["task_report"].(string)
	if taskReport == "" {
		t.Fatalf("the sidecar carries no task_report: %#v", side)
	}
	if want := strings.TrimSuffix(filepath.Base(taskReport), ".current.md"); firstKey != want {
		t.Fatalf("derived key = %q, want the task lineage's %q", firstKey, want)
	}

	amendment := soh562WriteBrief(t, f.brief, "# Amendment\nKeep the owner report.\n")
	code, out, errText = f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 15 {
		t.Fatalf("amendment: code=%d out=%s stderr=%s", code, out, errText)
	}
	side = soh562Sidecar(t, f.state, amendment)
	amendKey, declared := soh562Slice(t, side)
	if amendKey != firstKey {
		t.Fatalf("amendment key = %q, want the original's derived key %q", amendKey, firstKey)
	}
	if declared {
		t.Fatalf("the amendment recorded a declared slice key %q", amendKey)
	}
	if got := soh562Int(t, side, "round"); got != 1 {
		t.Fatalf("amendment round = %d, want 1 (an amendment without a Review: line)", got)
	}
	if side["role_kind"] != "author" {
		t.Fatalf("role_kind = %v, want author", side["role_kind"])
	}
}

// TestSoh562MalformedSliceLineFaultsLint covers E3 at the lint: a 'Slice:'
// line at column 0 outside fenced code whose value is not a slice key joins
// the fault list under warn and strict alike; a well-formed line, an absent
// line, a fenced or indented line and the 'Slice size:' exception line are
// no fault.
func TestSoh562MalformedSliceLineFaultsLint(t *testing.T) {
	writeBrief := func(t *testing.T, body string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	const faultPhrase = "malformed 'Slice:' line"
	for _, mode := range []string{"warn", "strict"} {
		env := platform.Env{"SOHO_BRIEF_LINT": mode}
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		t.Run("malformed faults under "+mode, func(t *testing.T) {
			file := writeBrief(t, "Slice: Bad_Key\n"+soh562BriefBase)
			got := dispatch.BriefLintFindings(file, ctx, env, dispatch.BriefLintOptions{})
			if !strings.Contains(got.MissingMessage, faultPhrase) {
				t.Fatalf("MissingMessage = %q, want the malformed Slice fault under %s", got.MissingMessage, mode)
			}
		})
		t.Run("empty value faults under "+mode, func(t *testing.T) {
			file := writeBrief(t, "Slice:\n"+soh562BriefBase)
			got := dispatch.BriefLintFindings(file, ctx, env, dispatch.BriefLintOptions{})
			if !strings.Contains(got.MissingMessage, faultPhrase) {
				t.Fatalf("MissingMessage = %q, want the malformed Slice fault under %s", got.MissingMessage, mode)
			}
		})
	}
	clean := []struct{ name, body string }{
		{"a well-formed line is no fault", "Slice: soh562-demo_1.2-rc3\n" + soh562BriefBase},
		{"no line is no fault", soh562BriefBase},
		{"a fenced line is no fault", soh562BriefBase + "```\nSlice: BAD\n```\n"},
		{"an indented line is no fault", soh562BriefBase + "  Slice: BAD\n"},
		{"the slice size line is no fault", "Slice size: large — the record spans the packages\n" + soh562BriefBase},
	}
	for _, tc := range clean {
		t.Run(tc.name, func(t *testing.T) {
			file := writeBrief(t, tc.body)
			got := dispatch.BriefLintFindings(file, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{"SOHO_BRIEF_LINT": "strict"}, dispatch.BriefLintOptions{})
			if strings.Contains(got.MissingMessage, faultPhrase) {
				t.Fatalf("%s faults anyway: %q", tc.name, got.MissingMessage)
			}
			if got.MissingMessage != "" {
				t.Fatalf("the clean brief carries another fault: %q", got.MissingMessage)
			}
		})
	}
}

// TestSoh562DeclaredSliceParse covers the ingress parser of decision 1: the
// first 'Slice:' line at column 0 outside fenced code decides, the value is
// everything after the colon trimmed, and the key grammar accepts lowercase
// letters, digits, dots, underscores and hyphens up to 64 characters.
func TestSoh562DeclaredSliceParse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		key        string
		found      bool
		wellFormed bool
	}{
		{"the declared key", "Slice: soh562-demo\n", "soh562-demo", true, true},
		{"the first line decides", "Slice: a-one\nSlice: b-two\n", "a-one", true, true},
		{"a trailing carriage return is trimmed", "Slice: demo\r\n", "demo", true, true},
		{"spaces around the key are trimmed", "Slice:   demo  \n", "demo", true, true},
		{"uppercase is malformed", "Slice: DEMO\n", "", true, false},
		{"a space in the value is malformed", "Slice: two words\n", "", true, false},
		{"an empty value is malformed", "Slice:\n", "", true, false},
		{"a 64-character key is valid", "Slice: " + strings.Repeat("a", 64) + "\n", strings.Repeat("a", 64), true, true},
		{"a 65-character key is malformed", "Slice: " + strings.Repeat("a", 65) + "\n", "", true, false},
		{"a fenced line is absent", "```\nSlice: demo\n```\n", "", false, false},
		{"an indented line is absent", "  Slice: demo\n", "", false, false},
		{"the slice size line never matches", "Slice size: large — reason\n", "", false, false},
		{"a glued value without space still parses", "Slice:demo\n", "demo", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dispatch.DeclaredSlice(tc.body)
			if got.Key != tc.key || got.Found != tc.found || got.WellFormed != tc.wellFormed {
				t.Fatalf("DeclaredSlice(%q) = %#v, want key %q found %v wellFormed %v", tc.body, got, tc.key, tc.found, tc.wellFormed)
			}
		})
	}
}

// TestSoh562MalformedSliceLineDispatchModes covers E3 from the dispatch
// entry point: under warn the malformed line warns and the dispatch goes on;
// under strict it refuses with exit 2 and writes no sidecar.
func TestSoh562MalformedSliceLineDispatchModes(t *testing.T) {
	t.Run("warn carries the fault and dispatches", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		f.env["SOHO_BRIEF_LINT"] = "warn"
		soh562WriteBrief(t, f.brief, "Slice: BAD\n"+soh562BriefBase)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if !strings.Contains(errText, "malformed 'Slice:' line") {
			t.Fatalf("stderr = %q, want the malformed Slice fault", errText)
		}
	})
	t.Run("strict refuses and writes no sidecar", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		f.env["SOHO_BRIEF_LINT"] = "strict"
		soh562WriteBrief(t, f.brief, "Slice: BAD\n"+soh562BriefBase)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 2 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if !strings.Contains(errText, "malformed 'Slice:' line") || !strings.Contains(errText, "(brief_lint=strict)") {
			t.Fatalf("stderr = %q, want the refusal with the strict marker", errText)
		}
		paths, err := filepath.Glob(filepath.Join(f.state, "ws", "briefs", "worker-*.dispatch.json"))
		if err != nil || len(paths) != 0 {
			t.Fatalf("the refused dispatch wrote sidecars: %v (%v)", paths, err)
		}
	})
}
