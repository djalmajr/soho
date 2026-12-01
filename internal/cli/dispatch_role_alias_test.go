package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// aliasDispatchConf is the build-and-review lane configuration with only
// the approved canonical names (custom lanes replace the preset membership).
const aliasDispatchConf = "lane.build.roles=implementer,scouter\nlane.review.roles=reviewer\n"

// aliasDispatchFixture is the role dispatch fixture with the retired role
// files removed from its roles dir: only the shared resolver can carry a
// retired name to a canonical role file, and only a lane/pin authority can
// keep the retired name itself.
func aliasDispatchFixture(t *testing.T, conf string) *dispatchArrivalFixture {
	t.Helper()
	f := roleDispatchFixture(t)
	for _, retired := range []string{"tasker", "documenter", "tester", "designer", "critical-implementer", "researcher", "security-reviewer", "ui-reviewer", "validator"} {
		if err := os.Remove(filepath.Join(f.root, "roles", retired+".md")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(f.root, ".agents", "soho.conf"), conf)
	return f
}

func aliasRosterAs(t *testing.T, f *dispatchArrivalFixture, role string) string {
	t.Helper()
	roster := filepath.Join(f.state, "ws", "agents.tsv")
	before := mustRead(t, roster)
	writeRoleFixture(t, roster, strings.ReplaceAll(before, "\tscouter\t", "\t"+role+"\t"))
	return before
}

// aliasAssertOneSend checks the fake backend received exactly one prompt.
func aliasAssertOneSend(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	calls, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil {
		t.Fatal(e)
	}
	if countArgvPrefix(calls, []string{"agent", "prompt"}) != 1 {
		t.Fatalf("want exactly one prompt call, got %v", calls)
	}
}

// aliasSidecarRole returns the role recorded in the dispatch sidecar, the
// composed-prompt identity a later amend and the worker itself will see.
func aliasSidecarRole(t *testing.T, f *dispatchArrivalFixture) string {
	t.Helper()
	paths, e := filepath.Glob(filepath.Join(f.state, "ws", "briefs", "*.dispatch.json"))
	if e != nil || len(paths) != 1 {
		t.Fatalf("sidecar paths=%v err=%v", paths, e)
	}
	return dispatchSidecarRole(paths[0])
}

func taskPointerRole(t *testing.T, f *dispatchArrivalFixture) string {
	t.Helper()
	paths, e := filepath.Glob(filepath.Join(f.state, "ws", "task-report-*.json"))
	if e != nil || len(paths) != 1 {
		t.Fatalf("task pointer paths=%v err=%v", paths, e)
	}
	return mustRead(t, paths[0])
}

// TestDispatchExplicitRoleAliasDispatchesAsCanonical: an explicit --role
// with a retired name dispatches the canonical reviewer path: the prompt is
// composed from the canonical role file, the task pointer records the
// canonical role, the roster row stays as persisted, and stderr carries the
// resolution exactly once. The same command with the canonical name sends
// without any notice.
func TestDispatchExplicitRoleAliasDispatchesAsCanonical(t *testing.T) {
	f := aliasDispatchFixture(t, aliasDispatchConf)
	rosterBefore := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "validator")
	if code != 0 {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	aliasAssertOneSend(t, f)
	if got := aliasSidecarRole(t, f); got != "reviewer" {
		t.Fatalf("the sidecar must carry the canonical reviewer identity: %q", got)
	}
	if !strings.Contains(taskPointerRole(t, f), `"role":"reviewer"`) {
		t.Fatalf("task pointer must record the canonical role: %q", taskPointerRole(t, f))
	}
	if !strings.Contains(out, `"role":"reviewer"`) {
		t.Fatalf("the --no-wait result must carry the canonical role: %q", out)
	}
	if strings.Count(msg, "resolved to role") != 1 || !strings.Contains(msg, "soho: dispatch: role alias 'validator' resolved to role 'reviewer'") {
		t.Fatalf("the alias notice must appear exactly once on stderr: %q", msg)
	}
	if got := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv")); got != rosterBefore {
		t.Fatal("dispatch rewrote the roster row")
	}
}

// TestDispatchRosterLegacyAliasSendsAsCanonical: a worker persisted under a
// retired name predating the migration dispatches through the alias (its
// lane membership is measured on the canonical role); the roster keeps the
// historical value intact.
func TestDispatchRosterLegacyAliasSendsAsCanonical(t *testing.T) {
	f := aliasDispatchFixture(t, aliasDispatchConf)
	aliasRosterAs(t, f, "tasker")
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	aliasAssertOneSend(t, f)
	if got := aliasSidecarRole(t, f); got != "implementer" {
		t.Fatalf("the sidecar must carry the canonical implementer identity: %q", got)
	}
	if !strings.Contains(taskPointerRole(t, f), `"role":"implementer"`) {
		t.Fatalf("task pointer must record the canonical role: %q", taskPointerRole(t, f))
	}
	if strings.Count(msg, "resolved to role") != 1 || !strings.Contains(msg, "role alias 'tasker' resolved to role 'implementer'") {
		t.Fatalf("alias notice missing or repeated: %q", msg)
	}
	row := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
	if !strings.Contains(row, "\ttasker\t") || strings.Contains(row, "\timplementer\t") {
		t.Fatalf("the persisted roster role must stay intact: %q", row)
	}
}

// TestDispatchRetiredRolePinRefusesWithMigrationHint: a retired name that
// belongs to no lane while role.<name>.* is configured refuses before any
// send — explicitly for --role, and for the worker's own persisted role
// (the legacy pin must never be silently ignored in favor of the canonical
// role's provider or model). --no-wait publishes one JSON object with the
// stable cause and the existing error fields; the roster and the task state
// stay untouched.
func TestDispatchRetiredRolePinRefusesWithMigrationHint(t *testing.T) {
	t.Run("explicit override pin", func(t *testing.T) {
		f := aliasDispatchFixture(t, aliasDispatchConf+"role.validator.model=pin\n")
		code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "validator")
		if code != 3 || !strings.Contains(msg, "retired role 'validator' given by --role") || !strings.Contains(msg, "role.validator.model") {
			t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
		}
		for _, want := range []string{"role.reviewer.*", "'reviewer'", "stay on disk", "nothing was sent"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("msg %q lacks %q", msg, want)
			}
		}
		assertRoleNoSend(t, f)
	})
	t.Run("worker own role pin", func(t *testing.T) {
		f := aliasDispatchFixture(t, aliasDispatchConf+"role.tasker.model=pin\n")
		rosterBefore := aliasRosterAs(t, f, "tasker")
		code, out, msg := f.run(t, "worker", f.brief, "--no-wait")
		if code != 3 || !strings.Contains(msg, "'worker' runs retired role 'tasker'") || !strings.Contains(msg, "role.tasker.model") {
			t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &fields); err != nil || strings.Count(out, "\n") != 1 {
			t.Fatalf("stdout is not one JSON line: %q err=%v", out, err)
		}
		if fields["wait_status"] != "error" || fields["cause"] != "legacy-role-pin" || fields["role"] != "tasker" || fields["report_exists"] != false {
			t.Fatalf("JSON refusal fields=%v", fields)
		}
		for _, key := range []string{"composed_prompt", "report", "task_report"} {
			if got, _ := fields[key].(string); got != "" {
				t.Fatalf("%s=%v want empty", key, got)
			}
		}
		if raw, _ := fields["raw"].(string); raw == "" || !strings.Contains(raw, "stay on disk") {
			t.Fatalf("raw=%q", raw)
		}
		assertRoleNoSend(t, f)
		row := mustRead(t, filepath.Join(f.state, "ws", "agents.tsv"))
		if !strings.Contains(row, "\ttasker\t") || strings.Contains(row, "\timplementer\t") {
			t.Fatalf("refusal rewrote the persisted role: before=%q after=%q", rosterBefore, row)
		}
	})
	t.Run("lane entry with pin stays functional without notice", func(t *testing.T) {
		f := aliasDispatchFixture(t, "lane.build.roles=implementer,scouter,tasker\nlane.review.roles=reviewer\nrole.tasker.model=pin\n")
		aliasRosterAs(t, f, "tasker")
		code, out, msg := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || strings.Contains(msg, "resolved to role") || strings.Contains(msg, "retired") {
			t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
		}
		if !strings.Contains(taskPointerRole(t, f), `"role":"tasker"`) {
			t.Fatalf("the lane entry keeps the role authoritative: %q", taskPointerRole(t, f))
		}
	})
}

// TestDispatchAliasReviewerPathKeepsGuards: on the canonical reviewer path
// the read-only UI acceptance and the review worktree guard keep working.
// The retired files are gone from this fixture, so a dispatch that keeps
// the retired identity would die as an unknown role — reaching the guard
// proves the alias routed the command as the canonical reviewer.
func TestDispatchAliasReviewerPathKeepsGuards(t *testing.T) {
	t.Run("Type ui is accepted for an aliased review role", func(t *testing.T) {
		f := aliasDispatchFixture(t, aliasDispatchConf)
		writeRoleFixture(t, f.brief, "Type: ui\n# Report\n\ndone\n")
		code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "ui-reviewer")
		if code != 0 || strings.Contains(msg, "asks for edits") {
			t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
		}
		aliasAssertOneSend(t, f)
		if got := aliasSidecarRole(t, f); got != "reviewer" {
			t.Fatalf("the sidecar must carry the canonical reviewer identity: %q", got)
		}
	})
	t.Run("the review worktree guard keeps refusing the same baseline", func(t *testing.T) {
		f := aliasDispatchFixture(t, aliasDispatchConf)
		g := newReviewGuardTree(t, f)
		writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
		code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "security-reviewer")
		if code != 2 || !strings.Contains(msg, "declares Worktree:") || !strings.Contains(msg, "nothing was sent") {
			t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
		}
		assertRoleNoSend(t, f)
	})
	t.Run("control: a moved baseline dispatches through the alias", func(t *testing.T) {
		f := aliasDispatchFixture(t, aliasDispatchConf)
		g := newReviewGuardTree(t, f)
		writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
		code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "security-reviewer")
		if code != 0 {
			t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
		}
		if strings.Contains(msg, "nothing was sent") {
			t.Fatalf("the guard refused a moved baseline: %q", msg)
		}
		assertReviewGuardSent(t, f)
	})
}

// TestDispatchUnknownRoleKeepsRefusalUnderAliasConfig: the alias route
// never swallows the unknown-role refusal for a name that is not retired.
func TestDispatchUnknownRoleKeepsRefusalUnderAliasConfig(t *testing.T) {
	f := aliasDispatchFixture(t, aliasDispatchConf)
	code, out, msg := f.run(t, "worker", f.brief, "--no-wait", "--role", "nosuchrole")
	if code != 3 || !strings.Contains(msg, "unknown role 'nosuchrole'") {
		t.Fatalf("code=%d out=%q msg=%q", code, out, msg)
	}
	assertRoleNoSend(t, f)
}
