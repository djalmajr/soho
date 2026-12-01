package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// SOH-535: a review-role dispatch must not send a worktree that still sits
// on its declared Baseline, and must advise about uncommitted changes before
// the send. These tests drive the top-level CLI through the role dispatch
// fixture; the fixture's PATH gains the host's git so the guard's read-only
// probes run against real temporary repositories only.

const reviewGuardBodySections = "# Goal\n\nGuard case.\n# Expected result\n\nObserved.\n# Owned files\n\nNone.\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"

type reviewGuardFixture struct {
	f    *dispatchArrivalFixture
	wt   string // the linked worktree the briefs declare
	base string // the first commit: a baseline distinct from HEAD once wt moves
	head string // the worktree HEAD with the slice's commit on it
}

func newReviewGuardFixture(t *testing.T) *reviewGuardFixture {
	t.Helper()
	f := roleDispatchFixture(t)
	// The fake bin keeps herdr resolved; git comes from the host so the
	// guard probes real repositories. Set after the fixture so the test,
	// not MergeEnv, decides this key.
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
	gitEnv := platform.Env{"PATH": testenv.HostPath(), "HOME": filepath.Join(f.root, "home"), "USERPROFILE": filepath.Join(f.root, "home"), "XDG_CONFIG_HOME": filepath.Join(f.root, "conf"), "TMPDIR": f.root, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, gitEnv.List()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q in %q: %v: %s", args, dir, err, out)
		}
		return string(out)
	}
	main := t.TempDir()
	git(main, "init", "-q")
	for name, body := range map[string]string{".gitignore": "ignored.txt\n", "a.txt": "one\n"} {
		if err := os.WriteFile(filepath.Join(main, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(main, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "add", "-A")
	git(main, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "first")
	base := strings.TrimSpace(git(main, "rev-parse", "HEAD"))
	wt := filepath.Join(t.TempDir(), "wt")
	git(main, "worktree", "add", "-q", "-b", "wt", wt)
	git(wt, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "second")
	head := strings.TrimSpace(git(wt, "rev-parse", "HEAD"))
	return &reviewGuardFixture{f: f, wt: wt, base: base, head: head}
}

func (g *reviewGuardFixture) git(t *testing.T, dir string, args ...string) {
	t.Helper()
	gitEnv := platform.Env{"PATH": testenv.HostPath(), "HOME": filepath.Join(g.f.root, "home"), "USERPROFILE": filepath.Join(g.f.root, "home"), "XDG_CONFIG_HOME": filepath.Join(g.f.root, "conf"), "TMPDIR": g.f.root, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, gitEnv.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %q in %q: %v: %s", args, dir, err, out)
	}
}

func reviewGuardBriefWith(tree, baseline string) string {
	body := "Type: review\nWorktree: `" + tree + "`\n"
	if baseline != "" {
		body += "Baseline: `" + baseline + "`\n"
	}
	return body
}

func reviewGuardPromptCalls(t *testing.T, f *dispatchArrivalFixture) int {
	t.Helper()
	calls, e := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if e != nil && !os.IsNotExist(e) {
		t.Fatal(e)
	}
	return countArgvPrefix(calls, []string{"agent", "prompt"})
}

func assertReviewGuardSent(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	if got := reviewGuardPromptCalls(t, f); got != 1 {
		t.Fatalf("prompt calls = %d, want 1", got)
	}
	paths, e := filepath.Glob(filepath.Join(f.state, "ws", "task-report-*.json"))
	if e != nil || len(paths) == 0 {
		t.Fatalf("accepted dispatch left no task pointer: %v %v", paths, e)
	}
}

func TestReviewGuardBaselineEqualRefusesForEveryCoveredRole(t *testing.T) {
	for _, role := range []string{"reviewer", "security-reviewer", "validator"} {
		t.Run(role, func(t *testing.T) {
			g := newReviewGuardFixture(t)
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
			code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", role)
			if code != 2 {
				t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
			}
			for _, want := range []string{"declares Worktree:", g.wt, "commit the change", "correct the Baseline", "nothing was sent"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("msg %q lacks %q", msg, want)
				}
			}
			assertRoleNoSend(t, g.f)
		})
	}
}

func TestReviewGuardOutOfScopeAndAbsentDeclarations(t *testing.T) {
	t.Run("out-of-scope role sends despite equality", func(t *testing.T) {
		g := newReviewGuardFixture(t)
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
		code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "scouter")
		if code != 0 {
			t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
		}
		if strings.Contains(msg, "declares Worktree:") {
			t.Fatalf("guard fired for an out-of-scope role: %q", msg)
		}
		assertReviewGuardSent(t, g.f)
	})
	t.Run("absent Worktree line never probes another tree", func(t *testing.T) {
		g := newReviewGuardFixture(t)
		writeRoleFixture(t, g.f.brief, "Type: review\nBaseline: `"+g.head+"`\n"+reviewGuardBodySections)
		code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
		if code != 0 {
			t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
		}
		if strings.Contains(msg, "declares Worktree:") {
			t.Fatalf("guard probed without a declaration: %q", msg)
		}
		assertReviewGuardSent(t, g.f)
	})
	t.Run("stale declared tree keeps admission behavior", func(t *testing.T) {
		g := newReviewGuardFixture(t)
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(filepath.Join(g.f.root, "gone"), g.head)+reviewGuardBodySections)
		code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "validator")
		if code != 0 {
			t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
		}
		assertReviewGuardSent(t, g.f)
	})
}

func TestReviewGuardDirtyModes(t *testing.T) {
	cases := []struct {
		name   string
		lint   string // SOHO_BRIEF_LINT for the run
		change func(t *testing.T, g *reviewGuardFixture)
		dirty  bool
	}{
		{name: "clean control", lint: "warn", change: func(t *testing.T, g *reviewGuardFixture) {}, dirty: false},
		{name: "ignored file is clean", lint: "warn", change: func(t *testing.T, g *reviewGuardFixture) {
			if err := os.WriteFile(filepath.Join(g.wt, "ignored.txt"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, dirty: false},
		{name: "untracked", lint: "warn", change: func(t *testing.T, g *reviewGuardFixture) {
			if err := os.WriteFile(filepath.Join(g.wt, "new.txt"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, dirty: true},
		{name: "unstaged", lint: "warn", change: func(t *testing.T, g *reviewGuardFixture) {
			if err := os.WriteFile(filepath.Join(g.wt, "a.txt"), []byte("two\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, dirty: true},
		{name: "staged", lint: "warn", change: func(t *testing.T, g *reviewGuardFixture) {
			if err := os.WriteFile(filepath.Join(g.wt, "s.txt"), []byte("y\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			g.git(t, g.wt, "add", "s.txt")
		}, dirty: true},
		{name: "strict refuses dirt", lint: "strict", change: func(t *testing.T, g *reviewGuardFixture) {
			if err := os.WriteFile(filepath.Join(g.wt, "new.txt"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, dirty: true},
		{name: "strict allows a clean distinct HEAD", lint: "strict", change: func(t *testing.T, g *reviewGuardFixture) {}, dirty: false},
		{name: "off skips the dirty probe", lint: "off", change: func(t *testing.T, g *reviewGuardFixture) {
			if err := os.WriteFile(filepath.Join(g.wt, "new.txt"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, dirty: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newReviewGuardFixture(t)
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			tc.change(t, g)
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
			code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			isDirtyLine := strings.Contains(msg, "staged, unstaged or untracked")
			switch {
			case tc.lint == "strict" && tc.dirty:
				if code != 2 || !isDirtyLine || !strings.Contains(msg, "(brief_lint=strict)") {
					t.Fatalf("strict dirty: code=%d msg=%q", code, msg)
				}
				assertRoleNoSend(t, g.f)
			case tc.dirty:
				if code != 0 || !isDirtyLine {
					t.Fatalf("warn dirty: code=%d out=%s msg=%q", code, out, msg)
				}
				if n := strings.Count(msg, "staged, unstaged or untracked"); n != 1 {
					t.Fatalf("warn dirty notice printed %d times, want exactly 1: %q", n, msg)
				}
				if strings.Contains(msg, "became dirty before submission") {
					t.Fatalf("the guard-point dirty must not be re-reported at the send boundary: %q", msg)
				}
				assertReviewGuardSent(t, g.f)
			case tc.lint == "off":
				if code != 0 || isDirtyLine {
					t.Fatalf("off must not probe or warn: code=%d msg=%q", code, msg)
				}
				assertReviewGuardSent(t, g.f)
			default:
				if code != 0 || isDirtyLine {
					t.Fatalf("clean control: code=%d out=%s msg=%q", code, out, msg)
				}
				assertReviewGuardSent(t, g.f)
			}
		})
	}
	t.Run("equality refusal has precedence over dirt", func(t *testing.T) {
		g := newReviewGuardFixture(t)
		g.f.env["SOHO_BRIEF_LINT"] = "strict"
		if err := os.WriteFile(filepath.Join(g.wt, "new.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
		code, _, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
		if code != 2 || !strings.Contains(msg, "whose HEAD is the declared Baseline") || strings.Contains(msg, "staged, unstaged or untracked") {
			t.Fatalf("code=%d msg=%q", code, msg)
		}
		assertRoleNoSend(t, g.f)
	})
}

func TestReviewGuardRoutesResendQueueAmend(t *testing.T) {
	for _, extra := range []string{"--resend", "--queue"} {
		t.Run("equal baseline refuses "+extra, func(t *testing.T) {
			g := newReviewGuardFixture(t)
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
			code, _, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer", extra)
			if code != 2 || !strings.Contains(msg, "nothing was sent") {
				t.Fatalf("code=%d msg=%q", code, msg)
			}
			assertRoleNoSend(t, g.f)
		})
	}
	t.Run("amendment inherits the review scope", func(t *testing.T) {
		g := newReviewGuardFixture(t)
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
		code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
		if code != 0 {
			t.Fatalf("original dispatch: code=%d out=%s msg=%s", code, out, msg)
		}
		assertReviewGuardSent(t, g.f)
		// The review worktree lands back on the baseline while the reviewer
		// works: an amendment that declares nothing keeps the original's
		// Worktree: and Baseline: declarations and is refused with them.
		g.git(t, g.wt, "reset", "--hard", g.base)
		writeRoleFixture(t, g.f.brief, "# Amendment\n\nLook again.\n# Report\n\ndone\n")
		code, out, msg = g.f.run(t, "worker", g.f.brief, "--no-wait", "--amend")
		if code != 2 {
			t.Fatalf("amend: code=%d out=%s msg=%s", code, out, msg)
		}
		for _, want := range []string{"declares Worktree:", g.wt, "nothing was sent"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("amend msg %q lacks %q", msg, want)
			}
		}
		if got := reviewGuardPromptCalls(t, g.f); got != 1 {
			t.Fatalf("refused amendment sent another prompt: calls=%d", got)
		}
	})
	t.Run("amendment with an explicit stale tree is not inherited around", func(t *testing.T) {
		g := newReviewGuardFixture(t)
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
		code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
		if code != 0 {
			t.Fatalf("original dispatch: code=%d out=%s msg=%s", code, out, msg)
		}
		assertReviewGuardSent(t, g.f)
		// The review worktree has meanwhile returned to its baseline, but
		// the amendment declares a tree of its own that no longer exists:
		// ComposeAmendment keeps that line, so there is no effective review
		// target to probe and the amendment dispatches.
		g.git(t, g.wt, "reset", "--hard", g.base)
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(filepath.Join(g.f.root, "gone"), "")+reviewGuardBodySections)
		code, out, msg = g.f.run(t, "worker", g.f.brief, "--no-wait", "--amend")
		if code != 0 || strings.Contains(msg, "nothing was sent") {
			t.Fatalf("stale explicit tree: code=%d out=%s msg=%q", code, out, msg)
		}
		if got := reviewGuardPromptCalls(t, g.f); got != 2 {
			t.Fatalf("prompt calls = %d, want 2 (the amendment must send)", got)
		}
	})
}

// TestReviewGuardRecheckWarnsLateDirtOnce proves the warn-mode half of the
// send-boundary re-probe: a worktree clean at the guard point that turns
// dirty during the wait prints the notice exactly once and still sends.
func TestReviewGuardRecheckWarnsLateDirtOnce(t *testing.T) {
	g := newReviewGuardFixture(t)
	g.f.env["SOHO_BRIEF_LINT"] = "warn"
	writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	original := reviewGuardRecheckProbe
	calls := 0
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env) (string, string) {
		calls++
		if err := os.WriteFile(filepath.Join(g.wt, "waited.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return original(finding, env)
	}
	t.Cleanup(func() { reviewGuardRecheckProbe = original })
	code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--when-idle", "--role", "reviewer")
	if code != 0 {
		t.Fatalf("late dirt under warn must still send: code=%d out=%s msg=%s", code, out, msg)
	}
	if calls != 1 {
		t.Fatalf("recheck calls = %d, want 1", calls)
	}
	if n := strings.Count(msg, "became dirty before submission"); n != 1 {
		t.Fatalf("late dirt notice printed %d times, want exactly 1: %q", n, msg)
	}
	assertReviewGuardSent(t, g.f)
}

// TestReviewGuardRecheckAfterWait proves the send-boundary re-probe: with a
// deterministic seam standing for the wait, the declared worktree moves onto
// its baseline after the admission check passed, and the send is refused
// with the task state restored (the attempt had been recorded).
func TestReviewGuardRecheckAfterWait(t *testing.T) {
	g := newReviewGuardFixture(t)
	g.f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
	writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	original := reviewGuardRecheckProbe
	calls := 0
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env) (string, string) {
		calls++
		g.git(t, g.wt, "reset", "--hard", g.base)
		return original(finding, env)
	}
	t.Cleanup(func() { reviewGuardRecheckProbe = original })
	code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--when-idle", "--role", "reviewer")
	if code != 2 {
		t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
	}
	if calls != 1 {
		t.Fatalf("recheck calls = %d, want 1", calls)
	}
	for _, want := range []string{"while dispatch waited", "the task state was restored", "nothing was sent"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("msg %q lacks %q", msg, want)
		}
	}
	if got := reviewGuardPromptCalls(t, g.f); got != 0 {
		t.Fatalf("recheck refusal still sent a prompt: calls=%d", got)
	}
	if _, err := os.Stat(filepath.Join(g.f.state, "ws", "task-report-worker.json")); !os.IsNotExist(err) {
		t.Fatalf("refused dispatch kept the task pointer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(g.f.state, "ws", "last-report-worker")); !os.IsNotExist(err) {
		t.Fatalf("refused dispatch kept the report pointer: %v", err)
	}
}
