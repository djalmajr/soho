package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func roleDispatchFixture(t *testing.T) *dispatchArrivalFixture {
	t.Helper()
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	// SOH-559: this fixture dispatches legacy roles (validator, ui-reviewer,
	// security-reviewer, designer, …) that no preset lane carries. Any
	// lane.<name>.roles key replaces the whole preset, so the fixture
	// declares both lanes: lanes are named build and review; build keeps the preset members plus the legacy
	// build roles, and review adds the legacy review family the
	// read-only and security-advisory cases still exercise.
	f.env["SOHO_LANE_BUILD_ROLES"] = "implementer,scouter,designer,documenter,tasker,tester"
	f.env["SOHO_LANE_REVIEW_ROLES"] = "reviewer,inspector,ui-reviewer,security-reviewer,validator"
	for _, role := range []string{"scouter", "reviewer", "ui-reviewer", "security-reviewer", "implementer", "designer", "documenter", "tasker", "tester", "validator"} {
		mode, body := "edit", "Edit role instructions."
		if role == "scouter" || role == "reviewer" || role == "ui-reviewer" || role == "security-reviewer" || role == "validator" {
			mode, body = "read-only", "Read-only. Never write, edit, or modify files."
		}
		writeRoleFixture(t, filepath.Join(f.root, "roles", role+".md"), fmt.Sprintf("---\nname: %s\nmode: %s\n---\n%s\n", role, mode, body))
	}
	roster := filepath.Join(f.state, "ws", "agents.tsv")
	writeRoleFixture(t, roster, strings.ReplaceAll(mustRead(t, roster), "\timplementer\t", "\tscouter\t"))
	return f
}
func writeRoleFixture(t *testing.T, p, s string) {
	t.Helper()
	if e := os.WriteFile(p, []byte(s), 0600); e != nil {
		t.Fatal(e)
	}
}
func assertRoleNoSend(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	calls, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil && !os.IsNotExist(e) {
		t.Fatal(e)
	}
	if countArgvPrefix(calls, []string{"agent", "prompt"}) != 0 {
		t.Fatal("prompt sent")
	}
	for _, pattern := range []string{"task-report-*.json", "briefs/*.dispatch.json", "reports/*.md", "wait/*.compact-pending.json"} {
		paths, e := filepath.Glob(filepath.Join(f.state, "ws", pattern))
		if e != nil || len(paths) != 0 {
			t.Fatalf("state written: %v %v", paths, e)
		}
	}
}

func TestDispatchRoleEditSignals(t *testing.T) {
	for _, tc := range []struct {
		name, body, explicit, signal, suggest, word string
		refuse                                      bool
	}{
		{name: "roster-backend-owned", body: "Type: backend\n# Owned files\n- app.go\n", signal: "Type: backend, Owned files: line 3: '- app.go'", suggest: "implementer", word: "runs", refuse: true},
		{name: "explicit-edit", body: "Type: backend\n# Owned files\n- app.go\n", explicit: "implementer"},
		{name: "explicit-reviewer", body: "# Owned files\n- app.go\n", explicit: "reviewer", signal: "Owned files: line 2: '- app.go'", suggest: "implementer", word: "was given", refuse: true},
		{name: "ui", body: "Type: ui\n", signal: "Type: ui", suggest: "implementer", word: "runs", refuse: true},
		{name: "docs", body: "Type: docs\n", signal: "Type: docs", suggest: "implementer", word: "runs", refuse: true},
		{name: "mechanical", body: "Type: mechanical\n", signal: "Type: mechanical", suggest: "implementer", word: "runs", refuse: true},
		{name: "review", body: "Type: review\n", explicit: "reviewer"},
		{name: "security", body: "Type: security\n", explicit: "reviewer"},
		{name: "review-scope", body: "Type: review\n## Scope\n- app.go\n## Escopo\n- other.go\n", explicit: "reviewer"},
		{name: "security-scope", body: "Type: security\n## Scope\n- app.go\n## Escopo\n- other.go\n", explicit: "security-reviewer"},
		{name: "reviewer-arquivos-scope", body: "Type: review\n## Arquivos\n- app.go\n", explicit: "reviewer"},
		{name: "reviewer-arquivos-empty", body: "Type: review\n## Arquivos\n\n## Outro\n- x\n", explicit: "reviewer"},
		{name: "reviewer-both-titles", body: "## Arquivos\n- a.go\n\n## Owned files\n- b.go\n", explicit: "reviewer", signal: "Owned files: line 5: '- b.go'", suggest: "implementer", word: "was given", refuse: true},
		{name: "none-owned", body: "# Owned files\nNenhum. Só leitura.\n\n# Report\nDone\n"},
		{name: "none-owned-explicit-reviewer", body: "# Owned files\n- None\n", explicit: "reviewer"},
		{name: "none-and-path-owned", body: "# Owned files\nNone.\n- app.go\n", signal: "Owned files: line 3: '- app.go'", suggest: "implementer", word: "runs", refuse: true},
		{name: "listed-owned-after-none-prefix-name", body: "# Owned files\nnonexistent.go\n", signal: "Owned files: line 2: 'nonexistent.go'", suggest: "implementer", word: "runs", refuse: true},
		{name: "empty-owned", body: "# Owned files\n\n# Report\nDone\n"},
		{name: "fenced-owned", body: "```md\nType: backend\n# Owned files\n- app.go\n```\nType: review\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := roleDispatchFixture(t)
			writeRoleFixture(t, f.brief, tc.body)
			before := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
			args := []string{"worker", f.brief, "--no-wait", "--compact"}
			if !tc.refuse {
				args = args[:len(args)-1]
			}
			if tc.explicit != "" {
				args = append(args, "--role", tc.explicit)
			}
			code, out, msg := f.run(t, args...)
			if tc.refuse {
				role := tc.explicit
				if role == "" {
					role = "scouter"
				}
				remedy := "or rename the 'Owned files' title, or drop the edit sections from the brief"
				if typeLine, _, _ := strings.Cut(tc.signal, ", "); strings.HasPrefix(tc.signal, "Type: ") {
					// Renaming a title cannot lift a refusal the Type line caused.
					remedy = "or drop the '" + typeLine + "' line and the edit sections from the brief"
				}
				want := fmt.Sprintf("dispatch: brief %s asks for edits (%s) but 'worker' %s the read-only role '%s'; nothing was sent. Pass --role %s to give it an edit role, "+remedy, f.brief, tc.signal, tc.word, role, tc.suggest)
				if code != 2 || !strings.Contains(msg, want) {
					t.Fatalf("code=%d out=%s msg=%q want=%q", code, out, msg, want)
				}
				assertRoleNoSend(t, f)
			} else {
				if code != 0 {
					t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
				}
				p, _ := dispatchOutputField(t, out, "composed_prompt")
				if tc.name == "review-scope" || tc.name == "security-scope" {
					calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
					if err != nil || countArgvPrefix(calls, []string{"agent", "prompt"}) != 1 {
						t.Fatalf("review scope was not sent exactly once: calls=%v err=%v", calls, err)
					}
				}
				if tc.explicit == "implementer" && strings.Contains(mustRead(t, p), "Read-only") {
					t.Fatal("readonly header in edit prompt")
				}
			}
			if mustRead(t, filepath.Join(f.state, "ws", "agents.tsv")) != before {
				t.Fatal("roster changed")
			}
		})
	}
}

// DJA-694: the edit role keeps counting the synonyms as scope: "Arquivos"
// still extracts the owned paths (the overlap warning and the section lint
// ride on the same matching), so only the read-only refusal narrows to the
// literal title.
func TestOwnedPathsArquivosStillCountsAsScope(t *testing.T) {
	for _, body := range []string{
		"Type: backend\n## Arquivos\n- `app.go`\n",
		"Type: backend\n## Arquivos\n- app.go\n",
	} {
		paths := ownedPaths(body, nil)
		if len(paths) != 1 || !strings.HasSuffix(paths[0], "app.go") {
			t.Fatalf("Arquivos no longer counts as scope for edit roles: %q -> %v", body, paths)
		}
	}
}

func TestDispatchSecurityBriefUsesRosterRole(t *testing.T) {
	const security = "Type: security\nCheck the patch.\n"
	const legacyCustom = "lane.build.roles=implementer\nlane.critical.roles=critical-implementer\nlane.review.roles=security-reviewer\n"
	for _, tc := range []struct {
		name, body, role, recordedGroup, conf, effort string
		warnings                                      int
	}{
		{"builder regardless of recorded group", security, "implementer", "reviewers", "", "medium", 1},
		{"builder at panes two", security, "implementer", "", "panes=2\n", "medium", 1},
		{"builder with groups off", security, "implementer", "", "lanes=off\n", "medium", 1},
		{"canonical build lane", security, "implementer", "build", "lane.build.roles=implementer\n", "medium", 1},
		{"builder at xhigh", security, "implementer", "build", "", "xhigh", 0},
		{"builder at max", security, "implementer", "build", "", "max", 0},
		{"critical implementer", security, "critical-implementer", "build", legacyCustom, "medium", 0},
		{"security reviewer", security, "security-reviewer", "build", legacyCustom, "medium", 0},
		{"canonical reviewer", security, "reviewer", "review", "", "medium", 0},
		{"custom team without an implementer", security, "alternate-editor", "build", "lane.build.roles=alternate-editor\n", "medium", 0},
		{"backend with security in prose", "Type: backend\nCheck a security issue.\n", "implementer", "build", legacyCustom, "medium", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := roleDispatchFixture(t)
			delete(f.env, "SOHO_LANE_BUILD_ROLES")
			delete(f.env, "SOHO_LANE_REVIEW_ROLES")
			writeRoleFixture(t, filepath.Join(f.root, "roles", "critical-implementer.md"), "---\nname: critical-implementer\nmode: edit\n---\nEdit role instructions.\n")
			writeRoleFixture(t, filepath.Join(f.root, "roles", "alternate-editor.md"), "---\nname: alternate-editor\nmode: edit\n---\nEdit role instructions.\n")
			writeRoleFixture(t, f.brief, tc.body)
			roster := filepath.Join(f.state, "ws", "agents.tsv")
			writeRoleFixture(t, roster, "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tw0test:p0a\tcodex\t"+tc.role+"\topenai\t0\t\tnow\tgpt-5\ttask\t"+tc.role+"\t"+tc.recordedGroup+"\t\t\t"+tc.effort+"\n")
			if tc.conf != "" {
				if err := os.MkdirAll(filepath.Join(f.root, ".agents"), 0o700); err != nil {
					t.Fatal(err)
				}
				writeRoleFixture(t, filepath.Join(f.root, ".agents", "soho.conf"), tc.conf)
			}
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			count := strings.Count(stderr, "declares Type: security")
			if count != tc.warnings || (tc.warnings != 0 && !strings.Contains(stderr, "soho spawn implementer --effort xhigh")) {
				t.Errorf("security advisory count=%d want=%d stderr=%q", count, tc.warnings, stderr)
			}
			calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
			if err != nil || countArgvPrefix(calls, []string{"agent", "prompt"}) != 1 {
				t.Fatalf("prompt was not sent exactly once: calls=%v err=%v", calls, err)
			}
		})
	}
}

func TestDispatchAmendRoleSelection(t *testing.T) {
	for _, tc := range []struct{ name, first, next string }{{"inherit", "implementer", ""}, {"switch", "scouter", "implementer"}, {"same", "implementer", "implementer"}, {"legacy", "scouter", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			f := roleDispatchFixture(t)
			writeRoleFixture(t, f.brief, "Type: review\nReview it.\n")
			code, out, msg := f.run(t, "worker", f.brief, "--role", tc.first, "--no-wait")
			if code != 0 {
				t.Fatalf("first %d %s %s", code, out, msg)
			}
			if tc.name == "legacy" {
				pointer := filepath.Join(f.state, "ws", "task-report-worker.json")
				p := taskreport.ReadTaskReportPointer(filepath.Join(f.state, "ws"), "worker")
				p.Delete("role")
				if e := taskreport.WriteTaskReportPointer(filepath.Join(f.state, "ws"), "worker", p); e != nil {
					t.Fatal(e)
				}
				_ = pointer
				composed, _ := dispatchOutputField(t, out, "composed_prompt")
				side := strings.TrimSuffix(composed, ".md") + ".dispatch.json"
				b, e := os.ReadFile(side)
				if e != nil {
					t.Fatal(e)
				}
				v, e := jsonjs.Parse(b)
				if e != nil {
					t.Fatal(e)
				}
				v.(*jsonjs.Object).Delete("role")
				writeRoleFixture(t, side, jsonjs.Stringify(v))
			}
			amend := filepath.Join(f.root, "amend.md")
			body := "Type: backend\n# Owned files\n- app.go\n"
			if tc.name == "legacy" {
				body = "Type: review\nReview more.\n"
			}
			writeRoleFixture(t, amend, body)
			args := []string{"worker", amend, "--amend", "--no-wait"}
			if tc.next != "" {
				args = append(args, "--role", tc.next)
			}
			code, out, msg = f.run(t, args...)
			if code != 0 {
				t.Fatalf("amend %d %s %s", code, out, msg)
			}
			role := tc.next
			if role == "" {
				role = tc.first
			}
			composed, _ := dispatchOutputField(t, out, "composed_prompt")
			text := mustRead(t, composed)
			if !strings.Contains(text, "You are running as the `"+role+"` role") || (role == "implementer" && strings.Contains(text, "Read-only")) {
				t.Fatalf("header=%s", text)
			}
			p := taskreport.ReadTaskReportPointer(filepath.Join(f.state, "ws"), "worker")
			if got, _ := p.Get("role"); got != role {
				t.Fatalf("pointer role=%v", got)
			}
			fields := readSidecarFields(t, f, composed)
			if fields["role"] != role {
				t.Fatalf("sidecar=%v", fields)
			}
			if !strings.Contains(core.RosterLine(filepath.Join(f.state, "ws"), "worker"), "\tscouter\t") {
				t.Fatal("roster role changed")
			}
		})
	}
}

func TestDispatchAmendRoleKeepsCollaborationRefusal(t *testing.T) {
	f, brief := collaborationFixture(t, false)
	startCollaboration(t, f, brief)
	// The earlier-dispatch marker is required before the active-contract check.
	ctx := core.LoadConfig(f.env, f.repo)
	state := core.StateDir(&ctx, f.env, f.repo)
	writeRoleFixture(t, core.LastReportPath(state, "author"), filepath.Join(state, "reports", "old.md"))
	before, e := fakecli.ReadCallsForConfig(filepath.Join(f.env.Get("SOHO_FAKECLI_CONFIG"), "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	code, out, msg := f.run(t, f.env, "dispatch", "author", brief, "--amend", "--role", "implementer", "--no-wait")
	if code != 10 || !strings.Contains(msg, "active collaboration") {
		t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
	}
	after, e := fakecli.ReadCallsForConfig(filepath.Join(f.env.Get("SOHO_FAKECLI_CONFIG"), "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	if countArgvPrefix(after[len(before):], []string{"agent", "prompt"}) != 0 {
		t.Fatal("collaboration refusal sent prompt")
	}
	for _, pattern := range []string{"task-report-author.json", "briefs/*.dispatch.json"} {
		paths, e := filepath.Glob(filepath.Join(state, pattern))
		if e != nil || len(paths) != 0 {
			t.Fatalf("refusal state=%v err=%v", paths, e)
		}
	}
}

func TestDispatchAmendReadOnlyEditRefusal(t *testing.T) {
	f := roleDispatchFixture(t)
	writeRoleFixture(t, f.brief, "Type: review\nRead it.\n")
	firstDispatch(t, f)
	state := filepath.Join(f.state, "ws")
	pointer := filepath.Join(state, "task-report-worker.json")
	beforePointer := mustRead(t, pointer)
	beforeSide, _ := filepath.Glob(filepath.Join(state, "briefs", "*.dispatch.json"))
	before, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	amend := filepath.Join(f.root, "amend.md")
	writeRoleFixture(t, amend, "Type: backend\n# Owned files\n- app.go\n")
	code, out, msg := f.run(t, "worker", amend, "--amend", "--role", "reviewer", "--no-wait")
	if code != 2 || !strings.Contains(msg, "was given the read-only role 'reviewer'") {
		t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
	}
	after, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	afterSide, _ := filepath.Glob(filepath.Join(state, "briefs", "*.dispatch.json"))
	if countArgvPrefix(after[len(before):], []string{"agent", "prompt"}) != 0 || mustRead(t, pointer) != beforePointer || len(afterSide) != len(beforeSide) {
		t.Fatal("amendment refusal changed dispatch state")
	}
}

// A role without a declared mode (a custom project role) is not read-only for
// the refusal: an edit brief goes out unchanged.
// SOH-559: "custom" is a known role, so with lanes on it must sit in a lane
// for the dispatch to run; the project lane holds the fixture's roster role
// and the custom role, which changes nothing about the mode refusal under
// test here.
func TestDispatchRoleWithoutModeAcceptsEditBrief(t *testing.T) {
	f := laneConfDispatchFixture(t, "lane.build.roles=scouter custom\n")
	writeRoleFixture(t, filepath.Join(f.root, "roles", "custom.md"), "---\nname: custom\n---\nCustom role instructions.\n")
	writeRoleFixture(t, f.brief, "Type: backend\n# Owned files\n- app.go\n")
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "custom")
	if code != 0 {
		t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
	}
	if strings.Contains(msg, "asks for edits") {
		t.Fatalf("refused a role without a declared mode: %q", msg)
	}
}

func TestDispatchSecurityAdvisoryTracksPersistedWorker(t *testing.T) {
	const security = "Type: security\nCheck the patch.\n"
	for _, tc := range []struct {
		name, roster, selected string
		amend                  bool
		warnings               int
	}{
		{"builder with review prompt", "implementer", "security-reviewer", false, 1},
		{"reviewer with builder prompt", "security-reviewer", "implementer", false, 0},
		{"builder with inherited review prompt", "implementer", "security-reviewer", true, 1},
		{"reviewer with inherited builder prompt", "security-reviewer", "implementer", true, 0},
		{"same-role builder", "implementer", "implementer", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := roleDispatchFixture(t)
			roster := filepath.Join(f.state, "ws", "agents.tsv")
			record := strings.ReplaceAll(mustRead(t, roster), "\tscouter\t", "\t"+tc.roster+"\t")
			writeRoleFixture(t, roster, record)
			args := []string{"worker", f.brief, "--role", tc.selected, "--no-wait"}
			if tc.amend {
				writeRoleFixture(t, f.brief, "Type: review\nRead the notes.\n")
				if code, out, stderr := f.run(t, args...); code != 0 {
					t.Fatalf("initial dispatch: code=%d out=%q stderr=%q", code, out, stderr)
				}
				args = []string{"worker", filepath.Join(f.root, "security-amend.md"), "--amend", "--no-wait"}
			}
			writeRoleFixture(t, args[1], security)
			code, out, stderr := f.run(t, args...)
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			if count := strings.Count(stderr, "declares Type: security"); count != tc.warnings {
				t.Errorf("security advisory count=%d want=%d stderr=%q", count, tc.warnings, stderr)
			}
			prompt, _ := dispatchOutputField(t, out, "composed_prompt")
			if !strings.Contains(mustRead(t, prompt), "You are running as the `"+tc.selected+"` role") {
				t.Fatalf("prompt did not use selected role %s", tc.selected)
			}
			if mustRead(t, roster) != record {
				t.Fatal("dispatch changed the roster")
			}
		})
	}
}

// SOH-559: a review-classified read-only role (reviewer, ui-reviewer) accepts
// a `Type: ui` brief with no literal Owned files item and sends exactly once.
// A non-review read-only role (scouter) still refuses the same brief, and any
// read-only role still refuses when a literal owned item is present.
func TestDispatchReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name, role, body string
		sends            int
	}{
		{"reviewer-ui-no-owned", "reviewer", "Type: ui\n# Goal\nReview the panel.\n", 1},
		{"ui-reviewer-ui-no-owned", "ui-reviewer", "Type: ui\n# Goal\nReview the panel.\n", 1},
		{"reviewer-ui-none-marker", "reviewer", "Type: ui\n# Owned files\n- None\n", 1},
		{"reviewer-ui-empty-owned", "reviewer", "Type: ui\n# Owned files\n\n# Report\nDone\n", 1},
		{"scouter-ui-refuses", "scouter", "Type: ui\n# Goal\nReview the panel.\n", 0},
		{"reviewer-ui-literal-owned-refuses", "reviewer", "Type: ui\n# Owned files\n- app.go\n", 0},
		{"ui-reviewer-ui-literal-owned-refuses", "ui-reviewer", "Type: ui\n# Owned files\n- panel.css\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := roleDispatchFixture(t)
			writeRoleFixture(t, f.brief, tc.body)
			before := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
			code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", tc.role)
			calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			sends := countArgvPrefix(calls, []string{"agent", "prompt"})
			if sends != tc.sends {
				t.Fatalf("%s: sends=%d want=%d code=%d out=%q msg=%q", tc.name, sends, tc.sends, code, out, msg)
			}
			if tc.sends == 0 {
				if code != 2 || !strings.Contains(msg, "asks for edits") || !strings.Contains(msg, "'"+tc.role+"'") {
					t.Fatalf("refusal expected: code=%d msg=%q", code, msg)
				}
				assertRoleNoSend(t, f)
			} else if code != 0 {
				t.Fatalf("accept expected: code=%d out=%s msg=%q", code, out, msg)
			}
			if mustRead(t, filepath.Join(f.state, "ws", "agents.tsv")) != before {
				t.Fatal("roster changed")
			}
		})
	}
}

// SOH-559: a read-only/edit conflict under --no-wait publishes exactly one
// JSON object on stdout with the existing error vocabulary, the worker
// identity and the machine-readable cause, keeps exit 2 and the stderr remedy,
// and creates no report, prompt or task pointer.
func TestDispatchReadOnlyNoWaitJSON(t *testing.T) {
	f := roleDispatchFixture(t)
	writeRoleFixture(t, f.brief, "Type: ui\n# Owned files\n- app.go\n")
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "reviewer")
	if code != 2 {
		t.Fatalf("exit=%d out=%q msg=%q", code, out, msg)
	}
	if !strings.Contains(msg, "asks for edits") || !strings.Contains(msg, "'reviewer'") {
		t.Fatalf("stderr remedy missing: %q", msg)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &fields); err != nil {
		t.Fatalf("stdout is not one JSON object: %q err=%v", out, err)
	}
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout is not a single line: %q", out)
	}
	if got := fields["wait_status"]; got != "error" {
		t.Fatalf("wait_status=%v want error", got)
	}
	if got := fields["agent"]; got != "worker" {
		t.Fatalf("agent=%v want worker", got)
	}
	if got := fields["role"]; got != "reviewer" {
		t.Fatalf("role=%v want reviewer", got)
	}
	if got := fields["kind"]; got != "codex" {
		t.Fatalf("kind=%v want codex", got)
	}
	if got := fields["cause"]; got != "read-only-edit-conflict" {
		t.Fatalf("cause=%v", got)
	}
	if got := fields["report_exists"]; got != false {
		t.Fatalf("report_exists=%v want false", got)
	}
	for _, key := range []string{"composed_prompt", "report", "task_report"} {
		if got, _ := fields[key].(string); got != "" {
			t.Fatalf("%s=%v want empty", key, got)
		}
	}
	if raw, _ := fields["raw"].(string); raw == "" || !strings.Contains(raw, "asks for edits") {
		t.Fatalf("raw=%q", raw)
	}
	assertRoleNoSend(t, f)
}

// The --no-wait JSON is not produced for a foreground (no --no-wait) refusal;
// the foreground command keeps its normal stdout (no JSON, exit 2, stderr
// remedy only).
func TestDispatchReadOnlyForegroundNoJSON(t *testing.T) {
	f := roleDispatchFixture(t)
	writeRoleFixture(t, f.brief, "Type: ui\n# Owned files\n- app.go\n")
	code, out, msg := f.run(t, "worker", f.brief, "--role", "reviewer")
	if code != 2 || !strings.Contains(msg, "asks for edits") {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	if strings.Contains(out, "wait_status") {
		t.Fatalf("foreground stdout carries JSON: %q", out)
	}
	assertRoleNoSend(t, f)
}

// OMP fixtures bind the receipt to one settled pane identity. The hash format
// is the one spawn records for a managed launch: quoted path, approvals, name,
// kind, pane, terminal and the three session fields.
func ompDispatchReceipt(policy, approvals string) string {
	key := fmt.Sprintf("%q", []string{policy, approvals, "worker", "omp", "p2", "term1", "path", "herdr:omp", "session-1"})
	return "omp-policy:v3:" + fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

const ompDispatchIdentityReply = `{"result":{"agent":{"name":"worker","pane_id":"p2","terminal_id":"term1","agent":"omp","agent_status":"idle","state_change_seq":1,"workspace_id":"ws","agent_session":{"kind":"path","source":"herdr:omp","value":"session-1"}}}}`

// ompRoleDispatchFixture installs an OMP roster row opened with the policy of
// receiptRole (or no receipt at all). An empty paneReply leaves the identity
// unverifiable, which models a replaced or unreadable settled worker.
func ompRoleDispatchFixture(t *testing.T, rosterRole, receiptRole string, withReceipt bool, paneReply string) *dispatchArrivalFixture {
	t.Helper()
	var rules []fakecli.Rule
	if paneReply == "" {
		paneReply = ompDispatchIdentityReply
	}
	rules = append(rules, fakecli.Rule{Argv: []string{"agent", "get", "p2"}, Stdout: paneReply})
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0", rules...)
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	for _, item := range []struct{ name, mode string }{
		{"implementer", "edit"}, {"scouter", "read-only"}, {"reviewer", "read-only"},
	} {
		writeRoleFixture(t, filepath.Join(f.root, "roles", item.name+".md"), fmt.Sprintf("---\nname: %s\nmode: %s\n---\nRole body.\n", item.name, item.mode))
	}
	receipt := ""
	if withReceipt {
		policy, err := spawn.OMPManagedPolicy(f.env, f.root, receiptRole)
		if err != nil {
			t.Fatal(err)
		}
		receipt = ompDispatchReceipt(policy, "ask")
	}
	row := strings.Join([]string{"worker", "p2", "omp", rosterRole, "anthropic", "1", "", "now", "fixture/model", "ask", rosterRole, "", "", "", "high", "inherit", "", "--approval-mode always-ask", "", receipt}, "\t")
	writeRoleFixture(t, filepath.Join(f.state, "ws", "agents.tsv"), "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"+row+"\n")
	return f
}

func TestDispatchOMPRolePolicyGuard(t *testing.T) {
	const editBrief = "Type: backend\n# Owned files\n- app.go\n"
	const readBrief = "Type: review\nRead it.\n"
	for _, tc := range []struct {
		name, rosterRole, receiptRole, brief, override, want, notWant string
		withReceipt                                                   bool
		badIdentity                                                   bool
		wantCode                                                      int
	}{
		{
			name: "edit override against read-only launch", rosterRole: "scouter", receiptRole: "scouter", withReceipt: true,
			brief: editBrief, override: "implementer", wantCode: 2,
			want:    "opened with the managed OMP policy omp-managed-read-only-v1.yml, not omp-managed-v3.yml",
			notWant: "Pass --role",
		},
		{
			name: "read-only override against edit launch", rosterRole: "implementer", receiptRole: "implementer", withReceipt: true,
			brief: readBrief, override: "scouter", wantCode: 2,
			want:    "opened with the managed OMP policy omp-managed-v3.yml, not omp-managed-read-only-v1.yml",
			notWant: "Pass --role",
		},
		{
			name: "same read-only role with a recorded edit policy", rosterRole: "scouter", receiptRole: "implementer", withReceipt: true,
			brief: readBrief, override: "scouter", wantCode: 2,
			want: "opened with the managed OMP policy omp-managed-v3.yml, not omp-managed-read-only-v1.yml",
		},
		{
			name: "same edit role with a recorded read-only policy", rosterRole: "implementer", receiptRole: "scouter", withReceipt: true,
			brief: editBrief, override: "implementer", wantCode: 2,
			want: "opened with the managed OMP policy omp-managed-read-only-v1.yml, not omp-managed-v3.yml",
		},
		{
			name: "implicit read-only role with a recorded edit policy", rosterRole: "scouter", receiptRole: "implementer", withReceipt: true,
			brief: readBrief, wantCode: 2,
			want: "opened with the managed OMP policy omp-managed-v3.yml, not omp-managed-read-only-v1.yml",
		},
		{
			name: "implicit edit role with a recorded read-only policy", rosterRole: "implementer", receiptRole: "scouter", withReceipt: true,
			brief: editBrief, wantCode: 2,
			want: "opened with the managed OMP policy omp-managed-read-only-v1.yml, not omp-managed-v3.yml",
		},
		{
			name: "same read-only role without a receipt", rosterRole: "scouter",
			brief: readBrief, override: "scouter", wantCode: 2,
			want: "has no verified managed OMP opening policy",
		},
		{
			name: "lost identity cannot prove read-only override", rosterRole: "implementer", receiptRole: "implementer", withReceipt: true,
			badIdentity: true, brief: readBrief, override: "scouter", wantCode: 2,
			want: "has no verified managed OMP opening policy",
		},
		{
			name: "lost identity cannot prove edit override", rosterRole: "scouter", receiptRole: "scouter", withReceipt: true,
			badIdentity: true, brief: editBrief, override: "implementer", wantCode: 2,
			want: "has no verified managed OMP opening policy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := ""
			if tc.badIdentity {
				pane = strings.Replace(ompDispatchIdentityReply, "session-1", "replaced-session", 1)
			}
			f := ompRoleDispatchFixture(t, tc.rosterRole, tc.receiptRole, tc.withReceipt, pane)
			writeRoleFixture(t, f.brief, tc.brief)
			before := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
			args := []string{"worker", f.brief, "--no-wait"}
			if tc.override != "" {
				args = append(args, "--role", tc.override)
			}
			code, out, msg := f.run(t, args...)
			if code != tc.wantCode || !strings.Contains(msg, tc.want) ||
				(tc.notWant != "" && strings.Contains(msg, tc.notWant)) {
				t.Fatalf("code=%d out=%q msg=%q want=%q notWant=%q", code, out, msg, tc.want, tc.notWant)
			}
			selectedRole := tc.override
			if selectedRole == "" {
				selectedRole = tc.rosterRole
			}
			if !strings.Contains(msg, "Spawn a new '"+selectedRole+"' OMP worker") {
				t.Fatalf("remedy did not name a new worker: %q", msg)
			}
			assertRoleNoSend(t, f)
			if mustRead(t, filepath.Join(f.state, "ws", "agents.tsv")) != before {
				t.Fatal("refusal changed the roster")
			}
		})
	}
}

func TestDispatchOMPRolePolicyAllowsVerifiedAndLegacy(t *testing.T) {
	const readBrief = "Type: review\nRead it.\n"
	for _, tc := range []struct {
		name, rosterRole, receiptRole, override string
		withReceipt                             bool
	}{
		{name: "compatible read-only override", rosterRole: "scouter", receiptRole: "scouter", withReceipt: true, override: "reviewer"},
		{name: "ordinary same-role legacy path", rosterRole: "scouter"},
		{name: "verified implicit role with matching policy", rosterRole: "scouter", receiptRole: "scouter", withReceipt: true},
		{name: "same edit role without a receipt", rosterRole: "implementer", override: "implementer"},
		{name: "verified same read-only role", rosterRole: "scouter", receiptRole: "scouter", override: "scouter", withReceipt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ompRoleDispatchFixture(t, tc.rosterRole, tc.receiptRole, tc.withReceipt, "")
			writeRoleFixture(t, f.brief, readBrief)
			args := []string{"worker", f.brief, "--no-wait"}
			if tc.override != "" {
				args = append(args, "--role", tc.override)
			}
			code, out, msg := f.run(t, args...)
			for _, forbidden := range []string{"cannot change a launch policy", "no verified managed OMP opening policy", "asks for edits"} {
				if strings.Contains(msg, forbidden) {
					t.Fatalf("guard blocked a compatible request: code=%d out=%q msg=%q", code, out, msg)
				}
			}
			if code != 0 {
				t.Fatalf("compatible dispatch exit=%d out=%q msg=%q", code, out, msg)
			}
			calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
			if err != nil || countArgvPrefix(calls, []string{"agent", "prompt"}) != 1 {
				t.Fatalf("compatible dispatch did not send the prompt: code=%d calls=%v err=%v", code, calls, err)
			}
		})
	}
}

// The read-only edit refusal must not hand an OMP worker a --role remedy: the
// built-in edit tools stay denied for the worker's process lifetime.
func TestDispatchOMPReadOnlyBriefNamesSpawnRemedy(t *testing.T) {
	f := ompRoleDispatchFixture(t, "scouter", "scouter", true, "")
	writeRoleFixture(t, f.brief, "Type: backend\n# Owned files\n- app.go\n")
	before := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || !strings.Contains(msg, "spawn an edit-role OMP worker with implementer (soho spawn implementer --kind omp)") || strings.Contains(msg, "Pass --role") {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	assertRoleNoSend(t, f)
	if mustRead(t, filepath.Join(f.state, "ws", "agents.tsv")) != before {
		t.Fatal("refusal changed the roster")
	}
}

// laneConfDispatchFixture points the dispatch at a custom-lane project
// configuration (custom lanes replace the preset membership entirely) in the
// fixture's own cwd, the layout TestDispatchSecurityBriefUsesRosterRole uses.
func laneConfDispatchFixture(t *testing.T, conf string) *dispatchArrivalFixture {
	t.Helper()
	f := roleDispatchFixture(t)
	// The project conf below owns the lane roles: the env custom lanes
	// would outrank it and keep the legacy families assigned.
	delete(f.env, "SOHO_LANE_BUILD_ROLES")
	delete(f.env, "SOHO_LANE_REVIEW_ROLES")
	if err := os.MkdirAll(filepath.Join(f.root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(f.root, ".agents", "soho.conf"), conf)
	return f
}

// SOH-559: a known role outside every effective lane is refused before any
// transport call or task write: exit 3, the exact failed role on stderr, no
// send, no state, an unchanged roster. An override to a valid role never
// makes an unassigned roster worker eligible, and an unassigned override on
// an assigned worker also refuses. An explicit unknown role keeps the
// unknown-role refusal, and lanes=off keeps the legacy send.
func TestDispatchRefusesRoleWithoutALane(t *testing.T) {
	for _, tc := range []struct {
		name, conf, override, want, notWant string
		sends                               int
	}{
		{name: "roster role outside every lane", conf: "lane.build.roles=implementer\n", want: "dispatch: 'worker' runs role 'scouter', which is not in any lane (panes=4); nothing was sent. Add it with lane.<name>.roles, or set lanes=off"},
		{name: "valid override does not qualify an unassigned worker", conf: "lane.build.roles=implementer\n", override: "implementer", want: "'worker' runs role 'scouter', which is not in any lane", notWant: "'implementer'"},
		{name: "unassigned override on an assigned worker", conf: "lane.build.roles=scouter\n", override: "reviewer", want: "dispatch: role 'reviewer' given by --role is not in any lane (panes=4); nothing was sent to 'worker'. Add it with lane.<name>.roles, or set lanes=off"},
		{name: "preset membership dispatches", conf: "", want: ""},
		{name: "lanes off keeps the legacy path", conf: "lanes=off\n", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := laneConfDispatchFixture(t, tc.conf)
			before := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
			args := []string{"worker", f.brief, "--no-wait"}
			if tc.override != "" {
				args = append(args, "--role", tc.override)
			}
			code, out, msg := f.run(t, args...)
			if tc.want == "" {
				if code != 0 {
					t.Fatalf("allowed path: code=%d out=%q msg=%q", code, out, msg)
				}
				calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
				if err != nil || countArgvPrefix(calls, []string{"agent", "prompt"}) != 1 {
					t.Fatalf("allowed path did not send once: calls=%v err=%v", calls, err)
				}
			} else {
				if code != 3 || !strings.Contains(msg, tc.want) || (tc.notWant != "" && strings.Contains(msg, tc.notWant)) {
					t.Fatalf("code=%d out=%q msg=%q want=%q notWant=%q", code, out, msg, tc.want, tc.notWant)
				}
				assertRoleNoSend(t, f)
			}
			if mustRead(t, filepath.Join(f.state, "ws", "agents.tsv")) != before {
				t.Fatal("refusal changed the roster")
			}
		})
	}
}

// An amend without --role takes the role recorded on the open task; when
// that role leaves every lane (here: a changed project configuration), the
// amendment refuses without touching the task pointer or sending.
func TestDispatchAmendRefusesRecordedRoleWithoutALane(t *testing.T) {
	f := laneConfDispatchFixture(t, "lane.build.roles=scouter,implementer\n")
	writeRoleFixture(t, f.brief, "Type: review\nRead it.\n")
	code, out, msg := f.run(t, "worker", f.brief, "--role", "implementer", "--no-wait")
	if code != 0 {
		t.Fatalf("first dispatch: code=%d out=%q msg=%q", code, out, msg)
	}
	writeRoleFixture(t, filepath.Join(f.root, ".agents", "soho.conf"), "lane.build.roles=scouter\n")
	state := filepath.Join(f.state, "ws")
	pointer := filepath.Join(state, "task-report-worker.json")
	beforePointer := mustRead(t, pointer)
	beforeSide, _ := filepath.Glob(filepath.Join(state, "briefs", "*.dispatch.json"))
	before, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	amend := filepath.Join(f.root, "amend.md")
	writeRoleFixture(t, amend, "Type: review\nRead more.\n")
	code, out, msg = f.run(t, "worker", amend, "--amend", "--no-wait")
	if code != 3 || !strings.Contains(msg, "role 'implementer' recorded on the open task is not in any lane (panes=4)") || !strings.Contains(msg, "nothing was sent to 'worker'") {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	after, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	afterSide, _ := filepath.Glob(filepath.Join(state, "briefs", "*.dispatch.json"))
	if countArgvPrefix(after[len(before):], []string{"agent", "prompt"}) != 0 || mustRead(t, pointer) != beforePointer || len(afterSide) != len(beforeSide) {
		t.Fatal("lane refusal changed dispatch state")
	}
}

// The lane refusal is not an unknown-role refusal: an explicit role with no
// role file keeps the existing unknown-role error, and a --no-wait
// foreground run keeps no JSON on stdout.
func TestDispatchLanelessKeepsUnknownRoleRefusal(t *testing.T) {
	f := laneConfDispatchFixture(t, "lane.build.roles=scouter\n")
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "nosuchrole")
	if code != 3 || !strings.Contains(msg, "unknown role 'nosuchrole'") || strings.Contains(msg, "not in any lane") {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	assertRoleNoSend(t, f)
}

// SOH-559: the lane refusal under --no-wait publishes exactly one JSON
// object on stdout with the error vocabulary and the stable cause, keeps
// exit 3 and the stderr remedy, and claims no prompt, report or task path.
func TestDispatchLanelessNoWaitJSON(t *testing.T) {
	f := laneConfDispatchFixture(t, "lane.build.roles=implementer\n")
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait")
	if code != 3 {
		t.Fatalf("exit=%d out=%q msg=%q", code, out, msg)
	}
	if !strings.Contains(msg, "'scouter'") || !strings.Contains(msg, "not in any lane") {
		t.Fatalf("stderr must name the exact failed role: %q", msg)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &fields); err != nil {
		t.Fatalf("stdout is not one JSON object: %q err=%v", out, err)
	}
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout is not a single line: %q", out)
	}
	if got := fields["wait_status"]; got != "error" {
		t.Fatalf("wait_status=%v want error", got)
	}
	if got := fields["agent"]; got != "worker" {
		t.Fatalf("agent=%v want worker", got)
	}
	if got := fields["role"]; got != "scouter" {
		t.Fatalf("role=%v want scouter", got)
	}
	if got := fields["kind"]; got != "codex" {
		t.Fatalf("kind=%v want codex", got)
	}
	if got := fields["cause"]; got != "role-without-lane" {
		t.Fatalf("cause=%v", got)
	}
	if got := fields["report_exists"]; got != false {
		t.Fatalf("report_exists=%v want false", got)
	}
	for _, key := range []string{"composed_prompt", "report", "task_report"} {
		if got, _ := fields[key].(string); got != "" {
			t.Fatalf("%s=%v want empty", key, got)
		}
	}
	if raw, _ := fields["raw"].(string); raw == "" || !strings.Contains(raw, "not in any lane") {
		t.Fatalf("raw=%q", raw)
	}
	assertRoleNoSend(t, f)
}

// The foreground (no --no-wait) lane refusal keeps plain stdout with no
// JSON, exit 3 and the stderr remedy only.
func TestDispatchLanelessForegroundNoJSON(t *testing.T) {
	f := laneConfDispatchFixture(t, "lane.build.roles=implementer\n")
	code, out, msg := f.run(t, "worker", f.brief)
	if code != 3 || !strings.Contains(msg, "not in any lane") {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	if strings.Contains(out, "wait_status") {
		t.Fatalf("foreground stdout carries JSON: %q", out)
	}
	assertRoleNoSend(t, f)
}
