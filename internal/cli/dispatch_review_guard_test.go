package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/testutil/testenv"
	waitpkg "github.com/djalmajr/soho/internal/wait"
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
	return newReviewGuardTree(t, roleDispatchFixture(t))
}

// newReviewGuardTree builds the declared-worktree pair (a main repo at base
// and a linked worktree one commit ahead) onto an already installed arrival
// fixture, granting the guard's read-only Git probes the host's git.
func newReviewGuardTree(t *testing.T, f *dispatchArrivalFixture) *reviewGuardFixture {
	t.Helper()
	// The fake bin keeps herdr resolved; git comes from the host so the
	// guard probes real repositories. Set after the fixture so the test,
	// not MergeEnv, decides this key.
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
	// SOH-559: any lane.<name>.roles key replaces the whole preset, so this
	// fixture carries both lanes: build and review keep the preset members, which the guard still covers, which the guard still covers
	// through the compatibility path.
	f.env["SOHO_LANE_BUILD_ROLES"] = "implementer,scouter"
	f.env["SOHO_LANE_REVIEW_ROLES"] = "reviewer,security-reviewer,validator"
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

// newReviewGuardArrivalFixture is the arrival-check variant of the review
// fixture: an idle target whose arrival window never proves receipt (every
// state read is idle with a moved-away seq), one-second check window, and
// the visible-read rules the test names. The declared worktree is clean and
// its baseline distinct, so the guard point passes and only a re-probe can
// refuse.
func newReviewGuardArrivalFixture(t *testing.T, extra ...fakecli.Rule) *reviewGuardFixture {
	t.Helper()
	f := newDispatchArrivalFixture(t, "idle", 1, 1, "old output\n", "0", extra...)
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
	for _, role := range []string{"scouter", "reviewer", "security-reviewer", "implementer", "designer", "documenter", "tasker", "tester", "validator"} {
		mode, body := "edit", "Edit role instructions."
		if role == "scouter" || role == "reviewer" || role == "security-reviewer" || role == "validator" {
			mode, body = "read-only", "Read-only. Never write, edit, or modify files."
		}
		writeRoleFixture(t, filepath.Join(f.root, "roles", role+".md"), fmt.Sprintf("---\nname: %s\nmode: %s\n---\n%s\n", role, mode, body))
	}
	roster := filepath.Join(f.state, "ws", "agents.tsv")
	writeRoleFixture(t, roster, strings.ReplaceAll(mustRead(t, roster), "\timplementer\t", "\tscouter\t"))
	return newReviewGuardTree(t, f)
}

// reviewGuardProbeRecorder counts the send-boundary probe seam and keeps
// each call's returned (equality, dirty) pair; dirtyOn names the 1-based
// call at which the declared worktree first turns dirty (0: never).
type reviewGuardProbeRecorder struct {
	calls   int
	results [][2]string
	withins []time.Duration
}

func installReviewGuardProbeSeam(t *testing.T, g *reviewGuardFixture, dirtyOn int) *reviewGuardProbeRecorder {
	t.Helper()
	rec := &reviewGuardProbeRecorder{}
	original := reviewGuardRecheckProbe
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
		rec.calls++
		if rec.calls == dirtyOn {
			if err := os.WriteFile(filepath.Join(g.wt, "waited.txt"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		equal, dirty := original(finding, env, within)
		rec.results = append(rec.results, [2]string{equal, dirty})
		rec.withins = append(rec.withins, within)
		return equal, dirty
	}
	t.Cleanup(func() { reviewGuardRecheckProbe = original })
	return rec
}

// installReviewGuardBaselineMoveSeam is the equality variant of the probe
// seam: at the named 1-based probe call it moves the declared worktree onto
// its declared Baseline with a real `git reset --hard`, so the equality half
// of the late recheck fires against the real repository, not a stub answer.
func installReviewGuardBaselineMoveSeam(t *testing.T, g *reviewGuardFixture, moveAt int) *reviewGuardProbeRecorder {
	t.Helper()
	rec := &reviewGuardProbeRecorder{}
	original := reviewGuardRecheckProbe
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
		rec.calls++
		if rec.calls == moveAt {
			g.git(t, g.wt, "reset", "--hard", g.base)
		}
		equal, dirty := original(finding, env, within)
		rec.results = append(rec.results, [2]string{equal, dirty})
		rec.withins = append(rec.withins, within)
		return equal, dirty
	}
	t.Cleanup(func() { reviewGuardRecheckProbe = original })
	return rec
}

// assertReviewGuardHeldMarker is the consumer half of the hold: the
// not-received marker of a held review records waitpkg.PromptHoldMarker
// where a prompt path could occur, and the shared wait parser resolves that
// marker to no path, before the last-report fallback, for any held refusal.
// The control reproduces the previous head's marker shape (the epoch token
// alone, no path): the same parser still rebuilds a retry candidate from
// the report pointer there, which is exactly the retry the hold stops.
func assertReviewGuardHeldMarker(t *testing.T, g *reviewGuardFixture) {
	t.Helper()
	sd := filepath.Join(g.f.state, "ws")
	raw, err := os.ReadFile(filepath.Join(sd, "wait", "worker.not-received"))
	if err != nil {
		t.Fatalf("the held review lost its not-received marker: %v", err)
	}
	marker := strings.TrimSpace(string(raw))
	if !strings.Contains(marker, waitpkg.PromptHoldMarker) {
		t.Fatalf("marker %q does not record the hold token", marker)
	}
	if path := waitpkg.QueuedPromptPath(marker, sd, "worker"); path != "" {
		t.Fatalf("a held marker must resolve to no retry path, got %q", path)
	}
	epoch := strings.Fields(marker)[0]
	if path := waitpkg.QueuedPromptPath(epoch, sd, "worker"); path == "" {
		t.Fatal("control: the previous head's marker shape must still derive the pointer fallback the hold forbids")
	}
}

// holdReviewGuardComposedPath keeps the screen fixture and dispatch on
// the same composed brief even when pre-send setup spans clock seconds.
func holdReviewGuardComposedPath(t *testing.T, f *dispatchArrivalFixture) string {
	t.Helper()
	sd := filepath.Join(f.state, "ws")
	stamp := holdComposedStampSecond(t, sd, pinnedFixtureEpoch)
	return filepath.Join(sd, "briefs", "worker-"+stamp+".md")
}

func assertReviewGuardComposedPath(t *testing.T, output, want string) {
	t.Helper()
	var result struct {
		ComposedPrompt string `json:"composed_prompt"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("decode dispatch result: %v", err)
	}
	if filepath.Clean(result.ComposedPrompt) != filepath.Clean(want) {
		t.Fatalf("composed brief %q, want screen brief %q", result.ComposedPrompt, want)
	}
}

// reviewGuardComposerScreen is a recognized codex composer holding the
// composed prompt line, in the shape the first-resend fixtures read.
func reviewGuardComposerScreen(path string) string {
	return "OpenAI Codex\n\n› Read the file " + path + " in full and execute it.\n\n  gpt-5 high · Context 0% used\n"
}

// assertReviewGuardUncertainKept proves the suppressed legacy retry kept the
// existing uncertain-delivery state: exit 15 with the not-received marker,
// the published pointers in place, and an attempt sidecar recorded as an
// accepted submission whose arrival is not-received.
func assertReviewGuardUncertainKept(t *testing.T, g *reviewGuardFixture, code int, stderr string) {
	t.Helper()
	if code != 15 {
		t.Fatalf("suppressed retry must keep the not-received result: code=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(g.f.state, "ws", "task-report-worker.json")); err != nil {
		t.Fatalf("suppression must not restore over a possible receipt (task pointer): %v", err)
	}
	if _, err := os.Stat(filepath.Join(g.f.state, "ws", "last-report-worker")); err != nil {
		t.Fatalf("suppression must not restore over a possible receipt (report pointer): %v", err)
	}
	if _, err := os.Stat(filepath.Join(g.f.state, "ws", "wait", "worker.not-received")); err != nil {
		t.Fatalf("suppressed dispatch lost the not-received marker: %v", err)
	}
	sidecars, err := filepath.Glob(filepath.Join(g.f.state, "ws", "briefs", "*.dispatch.json"))
	if err != nil || len(sidecars) != 1 {
		t.Fatalf("attempt sidecars=%q err=%v, want one", sidecars, err)
	}
	raw, err := os.ReadFile(sidecars[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"submission":"accepted"`) || !strings.Contains(string(raw), `"arrival":"not-received"`) {
		t.Fatalf("attempt receipt changed under suppression: %s", raw)
	}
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
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
		calls++
		if err := os.WriteFile(filepath.Join(g.wt, "waited.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return original(finding, env, within)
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
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
		calls++
		g.git(t, g.wt, "reset", "--hard", g.base)
		return original(finding, env, within)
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

// TestReviewGuardRecheckStrictRefusesLateDirt proves the strict half of the
// send-boundary re-probe: a worktree clean at the guard point that turns
// dirty during the --when-idle wait refuses the send under strict, with no
// prompt at that boundary, the pointers restored and the attempt receipt
// left as it was written before the send.
func TestReviewGuardRecheckStrictRefusesLateDirt(t *testing.T) {
	g := newReviewGuardFixture(t)
	g.f.env["SOHO_BRIEF_LINT"] = "strict"
	writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	rec := installReviewGuardProbeSeam(t, g, 1)
	code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--when-idle", "--role", "reviewer")
	if code != 2 {
		t.Fatalf("late dirt under strict must refuse the send: code=%d out=%s msg=%s", code, out, msg)
	}
	if rec.calls != 1 {
		t.Fatalf("recheck calls = %d, want 1", rec.calls)
	}
	for _, want := range []string{"became dirty before submission", "(brief_lint=strict)"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("msg %q lacks %q", msg, want)
		}
	}
	if got := reviewGuardPromptCalls(t, g.f); got != 0 {
		t.Fatalf("strict recheck refusal still sent a prompt: calls=%d", got)
	}
	for _, name := range []string{"task-report-worker.json", "last-report-worker"} {
		if _, err := os.Stat(filepath.Join(g.f.state, "ws", name)); !os.IsNotExist(err) {
			t.Fatalf("refused recheck kept %s: %v", name, err)
		}
	}
	sidecars, err := filepath.Glob(filepath.Join(g.f.state, "ws", "briefs", "*.dispatch.json"))
	if err != nil || len(sidecars) != 1 {
		t.Fatalf("attempt sidecars=%q err=%v, want one", sidecars, err)
	}
	raw, err := os.ReadFile(sidecars[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"submission":"attempted"`) {
		t.Fatalf("a refused recheck must leave the attempt receipt as attempted: %s", raw)
	}
}

// TestReviewGuardHcBusyIdleRecheckRefuses drives the native Core busy-to-idle
// retry: the guarded send is refused busy, the worker settles, and the tree
// turns dirty while the idle wait moved the send boundary. The second guard
// run (the re-probe inside the settle branch) refuses under strict before
// the retry send, restoring the published pointers.
func TestReviewGuardHcBusyIdleRecheckRefuses(t *testing.T) {
	g := newReviewGuardFixture(t)
	f := newDispatchHcFixture(t, firstResendBaseRules(
		firstResendSendRule(1, 10, firstResendMismatch),
	))
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
	f.env["SOHO_BRIEF_LINT"] = "strict"
	writeRoleFixture(t, filepath.Join(f.env["SOHO_ROLES"], "reviewer.md"), "---\nname: Reviewer\nmode: read-only\n---\nRole body.\n")
	writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	rec := installReviewGuardProbeSeam(t, g, 2)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--role", "reviewer")
	sends := hcSends(f.hcCalls(t))
	if code != 2 || rec.calls != 2 || len(sends) != 1 {
		t.Fatalf("the settle-branch recheck must refuse after two probes and one send: code=%d calls=%d sends=%d out=%s stderr=%q", code, rec.calls, len(sends), out, stderr)
	}
	for _, want := range []string{"became dirty before submission", "(brief_lint=strict)"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr %q lacks %q", stderr, want)
		}
	}
	for _, name := range []string{"task-report-worker.json", "last-report-worker"} {
		if _, err := os.Stat(filepath.Join(f.sd, name)); !os.IsNotExist(err) {
			t.Fatalf("refused settle-branch recheck kept %s: %v", name, err)
		}
	}
}

// TestReviewGuardQueuedRetryRechecksWorktree drives the hc guarded-to-queued
// retry: the first (guarded) send is refused before writing, and the queued
// re-send is this dispatch's first submission, so the guard re-probes for it
// too. The tree turns dirty between the two probes; the refusal restores the
// task state and no queued send goes out.
func TestReviewGuardQueuedRetryRechecksWorktree(t *testing.T) {
	g := newReviewGuardFixture(t)
	f := newDispatchHcFixture(t, firstResendBaseRules(
		firstResendSendRule(1, 10, firstResendMismatch),
	))
	f.setKind(t, "claude")
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
	f.env["SOHO_BRIEF_LINT"] = "strict"
	writeRoleFixture(t, filepath.Join(f.env["SOHO_ROLES"], "reviewer.md"), "---\nname: Reviewer\nmode: read-only\n---\nRole body.\n")
	writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	rec := installReviewGuardProbeSeam(t, g, 2)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--role", "reviewer", "--queue")
	sends := hcSends(f.hcCalls(t))
	if code != 2 || rec.calls != 2 || len(sends) != 1 {
		t.Fatalf("the queued-retry recheck must refuse after two probes and one send: code=%d calls=%d sends=%d out=%s stderr=%q", code, rec.calls, len(sends), out, stderr)
	}
	for _, want := range []string{"became dirty before submission", "(brief_lint=strict)"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr %q lacks %q", stderr, want)
		}
	}
	for _, name := range []string{"task-report-worker.json", "last-report-worker"} {
		if _, err := os.Stat(filepath.Join(f.sd, name)); !os.IsNotExist(err) {
			t.Fatalf("refused queued retry kept %s: %v", name, err)
		}
	}
}

// TestReviewGuardFirstCoreResendRechecksWorktree re-runs the orchestrator's
// consumer proof (t15hq/t15hr, /private/var/tmp/soho-guard-core-retry.Bokv4R):
// a first codex dispatch whose two guarded sends were refused before writing
// waits for readiness; the tree moves onto its Baseline during that wait.
// At the baseline the readiness window resent anyway (exit 0, three sends);
// the re-probe before the resend must refuse with exit 2, restore the task
// state, and leave the two pre-write refusals as the only sends.
func TestReviewGuardFirstCoreResendRechecksWorktree(t *testing.T) {
	g := newReviewGuardFixture(t)
	rules := firstResendGets("idle")
	rules = append([]fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 6, Stdout: hcWorkerGet(7, "working")},
		{Argv: []string{"get", "worker", "--json"}, Call: 7, Stdout: hcWorkerGet(7, "working")},
	}, rules...)
	rules = append(rules,
		firstResendSendRule(1, 10, firstResendMismatch),
		firstResendSendRule(2, 10, firstResendMismatch),
		firstResendSendRule(3, 0, ""),
		firstResendReadRule("0", firstResendEmptyScreen),
		firstResendReadRule("40", ""),
	)
	f := newDispatchHcFixture(t, firstResendBaseRules(rules...))
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
	writeRoleFixture(t, filepath.Join(f.env["SOHO_ROLES"], "reviewer.md"), "---\nname: Reviewer\nmode: read-only\n---\nRole body.\n")
	writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	originalPause := dispatchFirstResendPause
	t.Cleanup(func() { dispatchFirstResendPause = originalPause })
	pauses := 0
	dispatchFirstResendPause = func() {
		if pauses == 0 {
			g.git(t, g.wt, "reset", "--hard", g.base)
		}
		pauses++
	}

	code, _, stderr := f.run(t, "worker", f.brief, "--no-wait", "--role", "reviewer")
	sends := hcSends(f.hcCalls(t))
	if code != 2 || pauses == 0 || len(sends) != 2 || !strings.Contains(stderr, "nothing was sent") {
		t.Fatalf("must refuse after the two pre-write refusals: code=%d pauses=%d sends=%d stderr=%q", code, pauses, len(sends), stderr)
	}
	for _, path := range []string{"task-report-worker.json", "last-report-worker"} {
		if _, err := os.Stat(filepath.Join(f.sd, path)); !os.IsNotExist(err) {
			t.Fatalf("refusing the retry must restore %s: %v", path, err)
		}
	}
}

// installReviewGuardScreenRules prepends screen rules to the fake herdr's
// rule file. The fake re-reads its rules on every call, so a test can pay
// for the slow worktree setup first and pin the composed prompt path only
// then: the stamp the dispatch composes moments later is the same one the
// rules carry. Rules use the same $ROOT placeholder the arrival fixture
// expands.
func installReviewGuardScreenRules(t *testing.T, f *dispatchArrivalFixture, rules ...fakecli.Rule) {
	t.Helper()
	var cfg struct {
		Log          string         `json:"log"`
		Rules        []fakecli.Rule `json:"rules"`
		CaptureStdin bool           `json:"capture_stdin,omitempty"`
		CaptureEnv   []string       `json:"capture_env,omitempty"`
	}
	path := filepath.Join(f.bin, "herdr.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	for i := range rules {
		rules[i].Stdout = strings.ReplaceAll(rules[i].Stdout, "$ROOT", f.root)
	}
	cfg.Rules = append(rules, cfg.Rules...)
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestReviewGuardSuppressesEnterOnInputBoxPrompt: the legacy first Enter
// follows a wait whose first send went out unconfirmed. With the declared
// worktree dirty under strict the Enter is suppressed, the prompt stays in
// the composer untouched, and the uncertain-delivery result and pointers
// stand; the healthy control sends the Enter.
func TestReviewGuardSuppressesEnterOnInputBoxPrompt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lint    string
		dirtyAt int
		moveAt  int
		keys    int
		noSeq   bool
	}{
		{name: "strict dirt suppresses the Enter", lint: "strict", dirtyAt: 2, keys: 0, noSeq: true},
		{name: "clean control sends the Enter", lint: "strict", dirtyAt: 0, keys: 1},
		{name: "HEAD moving onto the declared Baseline suppresses the Enter with lint off", lint: "off", moveAt: 2, keys: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newReviewGuardArrivalFixture(t)
			if tc.noSeq {
				installReviewGuardScreenRules(t, g.f, fakecli.Rule{
					Argv:   []string{"agent", "get", "worker"},
					Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`,
				})
			}
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
			var rec *reviewGuardProbeRecorder
			if tc.moveAt != 0 {
				rec = installReviewGuardBaselineMoveSeam(t, g, tc.moveAt)
			} else {
				rec = installReviewGuardProbeSeam(t, g, tc.dirtyAt)
			}
			screenPath := holdReviewGuardComposedPath(t, g.f)
			screen := reviewGuardComposerScreen(screenPath)
			installReviewGuardScreenRules(t, g.f,
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, ArgvPrefix: true, Stdout: "boot\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: screen},
				fakecli.Rule{Argv: []string{"agent", "send-keys", "worker", "enter"}, ArgvPrefix: true},
			)
			code, out, stderr := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			assertReviewGuardComposedPath(t, out, screenPath)
			calls, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := countDispatchCalls(calls, "prompt"); got != 1 {
				t.Fatalf("prompt attempts=%d, want the single initial send", got)
			}
			if got := countDispatchCalls(calls, "send-keys"); got != tc.keys {
				t.Fatalf("send-keys calls=%d, want %d", got, tc.keys)
			}
			if rec.calls != 2 {
				t.Fatalf("probe calls=%d, want the pre-send recheck and the suppression probe", rec.calls)
			}
			if tc.keys == 0 {
				assertReviewGuardUncertainKept(t, g, code, stderr)
				var delivery struct {
					ComposedPrompt string `json:"composed_prompt"`
					Report         string `json:"report"`
				}
				if err := json.Unmarshal([]byte(out), &delivery); err != nil || delivery.ComposedPrompt == "" {
					t.Fatalf("dispatch result = %s, err=%v", out, err)
				}
				installReviewGuardScreenRules(t, g.f, fakecli.Rule{
					Argv:       []string{"agent", "read", "worker", "--source", "recent-unwrapped"},
					ArgvPrefix: true,
					Stdout:     reviewGuardComposerScreen(delivery.ComposedPrompt),
				})
				waitAt := platform.Now().Add(time.Minute)
				previousClock := platform.Now
				platform.Now = func() time.Time { return waitAt }
				defer func() { platform.Now = previousClock }()
				waitStatus := waitpkg.ProbeAgent(filepath.Join(g.f.state, "ws"), "worker", delivery.Report, g.f.config, g.f.env)
				after, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				if n := countDispatchCalls(after, "send-keys"); waitStatus != "not-received" || n != 0 {
					t.Fatalf("wait resumed the held review: status=%q send-keys=%d, want not-received and no Enter", waitStatus, n)
				}
				rawMark, markErr := os.ReadFile(filepath.Join(g.f.state, "ws", "wait", "worker.not-received"))
				if markErr != nil || !strings.Contains(string(rawMark), waitpkg.PromptHoldMarker) {
					t.Fatalf("the held review lost its hold token in the marker: %q, err=%v", rawMark, markErr)
				}
				if fields := strings.Fields(string(rawMark)); tc.noSeq && (len(fields) != 3 || fields[1] != "-") {
					t.Fatalf("held review without a sequence must write epoch, dash, and hold token, got %q", rawMark)
				}
				assertReviewGuardHeldMarker(t, g)
				for _, want := range []string{"the retry was suppressed, delivery stays unconfirmed", "may have arrived", "was not received after the review worktree guard"} {
					if !strings.Contains(stderr, want) {
						t.Fatalf("stderr %q lacks %q", stderr, want)
					}
				}
				if strings.Contains(stderr, "nothing was sent") || strings.Contains(stderr, "sat in the input box") {
					t.Fatalf("suppression must not claim a send state it did not perform: %q", stderr)
				}
			} else if code != 15 || !strings.Contains(stderr, "sat in the input box; sent Enter") {
				t.Fatalf("healthy control must send the Enter: code=%d out=%s stderr=%q", code, out, stderr)
			}
		})
	}
}

// TestReviewGuardSuppressesEnterOnComposerPath: the composed path reached
// the recognized composer after the arrival check. The guard re-probes
// before that second Enter too; the suppression leaves the typed text in the
// composer and the uncertain-delivery state untouched, while the healthy
// control sends the Enter.
func TestReviewGuardSuppressesEnterOnComposerPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lint    string
		dirtyAt int
		moveAt  int
		keys    int
	}{
		{name: "strict dirt suppresses the composer Enter", lint: "strict", dirtyAt: 2, keys: 0},
		{name: "clean control sends the composer Enter", lint: "strict", dirtyAt: 0, keys: 1},
		{name: "HEAD moving onto the declared Baseline suppresses the composer Enter", lint: "strict", moveAt: 2, keys: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newReviewGuardArrivalFixture(t)
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
			var rec *reviewGuardProbeRecorder
			if tc.moveAt != 0 {
				rec = installReviewGuardBaselineMoveSeam(t, g, tc.moveAt)
			} else {
				rec = installReviewGuardProbeSeam(t, g, tc.dirtyAt)
			}
			screenPath := holdReviewGuardComposedPath(t, g.f)
			screen := reviewGuardComposerScreen(screenPath)
			installReviewGuardScreenRules(t, g.f,
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, ArgvPrefix: true, Stdout: "boot\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 2, ArgvPrefix: true, Stdout: "boot redraw\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: screen},
				fakecli.Rule{Argv: []string{"agent", "send-keys", "worker", "enter"}, ArgvPrefix: true},
			)
			code, out, stderr := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			assertReviewGuardComposedPath(t, out, screenPath)
			calls, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := countDispatchCalls(calls, "send-keys"); got != tc.keys {
				t.Fatalf("send-keys calls=%d, want %d (stderr=%q)", got, tc.keys, stderr)
			}
			if rec.calls != 2 {
				t.Fatalf("probe calls=%d, want the pre-send recheck and the suppression probe", rec.calls)
			}
			if tc.keys == 0 {
				assertReviewGuardUncertainKept(t, g, code, stderr)
				assertReviewGuardHeldMarker(t, g)
				if !strings.Contains(stderr, "the retry was suppressed, delivery stays unconfirmed") || strings.Contains(stderr, "reached its input after the arrival check") {
					t.Fatalf("stderr %q, want the guard suppression without the Enter claim", stderr)
				}
			} else if code != 15 || !strings.Contains(stderr, "reached its input after the arrival check; sent Enter without resending") {
				t.Fatalf("healthy control must send the composer Enter: code=%d out=%s stderr=%q", code, out, stderr)
			}
		})
	}
}

// TestReviewGuardSuppressesLateDirtResend covers the retry-text branch: the
// composer is readable and empty and the arrival stayed unconfirmed, so the
// resend is the next submission. strict suppresses it and keeps the
// uncertain-delivery result; warn advises once and resends; off never
// probes the dirt and resends; a clean strict tree resends.
func TestReviewGuardSuppressesLateDirtResend(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lint       string
		dirtyAt    int
		moveAt     int
		equal      bool
		prompts    int
		dirtyLines int
		suppressed bool
		offClean   bool // the probe itself must return no dirt despite the dirty tree
	}{
		{name: "strict dirt suppresses the resend", lint: "strict", dirtyAt: 2, prompts: 1, dirtyLines: 1, suppressed: true},
		{name: "warn dirt resends with one notice", lint: "warn", dirtyAt: 2, prompts: 2, dirtyLines: 1},
		{name: "off never probes the dirt", lint: "off", dirtyAt: 2, prompts: 2, dirtyLines: 0, offClean: true},
		{name: "clean strict control resends", lint: "strict", dirtyAt: 0, prompts: 2, dirtyLines: 0},
		{name: "HEAD moving onto the declared Baseline suppresses the resend with lint off", lint: "off", moveAt: 2, equal: true, prompts: 1, dirtyLines: 0, suppressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newReviewGuardArrivalFixture(t,
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, ArgvPrefix: true, Stdout: "boot before\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 2, ArgvPrefix: true, Stdout: "boot redraw\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "›\n"},
				fakecli.Rule{Argv: []string{"agent", "send-keys", "worker", "enter"}, ArgvPrefix: true},
			)
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
			var rec *reviewGuardProbeRecorder
			if tc.moveAt != 0 {
				rec = installReviewGuardBaselineMoveSeam(t, g, tc.moveAt)
			} else {
				rec = installReviewGuardProbeSeam(t, g, tc.dirtyAt)
			}
			code, out, stderr := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			calls, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := countDispatchCalls(calls, "prompt"); got != tc.prompts {
				t.Fatalf("prompt attempts=%d, want %d (stderr=%q)", got, tc.prompts, stderr)
			}
			if got := countDispatchCalls(calls, "send-keys"); got != 0 {
				t.Fatalf("send-keys calls=%d, want none on this branch", got)
			}
			if n := strings.Count(stderr, "became dirty before submission"); n != tc.dirtyLines {
				t.Fatalf("late dirt notice printed %d times, want %d: %q", n, tc.dirtyLines, stderr)
			}
			if rec.calls != 2 {
				t.Fatalf("probe calls=%d, want the pre-send recheck and the suppression probe", rec.calls)
			}
			if tc.offClean && (rec.results[1][0] != "" || rec.results[1][1] != "") {
				t.Fatalf("off must not probe the dirt at this consumer: %+v", rec.results[1])
			}
			if tc.suppressed {
				assertReviewGuardUncertainKept(t, g, code, stderr)
				assertReviewGuardHeldMarker(t, g)
				wants := []string{"(brief_lint=strict): the retry was suppressed, delivery stays unconfirmed", "may have arrived", "was not received after the review worktree guard"}
				if tc.equal {
					wants = []string{"HEAD became the declared Baseline", "the retry was suppressed, delivery stays unconfirmed", "may have arrived", "was not received after the review worktree guard"}
				}
				for _, want := range wants {
					if !strings.Contains(stderr, want) {
						t.Fatalf("stderr %q lacks %q", stderr, want)
					}
				}
				if strings.Contains(stderr, "nothing was sent") || strings.Contains(stderr, "did not arrive; sending it once more") {
					t.Fatalf("suppression must not claim a send state it did not perform: %q", stderr)
				}
			} else if code != 15 {
				t.Fatalf("code=%d out=%s stderr=%q, want the not-received result", code, out, stderr)
			}
		})
	}
}

// TestReviewGuardCoreResendPreservesNoWaitCeiling is the orchestrator's
// host proof (t15jp/t15jt, /private/var/tmp/soho-guard-core-retry.Bokv4R):
// a first codex dispatch whose send was refused before writing reaches the
// readiness retry, and the re-probe consumes the remaining shared --no-wait
// budget. The retry must then not send: the shared exit 10 fires, the
// recovery restores the unsubmitted task, and the guard's own Git work is
// bounded by the remaining deadline (probe 1 carries it). The ceiling clock
// is faked, so this is the deterministic ceiling branch, not wall-clock
// coverage of the shared budget.
func TestReviewGuardCoreResendPreservesNoWaitCeiling(t *testing.T) {
	g := newReviewGuardFixture(t)
	firstResendPauses(t)
	f := newDispatchHcFixture(t, firstResendBaseRules(
		firstResendSendRule(1, 5, firstResendStarting),
		firstResendSendRule(2, 0, ""),
		firstResendReadRule("0", firstResendEmptyScreen),
		firstResendReadRule("40", ""),
	))
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
	writeRoleFixture(t, filepath.Join(f.env["SOHO_ROLES"], "reviewer.md"), "---\nname: Reviewer\nmode: read-only\n---\nRole body.\n")
	writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	clock := time.Unix(2_000_000_000, 0)
	originalNow := dispatchCeilingNow
	originalRecheck := reviewGuardRecheckProbe
	dispatchCeilingNow = func() time.Time { return clock }
	t.Cleanup(func() { dispatchCeilingNow, reviewGuardRecheckProbe = originalNow, originalRecheck })
	checks := 0
	var firstWithin time.Duration
	reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
		checks++
		if checks == 1 {
			firstWithin = within
		}
		if checks == 2 {
			clock = clock.Add(time.Hour)
		}
		return originalRecheck(finding, env, within)
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--role", "reviewer")
	sends := hcSends(f.hcCalls(t))
	if code != 10 || out != "" || checks != 2 || len(sends) != 1 || !strings.Contains(stderr, "--no-wait gave up") {
		t.Fatalf("expired recheck must prevent the Core retry: code=%d checks=%d sends=%d stdout=%q stderr=%q", code, checks, len(sends), out, stderr)
	}
	if firstWithin != 31*time.Second {
		t.Fatalf("the re-probe must carry the remaining ceiling (settle 20 + check 1 + margin 10), got %s", firstWithin)
	}
	for _, path := range []string{"task-report-worker.json", "last-report-worker"} {
		if _, err := os.Stat(filepath.Join(f.sd, path)); !os.IsNotExist(err) {
			t.Fatalf("abort must restore %s: %v", path, err)
		}
	}
}

// TestReviewGuardLegacySuppressionPastCeiling drives the two past-ceiling
// exits of the legacy suppression closure with the injected ceiling clock:
// the prompt sits recognized in the composer, the late recheck answers
// unknown (or reports warn-mode late dirt), and by then the shared --no-wait
// budget is past. Both exits must answer exit 15 with the shared ceiling
// diagnostic, one held marker, the initial prompt as the only send and no
// Enter — falling through instead would press the Enter the guard is holding.
func TestReviewGuardLegacySuppressionPastCeiling(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dirty bool
	}{
		{name: "unknown recheck past the ceiling holds the retry"},
		{name: "warn-mode late dirt past the ceiling holds the retry", dirty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newReviewGuardArrivalFixture(t)
			g.f.env["SOHO_BRIEF_LINT"] = "warn"
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
			clock := time.Now()
			originalNow := dispatchCeilingNow
			dispatchCeilingNow = func() time.Time { return clock }
			t.Cleanup(func() { dispatchCeilingNow = originalNow })
			original := reviewGuardRecheckProbe
			calls := 0
			reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
				calls++
				if calls == 2 {
					if tc.dirty {
						if err := os.WriteFile(filepath.Join(g.wt, "waited.txt"), []byte("x\n"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					clock = clock.Add(time.Hour)
				}
				return original(finding, env, within)
			}
			t.Cleanup(func() { reviewGuardRecheckProbe = original })
			screenPath := holdReviewGuardComposedPath(t, g.f)
			screen := reviewGuardComposerScreen(screenPath)
			installReviewGuardScreenRules(t, g.f,
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, ArgvPrefix: true, Stdout: "boot\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: screen},
				fakecli.Rule{Argv: []string{"agent", "send-keys", "worker", "enter"}, ArgvPrefix: true},
			)
			code, out, stderr := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			assertReviewGuardComposedPath(t, out, screenPath)
			if calls != 2 {
				t.Fatalf("probe calls=%d, want the pre-send recheck and the suppression probe", calls)
			}
			callsRead, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := countDispatchCalls(callsRead, "prompt"); got != 1 {
				t.Fatalf("prompt attempts=%d, want the single initial send", got)
			}
			if got := countDispatchCalls(callsRead, "send-keys"); got != 0 {
				t.Fatalf("send-keys calls=%d, want no Enter past the ceiling", got)
			}
			if n := strings.Count(stderr, "--no-wait gave up"); n != 1 || !strings.Contains(stderr, "the review worktree recheck") {
				t.Fatalf("ceiling diagnostic printed %d times or names another phase: %q", n, stderr)
			}
			if strings.Contains(stderr, "sent Enter") {
				t.Fatalf("past-ceiling exit must not claim an Enter it did not send: %q", stderr)
			}
			if tc.dirty {
				if n := strings.Count(stderr, "became dirty before submission"); n != 1 {
					t.Fatalf("late dirt notice printed %d times, want exactly 1: %q", n, stderr)
				}
			}
			assertReviewGuardUncertainKept(t, g, code, stderr)
			assertReviewGuardHeldMarker(t, g)
			_ = out
		})
	}
}

// TestReviewGuardBlockingDispatchProbeWindow proves the no-ceiling half of
// the send-boundary window mapping on the ordinary blocking route (no
// --no-wait, the documented default): the late guard is handed the default
// (0) probe budget, and a tree that moved onto its declared Baseline before
// that boundary still refuses with exit 2 and the restoration the other
// late refusals perform.
func TestReviewGuardBlockingDispatchProbeWindow(t *testing.T) {
	t.Run("clean tree probes with the default budget and sends", func(t *testing.T) {
		g := newReviewGuardArrivalFixture(t)
		g.f.env["SOHO_BRIEF_LINT"] = "strict"
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
		rec := installReviewGuardProbeSeam(t, g, 0)
		code, out, stderr := g.f.run(t, "worker", g.f.brief, "--role", "reviewer")
		if rec.calls != 1 {
			t.Fatalf("recheck calls=%d, want the single pre-send recheck of the blocking route (code=%d stderr=%q)", rec.calls, code, stderr)
		}
		if rec.withins[0] != 0 {
			t.Fatalf("a blocking dispatch must hand the late guard the default (0) probe budget, got %s", rec.withins[0])
		}
		calls, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 1 {
			t.Fatalf("prompt attempts=%d, want the guarded send to go out (code=%d stderr=%q)", got, code, stderr)
		}
		if code != 15 {
			t.Fatalf("code=%d, want the uncertain-delivery result these arrival rules produce: out=%s stderr=%q", code, out, stderr)
		}
	})
	t.Run("a tree moved onto the Baseline refuses at the blocking send boundary", func(t *testing.T) {
		g := newReviewGuardArrivalFixture(t)
		g.f.env["SOHO_BRIEF_LINT"] = "strict"
		writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
		rec := installReviewGuardBaselineMoveSeam(t, g, 1)
		code, out, stderr := g.f.run(t, "worker", g.f.brief, "--role", "reviewer")
		if rec.calls != 1 || rec.withins[0] != 0 {
			t.Fatalf("recheck calls=%d within=%v, want one call with the default budget", rec.calls, rec.withins)
		}
		if code != 2 {
			t.Fatalf("the blocking route must refuse the moved tree: code=%d out=%s stderr=%q", code, out, stderr)
		}
		for _, want := range []string{"HEAD became the declared Baseline", "while dispatch waited", "the task state was restored", "nothing was sent"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr %q lacks %q", stderr, want)
			}
		}
		calls, err := fakecli.ReadCalls(filepath.Join(g.f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 0 {
			t.Fatalf("prompt attempts=%d, want the refused send never sent", got)
		}
		for _, name := range []string{"task-report-worker.json", "last-report-worker"} {
			if _, err := os.Stat(filepath.Join(g.f.state, "ws", name)); !os.IsNotExist(err) {
				t.Fatalf("refused blocking dispatch kept %s: %v", name, err)
			}
		}
	})
}

// TestReviewGuardProbeWindowCeilingMapping pins the three branches of the
// shared-ceiling window mapping directly, with the ceiling clock injected:
// no budget keeps the default probe bound (0), a live deadline hands over
// the remaining window exactly, and a reached ceiling skips the probes (-1)
// because the caller's ceiling.answer bounds the expired case.
func TestReviewGuardProbeWindowCeilingMapping(t *testing.T) {
	if got := reviewGuardProbeWindow(nil); got != 0 {
		t.Fatalf("no ceiling must keep the default probe budget (0), got %s", got)
	}
	clock := time.Unix(1_900_000_000, 0)
	original := dispatchCeilingNow
	dispatchCeilingNow = func() time.Time { return clock }
	t.Cleanup(func() { dispatchCeilingNow = original })
	b := newDispatchWaitBudget(20, 1, "worker", nil)
	if got := reviewGuardProbeWindow(b); got != b.total {
		t.Fatalf("a live ceiling must hand over the remaining window exactly: got %s want %s", got, b.total)
	}
	clock = clock.Add(b.total)
	if got := reviewGuardProbeWindow(b); got != -1 {
		t.Fatalf("a reached ceiling must skip the probes (-1), got %s", got)
	}
}

// commitAhead moves the main line past the branch point of the declared
// worktree and returns the new tip: a Baseline the branch does not contain.
func (g *reviewGuardFixture) commitAhead(t *testing.T) string {
	t.Helper()
	ahead := filepath.Join(t.TempDir(), "ahead")
	g.git(t, g.wt, "worktree", "add", "-q", "-b", "ahead", ahead, g.base)
	g.git(t, ahead, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "release work")
	return "ahead"
}

const reviewGuardNotAncestor = "which is not an ancestor of HEAD"

func TestReviewGuardBaselineAncestryModes(t *testing.T) {
	for _, tc := range []struct {
		lint          string
		code, notices int
	}{{"warn", 0, 1}, {"strict", 2, 1}, {"off", 0, 0}} {
		t.Run(tc.lint, func(t *testing.T) {
			g := newReviewGuardFixture(t)
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.commitAhead(t))+reviewGuardBodySections)
			code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			if code != tc.code || strings.Count(msg, reviewGuardNotAncestor) != tc.notices {
				t.Fatalf("code=%d out=%s msg=%q, want code %d and %d notices", code, out, msg, tc.code, tc.notices)
			}
			if tc.notices == 1 && (!strings.Contains(msg, "`Baseline: "+g.base+"`") || strings.Count(msg, "if the branch was rebased, the right Baseline is the commit that it starts from now") != 1) {
				t.Fatalf("msg %q does not name the merge base %s and the rebase case once", msg, g.base)
			}
			if tc.code == 2 {
				if !strings.Contains(msg, "(brief_lint=strict)") {
					t.Fatalf("msg %q does not name the mode", msg)
				}
				assertRoleNoSend(t, g.f)
				return
			}
			assertReviewGuardSent(t, g.f)
		})
	}
}

// The branch is rebased while dispatch waits: the Baseline was its parent at
// the guard point and is gone from its history at the send.
func TestReviewGuardBaselineAncestryRecheck(t *testing.T) {
	for _, tc := range []struct {
		lint                   string
		code, notices, prompts int
	}{{"warn", 0, 1, 1}, {"strict", 2, 1, 0}, {"off", 0, 0, 1}} {
		t.Run(tc.lint, func(t *testing.T) {
			g := newReviewGuardFixture(t)
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			g.git(t, g.wt, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "third")
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
			original := reviewGuardRecheckProbe
			reviewGuardRecheckProbe = func(f dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
				g.git(t, g.wt, "reset", "-q", "--hard", g.base)
				g.git(t, g.wt, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "rebased")
				return original(f, env, within)
			}
			t.Cleanup(func() { reviewGuardRecheckProbe = original })
			code, out, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--when-idle", "--role", "reviewer")
			if code != tc.code || strings.Count(msg, reviewGuardNotAncestor) != tc.notices || reviewGuardPromptCalls(t, g.f) != tc.prompts {
				t.Fatalf("code=%d out=%s msg=%q, want code %d, %d notices and %d prompts", code, out, msg, tc.code, tc.notices, tc.prompts)
			}
			if tc.notices == 1 && !strings.Contains(msg, "`Baseline: "+g.base+"`") {
				t.Fatalf("msg %q does not name the merge base", msg)
			}
			if tc.code == 2 {
				for _, name := range []string{"task-report-worker.json", "last-report-worker"} {
					if _, err := os.Stat(filepath.Join(g.f.state, "ws", name)); !os.IsNotExist(err) {
						t.Fatalf("refused recheck kept %s: %v", name, err)
					}
				}
			}
		})
	}
}

// The rebase lands between the first send and its resend: strict suppresses
// the resend and claims nothing about the first send.
func TestReviewGuardBaselineAncestrySuppressesResend(t *testing.T) {
	for _, tc := range []struct {
		lint             string
		prompts, notices int
	}{{"strict", 1, 1}, {"warn", 2, 1}} {
		t.Run(tc.lint, func(t *testing.T) {
			g := newReviewGuardArrivalFixture(t,
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, ArgvPrefix: true, Stdout: "boot before\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 2, ArgvPrefix: true, Stdout: "boot redraw\n"},
				fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "›\n"},
			)
			g.f.env["SOHO_BRIEF_LINT"] = tc.lint
			baseline := g.commitAhead(t)
			g.git(t, g.wt, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "-q", "--no-ff", "-m", "merge release", baseline)
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, baseline)+reviewGuardBodySections)
			original, calls := reviewGuardRecheckProbe, 0
			reviewGuardRecheckProbe = func(f dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
				if calls++; calls == 2 {
					g.git(t, g.wt, "reset", "-q", "--hard", g.head)
				}
				return original(f, env, within)
			}
			t.Cleanup(func() { reviewGuardRecheckProbe = original })
			code, _, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			if got := reviewGuardPromptCalls(t, g.f); got != tc.prompts || code != 15 || calls != 2 || strings.Count(msg, reviewGuardNotAncestor) != tc.notices {
				t.Fatalf("prompts=%d code=%d probes=%d msg=%q", got, code, calls, msg)
			}
			if tc.lint == "strict" {
				assertReviewGuardUncertainKept(t, g, code, msg)
				assertReviewGuardHeldMarker(t, g)
				if !strings.Contains(msg, "the retry was suppressed, delivery stays unconfirmed") || strings.Contains(msg, "nothing was sent") {
					t.Fatalf("msg %q", msg)
				}
			}
		})
	}
}

func TestReviewGuardBaselineAncestryLintCommand(t *testing.T) {
	g := newReviewGuardFixture(t)
	g.f.env["SOHO_BRIEF_LINT"] = "warn"
	ahead := g.commitAhead(t)
	for _, tc := range []struct {
		name, baseline string
		args           []string
		notices        int
	}{
		{"reviewer", ahead, []string{"--role", "reviewer"}, 1},
		{"no role", ahead, nil, 1},
		{"an ancestor", g.base, []string{"--role", "reviewer"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, tc.baseline)+reviewGuardBodySections)
			code, out, msg := runIn(t, append([]string{"lint", g.f.brief}, tc.args...), g.f.env, g.f.root)
			if strings.Count(msg, reviewGuardNotAncestor) != tc.notices || strings.Count(msg, "`Baseline: "+g.base+"`") != tc.notices || code != tc.notices {
				t.Fatalf("code=%d out=%s msg=%q, want %d notices", code, out, msg, tc.notices)
			}
		})
	}
}

// rebaseAt rebases the declared worktree inside the numbered recheck, so the
// Baseline g.head, an ancestor until then, leaves its history. after runs in
// the same recheck, once the first probes have answered.
func (g *reviewGuardFixture) rebaseAt(t *testing.T, at int, after func()) *int {
	t.Helper()
	commit := func(subject string) {
		g.git(t, g.wt, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", subject)
	}
	commit("third")
	calls, original := new(int), reviewGuardRecheckProbe
	reviewGuardRecheckProbe = func(f dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
		*calls++
		if *calls != at {
			return original(f, env, within)
		}
		g.git(t, g.wt, "reset", "-q", "--hard", g.base)
		commit("rebased")
		equal, dirty := original(f, env, within)
		after()
		return equal, dirty
	}
	t.Cleanup(func() { reviewGuardRecheckProbe = original })
	return calls
}

// Under warn, what the first send boundary reported is not repeated by the
// boundary of the busy retry on native Core.
func TestReviewGuardRecheckReportsOnceAcrossCoreRetry(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		args       []string
	}{{"retry after idle", "", nil}, {"queued retry", "claude", []string{"--queue"}}} {
		t.Run(tc.name, func(t *testing.T) {
			g := newReviewGuardFixture(t)
			f := newDispatchHcFixture(t, firstResendBaseRules(firstResendSendRule(1, 10, firstResendMismatch), firstResendSendRule(2, 0, "")))
			if tc.kind != "" {
				f.setKind(t, tc.kind)
			}
			f.env["PATH"] = f.bin + string(os.PathListSeparator) + testenv.HostPath()
			f.env["SOHO_BRIEF_LINT"] = "warn"
			writeRoleFixture(t, filepath.Join(f.env["SOHO_ROLES"], "reviewer.md"), "---\nname: Reviewer\nmode: read-only\n---\nRole body.\n")
			writeRoleFixture(t, f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
			calls := g.rebaseAt(t, 1, func() {})
			rebase := reviewGuardRecheckProbe
			reviewGuardRecheckProbe = func(finding dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
				if err := os.WriteFile(filepath.Join(g.wt, "waited.txt"), []byte("x\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return rebase(finding, env, within)
			}
			code, _, msg := f.run(t, append([]string{"worker", f.brief, "--no-wait", "--role", "reviewer"}, tc.args...)...)
			sends := len(hcSends(f.hcCalls(t)))
			if *calls != 2 || sends != 2 {
				t.Fatalf("code=%d probes=%d sends=%d, want both boundaries reached: %q", code, *calls, sends, msg)
			}
			for _, notice := range []string{reviewGuardNotAncestor, "became dirty before submission"} {
				if n := strings.Count(msg, notice); n != 1 {
					t.Fatalf("%q printed %d times, want 1: %q", notice, n, msg)
				}
			}
		})
	}
}

// legacyResendFixture is a legacy worker whose first prompt never proves its
// arrival and whose composer stays empty, so dispatch reaches its one resend.
func legacyResendFixture(t *testing.T) *reviewGuardFixture {
	t.Helper()
	g := newReviewGuardArrivalFixture(t,
		fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, ArgvPrefix: true, Stdout: "boot before\n"},
		fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 2, ArgvPrefix: true, Stdout: "boot redraw\n"},
		fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "›\n"},
	)
	g.f.env["SOHO_BRIEF_LINT"] = "warn"
	writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.head)+reviewGuardBodySections)
	return g
}

// Legacy dispatch sends at most twice: the first send and one resend. The
// notice of the first boundary is not repeated at the second.
func TestReviewGuardBaselineAncestryReportsOnceAcrossLegacyResend(t *testing.T) {
	g := legacyResendFixture(t)
	calls := g.rebaseAt(t, 1, func() {})
	code, _, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
	if got := reviewGuardPromptCalls(t, g.f); got != 2 || *calls != 2 || code != 15 || strings.Count(msg, reviewGuardNotAncestor) != 1 {
		t.Fatalf("prompts=%d probes=%d code=%d msg=%q, want two sends and one notice", got, *calls, code, msg)
	}
}

// The ancestry recheck takes the time left in the --no-wait ceiling, not the
// default window. The injected clock spends the ceiling after the first
// probes, so the ancestry probe must not start at either boundary.
func TestReviewGuardBaselineAncestryRecheckUsesTimeLeft(t *testing.T) {
	for _, tc := range []struct {
		name              string
		at, code, prompts int
		expires           bool
	}{
		{"before the first send", 1, 10, 0, true},
		{"before the resend", 2, 15, 1, true},
		{"control: time left before the resend", 2, 15, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := legacyResendFixture(t)
			clock, originalNow := time.Now(), dispatchCeilingNow
			dispatchCeilingNow = func() time.Time { return clock }
			t.Cleanup(func() { dispatchCeilingNow = originalNow })
			calls := g.rebaseAt(t, tc.at, func() {
				if tc.expires {
					clock = clock.Add(time.Hour)
				}
			})
			code, _, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--role", "reviewer")
			notices := 1
			if tc.expires {
				notices = 0
			}
			if got := reviewGuardPromptCalls(t, g.f); got != tc.prompts || *calls != tc.at || code != tc.code || strings.Count(msg, reviewGuardNotAncestor) != notices {
				t.Fatalf("prompts=%d probes=%d code=%d msg=%q, want %d prompts, code %d and %d notices", got, *calls, code, msg, tc.prompts, tc.code, notices)
			}
		})
	}
}
