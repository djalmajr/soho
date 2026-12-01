package setup

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// formerPlanKinds maps plan actions by path for assertions.
func formerPlanKinds(t *testing.T, plan []FormerNameAction) map[string]FormerNameAction {
	t.Helper()
	byPath := map[string]FormerNameAction{}
	for _, action := range plan {
		if _, dup := byPath[action.Path]; dup {
			t.Fatalf("plan names %s twice: %+v", action.Path, plan)
		}
		byPath[action.Path] = action
	}
	return byPath
}

// TestFormerNamePlanKeepsMatchTheMigrationDecisions proves the detector
// reports the migration's own keep decisions — a kept artifact is a keep
// action with setup's own reason, never a movable leftover. Class variants
// of the brief's item 1: (a) former project conf when .agents/soho.conf
// exists, (b) former state dir with workers in its roster, (c) pinned
// state dir, non-empty new state dir and unreadable roster (one case
// each), and (d) former user config dir whose destination exists.
func TestFormerNamePlanKeepsMatchTheMigrationDecisions(t *testing.T) {
	t.Run("(a) former project conf with .agents/soho.conf: kept", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		former := filepath.Join(cwd, ".agents", "herdr-soho.conf")
		mustWriteFile(t, former, "panes=2\n")
		mustWriteFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=2\n")
		plan := FormerNamePlan(env, cwd)
		if len(plan) != 1 {
			t.Fatalf("plan = %+v, want the single keep", plan)
		}
		action := plan[0]
		if action.Kind != FormerNameKeep || action.Path != former {
			t.Fatalf("action = %+v, want keep of %s", action, former)
		}
		wantReason := filepath.Join(cwd, ".agents", "soho.conf") + " already exists; merge by hand"
		if action.Reason != wantReason {
			t.Fatalf("reason = %q, want %q", action.Reason, wantReason)
		}
		mustExist(t, former)
	})
	t.Run("(b) former state dir with roster workers: kept", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		old := filepath.Join(cwd, ".herdr-soho")
		mustWriteFile(t, filepath.Join(old, "ws1", "agents.tsv"), "# roster\nbuild\tidle\n")
		plan := FormerNamePlan(env, cwd)
		if len(plan) != 1 {
			t.Fatalf("plan = %+v, want the single keep", plan)
		}
		action := plan[0]
		if action.Kind != FormerNameKeep || action.Path != old {
			t.Fatalf("action = %+v, want keep of %s", action, old)
		}
		if !strings.HasPrefix(action.Reason, "workers are still in its roster") {
			t.Fatalf("reason = %q, want the roster keep reason", action.Reason)
		}
		mustExist(t, old)
	})
	t.Run("(c1) state dir pinned in the config: kept", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		old := filepath.Join(cwd, ".herdr-soho")
		mustWriteFile(t, filepath.Join(old, "ws1", "agents.tsv"), "# roster\n")
		mustWriteFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "state_dir=custom-state\n")
		plan := FormerNamePlan(env, cwd)
		if len(plan) != 1 {
			t.Fatalf("plan = %+v, want the single keep", plan)
		}
		action := plan[0]
		if action.Kind != FormerNameKeep || action.Path != old {
			t.Fatalf("action = %+v, want keep of %s", action, old)
		}
		wantReason := "the state dir is set to " + filepath.Join(cwd, "custom-state")
		if action.Reason != wantReason {
			t.Fatalf("reason = %q, want %q", action.Reason, wantReason)
		}
	})
	t.Run("(c2) new state dir not empty: kept", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		old := filepath.Join(cwd, ".herdr-soho")
		mustWriteFile(t, filepath.Join(old, "ws1", "agents.tsv"), "# roster\n")
		mustWriteFile(t, filepath.Join(cwd, ".soho", "reports", "r.md"), "report\n")
		plan := FormerNamePlan(env, cwd)
		if len(plan) != 1 {
			t.Fatalf("plan = %+v, want the single keep", plan)
		}
		action := plan[0]
		if action.Kind != FormerNameKeep || action.Path != old {
			t.Fatalf("action = %+v, want keep of %s", action, old)
		}
		if !strings.Contains(action.Reason, "already exists; remove") {
			t.Fatalf("reason = %q, want the existing-state keep reason", action.Reason)
		}
	})
	t.Run("(c3) unreadable roster: kept", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the permission fixture is POSIX")
		}
		if os.Geteuid() == 0 {
			t.Skip("root reads any mode")
		}
		env, cwd := migrateEnv(t)
		old := filepath.Join(cwd, ".herdr-soho")
		roster := filepath.Join(old, "ws1", "agents.tsv")
		mustWriteFile(t, roster, "# roster\n")
		if err := os.Chmod(roster, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roster, 0o600) })
		plan := FormerNamePlan(env, cwd)
		if len(plan) != 1 {
			t.Fatalf("plan = %+v, want the single keep", plan)
		}
		action := plan[0]
		if action.Kind != FormerNameKeep || action.Path != old {
			t.Fatalf("action = %+v, want keep of %s", action, old)
		}
		if !strings.HasPrefix(action.Reason, "could not read its roster") {
			t.Fatalf("reason = %q, want the roster-failure keep reason", action.Reason)
		}
	})
	t.Run("(d) former user config dir whose destination exists: kept", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		old, novo := formerUserDirs(t, env)
		mustWriteFile(t, filepath.Join(old, "config"), "panes=2\n")
		mustWriteFile(t, filepath.Join(novo, "config"), "panes=3\n")
		plan := FormerNamePlan(env, cwd)
		if len(plan) != 1 {
			t.Fatalf("plan = %+v, want the single keep", plan)
		}
		action := plan[0]
		if action.Kind != FormerNameKeep || action.Path != filepath.Join(old, "config") {
			t.Fatalf("action = %+v, want keep of the former entry", action)
		}
		wantReason := filepath.Join(novo, "config") + " already exists; merge by hand"
		if action.Reason != wantReason {
			t.Fatalf("reason = %q, want %q", action.Reason, wantReason)
		}
		mustExist(t, old)
	})
}

// TestFormerNamePlanPlansTheRolesMove proves the detector sees the
// project roles directory the migration moves — the artifact the former
// path-existence detector missed: each entry moves and the emptied former
// dir is removed.
func TestFormerNamePlanPlansTheRolesMove(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is POSIX")
	}
	env, cwd := migrateEnv(t)
	mustWriteFile(t, filepath.Join(cwd, ".agents", "herdr-roles", "reviewer.md"), "role\n")
	plan := FormerNamePlan(env, cwd)
	byPath := formerPlanKinds(t, plan)
	src := filepath.Join(cwd, ".agents", "herdr-roles", "reviewer.md")
	dst := filepath.Join(cwd, ".agents", "soho-roles", "reviewer.md")
	if action, ok := byPath[src]; !ok || action.Kind != FormerNameMove || action.To != dst {
		t.Fatalf("roles entry action = %+v (ok=%v), want move to %s", action, ok, dst)
	}
	if action, ok := byPath[filepath.Join(cwd, ".agents", "herdr-roles")]; !ok || action.Kind != FormerNameRemove {
		t.Fatalf("roles dir action = %+v (ok=%v), want remove", action, ok)
	}
	if len(plan) != 2 {
		t.Fatalf("plan = %+v, want move + remove", plan)
	}
	mustExist(t, src)
}

// TestFormerNamePlanDryEqualsTheRealRun proves the dry list the detector
// returns equals what a real migration run then moves, removes or keeps —
// action for action, on both a movable fixture and a kept fixture.
func TestFormerNamePlanDryEqualsTheRealRun(t *testing.T) {
	actionsOf := func(steps []migrateStep) []FormerNameAction {
		var out []FormerNameAction
		for _, step := range steps {
			if step.action != nil {
				out = append(out, *step.action)
			}
		}
		return out
	}
	t.Run("movable fixture", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		old, _ := formerUserDirs(t, env)
		mustWriteFile(t, filepath.Join(old, "config"), "panes=2\n")
		mustWriteFile(t, filepath.Join(cwd, ".agents", "herdr-soho.conf"), "panes=2\n")
		mustWriteFile(t, filepath.Join(cwd, ".agents", "herdr-roles", "reviewer.md"), "role\n")
		mustWriteFile(t, filepath.Join(cwd, ".herdr-soho", "ws1", ".keep"), "")
		dry := FormerNamePlan(env, cwd)
		ctx := core.LoadConfig(env, cwd)
		real := actionsOf(migrateNameSteps(&ctx, env, cwd, false))
		if !reflect.DeepEqual(dry, real) {
			t.Fatalf("dry plan and real run diverge:\ndry:  %+v\nreal: %+v", dry, real)
		}
		if len(dry) == 0 {
			t.Fatal("the fixture planned nothing")
		}
		mustNotExist(t, old)
		mustNotExist(t, filepath.Join(cwd, ".agents", "herdr-soho.conf"))
		mustNotExist(t, filepath.Join(cwd, ".herdr-soho"))
	})
	t.Run("kept fixture", func(t *testing.T) {
		env, cwd := migrateEnv(t)
		old, novo := formerUserDirs(t, env)
		mustWriteFile(t, filepath.Join(old, "config"), "panes=2\n")
		mustWriteFile(t, filepath.Join(novo, "config"), "panes=3\n")
		mustWriteFile(t, filepath.Join(cwd, ".agents", "herdr-agents.conf"), "panes=2\n")
		mustWriteFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=4\n")
		mustWriteFile(t, filepath.Join(cwd, ".herdr-soho", "ws1", "agents.tsv"), "# roster\nbuild\tidle\n")
		dry := FormerNamePlan(env, cwd)
		ctx := core.LoadConfig(env, cwd)
		real := actionsOf(migrateNameSteps(&ctx, env, cwd, false))
		if !reflect.DeepEqual(dry, real) {
			t.Fatalf("dry plan and real run diverge:\ndry:  %+v\nreal: %+v", dry, real)
		}
		if len(dry) != 3 {
			t.Fatalf("plan = %+v, want three keeps", dry)
		}
		for _, action := range dry {
			if action.Kind != FormerNameKeep {
				t.Fatalf("kept fixture planned a %s: %+v", action.Kind, action)
			}
		}
	})
}
