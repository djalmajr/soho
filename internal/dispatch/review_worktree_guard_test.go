package dispatch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// reviewGuardTree returns a linked worktree whose branch carries two commits:
// first (the baseline candidate) and second (its HEAD), so a declared
// Baseline of first is a distinct, resolvable ref while the tree is clean.
func reviewGuardTree(t *testing.T, env platform.Env) (tree, first, head string) {
	t.Helper()
	main := repoTestInit(t, env)
	// The fixture's own path constraint, kept inside the fixture: a 139-byte
	// ref name under a deep Windows temp root passes MAX_PATH and git refuses
	// the write with "Filename too long" unless the repository enables long
	// paths. The fixture turns it on in its repo config (shared by its linked
	// worktree and read by every later git call, the guard's own probes
	// included); a no-op elsewhere, so nobody must shorten TMP or set a
	// global git config.
	repoTestGit(t, env, main, "config", "core.longpaths", "true")
	if err := os.WriteFile(filepath.Join(main, ".gitignore"), []byte("ignored.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoTestGit(t, env, main, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "add", "-A")
	repoTestGit(t, env, main, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "first")
	first = strings.TrimSpace(repoTestGitOut(t, env, main, "rev-parse", "HEAD"))
	tree = filepath.Join(t.TempDir(), "wt")
	repoTestGit(t, env, main, "worktree", "add", "-q", "-b", "wt", tree)
	repoTestGit(t, env, tree, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "second")
	head = strings.TrimSpace(repoTestGitOut(t, env, tree, "rev-parse", "HEAD"))
	return tree, first, head
}

func repoTestGitOut(t *testing.T, env platform.Env, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, env.List()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %q in %q: %v", args, dir, err)
	}
	return string(out)
}

func reviewGuardBrief(tree, baseline string) string {
	body := "Type: review\nWorktree: `" + tree + "`\n"
	if baseline != "" {
		body += "Baseline: `" + baseline + "`\n"
	}
	return body
}

func TestReviewGuardRoleSet(t *testing.T) {
	for role, want := range map[string]bool{
		"reviewer": true, "security-reviewer": true, "validator": true,
		"ui-reviewer": false, "inspector": false, "implementer": false, "scouter": false, "": false,
		"reviewerx": false, "reviewer security-reviewer": false,
	} {
		if got := reviewGuardRole(role); got != want {
			t.Fatalf("reviewGuardRole(%q) = %v, want %v", role, got, want)
		}
	}
}

func TestReviewGuardBaselineEquality(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, head := reviewGuardTree(t, env)
	t.Run("declared HEAD equals the worktree HEAD: refuse under every mode", func(t *testing.T) {
		for _, mode := range []string{"off", "warn", "strict"} {
			f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, head), "", "reviewer", mode, env)
			if !f.Applicable || f.EqualMessage == "" {
				t.Fatalf("mode %s: not refused: %+v", mode, f)
			}
			for _, want := range []string{"declares Worktree:", tree, "Baseline", head, "commit the change", "nothing was sent"} {
				if !strings.Contains(f.EqualMessage, want) {
					t.Fatalf("mode %s: message %q lacks %q", mode, f.EqualMessage, want)
				}
			}
		}
	})
	t.Run("distinct HEAD is allowed", func(t *testing.T) {
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "security-reviewer", "warn", env)
		if !f.Applicable || f.EqualMessage != "" || f.DirtyMessage != "" || f.Baseline != first {
			t.Fatalf("clean distinct HEAD: %+v", f)
		}
	})
	t.Run("named refs git accepts decide, unicode and length included", func(t *testing.T) {
		unicode := "café-réview-baseline"
		wide := "复审基线"
		long := strings.Repeat("wt-guard-", 16) + "end" // 139 bytes: over any local length gate
		for _, name := range []string{unicode, wide, long} {
			repoTestGit(t, env, tree, "branch", name, head)
		}
		repoTestGit(t, env, tree, "branch", "guard-control", first)
		t.Cleanup(func() {
			repoTestGit(t, env, tree, "branch", "-D", unicode, wide, long, "guard-control")
		})
		for _, ref := range []string{unicode, wide, long, "refs/heads/" + unicode} {
			f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, ref), "", "reviewer", "warn", env)
			if !f.Applicable || f.EqualMessage == "" {
				t.Fatalf("Baseline: %q must resolve onto the worktree HEAD and refuse: %+v", ref, f)
			}
		}
		// The control proves the resolver is not refusing everything: a
		// valid named ref for a distinct commit still allows the dispatch.
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, "refs/heads/guard-control"), "", "reviewer", "warn", env)
		if !f.Applicable || f.EqualMessage != "" {
			t.Fatalf("a valid independent ref must not refuse: %+v", f)
		}
	})
	t.Run("symbolic ref resolves", func(t *testing.T) {
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, "HEAD"), "", "validator", "warn", env)
		if !f.Applicable || f.EqualMessage == "" {
			t.Fatalf("Baseline: HEAD must resolve to HEAD itself and refuse: %+v", f)
		}
	})
	t.Run("equality has precedence over dirt", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(tree, "new.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(filepath.Join(tree, "new.txt"))
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, head), "", "reviewer", "strict", env)
		if f.EqualMessage == "" || f.DirtyMessage != "" {
			t.Fatalf("the equality refusal must stand alone: %+v", f)
		}
	})
}

func TestReviewGuardDirtyProbe(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, _ := reviewGuardTree(t, env)
	for _, tc := range []struct {
		name   string
		change func()
		dirty  bool
	}{
		{name: "clean control", change: func() {}, dirty: false},
		{name: "ignored file stays clean", change: func() { writeFileAt(t, tree, "ignored.txt", "not ignored by git\n") }, dirty: false},
		{name: "untracked", change: func() { writeFileAt(t, tree, "new.txt", "x\n") }, dirty: true},
		{name: "unstaged", change: func() { writeFileAt(t, tree, "a.txt", "two\n") }, dirty: true},
		{name: "staged", change: func() { writeFileAt(t, tree, "s.txt", "y\n"); repoTestGit(t, env, tree, "add", "s.txt") }, dirty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "warn", env)
			if !f.Applicable || f.EqualMessage != "" {
				t.Fatalf("guard point refused before the dirty check: %+v", f)
			}
			if got := f.DirtyMessage != ""; got != tc.dirty {
				t.Fatalf("dirty=%v, want %v (message %q)", got, tc.dirty, f.DirtyMessage)
			}
			if tc.dirty {
				for _, want := range []string{"staged, unstaged or untracked", tree, "commit the change"} {
					if !strings.Contains(f.DirtyMessage, want) {
						t.Fatalf("message %q lacks %q", f.DirtyMessage, want)
					}
				}
			}
			repoTestGit(t, env, tree, "reset", "-q")
			for _, name := range []string{"new.txt", "s.txt", "ignored.txt"} {
				_ = os.Remove(filepath.Join(tree, name))
			}
			writeFileAt(t, tree, "a.txt", "one\n")
			if out := strings.TrimSpace(repoTestGitOut(t, env, tree, "status", "--porcelain")); out != "" {
				t.Fatalf("fixture cleanup left %s", out)
			}
		})
	}
	t.Run("mode off skips the dirty probe", func(t *testing.T) {
		writeFileAt(t, tree, "new.txt", "x\n")
		defer os.Remove(filepath.Join(tree, "new.txt"))
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "off", env)
		if !f.Applicable || f.EqualMessage != "" || f.DirtyMessage != "" {
			t.Fatalf("off must neither refuse nor warn about dirt: %+v", f)
		}
	})
}

func writeFileAt(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReviewGuardScopeAndUnknown(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, head := reviewGuardTree(t, env)
	nongit := t.TempDir()
	empty := repoTestInit(t, env)
	missing := filepath.Join(t.TempDir(), "gone")
	for _, tc := range []struct {
		name, body, inherited, role string
		applicable                  bool
		equal, dirty                bool
	}{
		{name: "out-of-scope role", body: reviewGuardBrief(tree, head), role: "inspector", applicable: false},
		{name: "no Worktree line", body: "Type: review\nBaseline: `" + head + "`\n", role: "reviewer", applicable: false},
		{name: "relative Worktree", body: "Type: review\nWorktree: wt\nBaseline: `" + head + "`\n", role: "reviewer", applicable: false},
		{name: "unclosed backtick", body: "Type: review\nWorktree: `" + tree + "\nBaseline: `" + head + "`\n", role: "reviewer", applicable: false},
		{name: "stale explicit tree is never inherited around", body: reviewGuardBrief(missing, head), inherited: reviewGuardBrief(tree, head), role: "reviewer", applicable: false},
		{name: "non-git tree is unknown, not equal", body: reviewGuardBrief(nongit, "main"), role: "reviewer", applicable: true},
		{name: "empty repository is unknown", body: reviewGuardBrief(empty, "HEAD"), role: "validator", applicable: true},
		{name: "missing Baseline on a clean tree allows", body: reviewGuardBrief(tree, ""), role: "reviewer", applicable: true},
		{name: "unresolvable Baseline is unknown", body: reviewGuardBrief(tree, "refs/heads/no-such-branch-anywhere"), role: "security-reviewer", applicable: true},
		{name: "hostile leading-dash operand", body: reviewGuardBrief(tree, "-b"), role: "reviewer", applicable: true},
		{name: "hostile double-dash operand", body: reviewGuardBrief(tree, "--"), role: "reviewer", applicable: true},
		{name: "past-history ref stays unknown", body: reviewGuardBrief(tree, first[:7]+"~9"), role: "reviewer", applicable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ReviewWorktreeGuard("brief.md", tc.body, tc.inherited, tc.role, "warn", env)
			if f.Applicable != tc.applicable {
				t.Fatalf("applicable=%v, want %v: %+v", f.Applicable, tc.applicable, f)
			}
			if !tc.applicable {
				if f.EqualMessage != "" || f.DirtyMessage != "" || f.Tree != "" {
					t.Fatalf("unapplicable finding carries state: %+v", f)
				}
				return
			}
			if got := f.EqualMessage != ""; got != tc.equal {
				t.Fatalf("equal=%v, want %v: %q", got, tc.equal, f.EqualMessage)
			}
			if got := f.DirtyMessage != ""; got != tc.dirty {
				t.Fatalf("dirty=%v, want %v: %q", got, tc.dirty, f.DirtyMessage)
			}
		})
	}
	t.Run("git without the binary is unknown", func(t *testing.T) {
		noGit := platform.Env{"PATH": t.TempDir()}
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, head), "", "reviewer", "warn", noGit)
		if !f.Applicable || f.EqualMessage != "" || f.DirtyMessage != "" {
			t.Fatalf("a missing git must keep admission behavior: %+v", f)
		}
	})
	t.Run("a git answering non-hex with status 0 is unknown, never equal", func(t *testing.T) {
		// The hex gate is the last thing between a git wrapper that exits 0
		// with odd stdout and a spurious equality refusal: the answer must
		// not produce the refusal, and under strict it must not refuse the
		// dispatch either. The args log keeps the read-only operand handling
		// visible: every probe names the tree with -C and rev-parse crosses
		// the ref as one operand after --end-of-options.
		bin := t.TempDir()
		oddGit := reviewGuardFakeGit(t, bin,
			fakecli.Rule{Argv: []string{"-C", tree, "rev-parse", "--verify", "--end-of-options"}, Stdout: "not-a-commit\n"},
			fakecli.Rule{Argv: []string{"-C", tree, "status", "--porcelain", "-z", "--untracked-files=normal"}},
		)
		f := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, head), "", "reviewer", "strict", oddGit)
		if !f.Applicable || f.EqualMessage != "" || f.DirtyMessage != "" {
			t.Fatalf("a zero-status non-hex answer must stay unknown (no equality refusal, clean status answer): %+v", f)
		}
		calls, err := fakecli.ReadCalls(filepath.Join(bin, "git.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 3 {
			t.Fatalf("probe calls=%v, want two rev-parse probes and one status probe", calls)
		}
		for _, c := range calls {
			at := -1
			for i := 0; i+1 < len(c.Argv); i++ {
				if c.Argv[i] == "-C" && c.Argv[i+1] == tree {
					at = i + 2
					break
				}
			}
			if at < 0 {
				t.Fatalf("probe %q does not name the declared tree with -C", c.Argv)
			}
			rest := c.Argv[at:]
			switch {
			case len(rest) == 4 && rest[0] == "rev-parse" && rest[1] == "--verify" && rest[2] == "--end-of-options" &&
				(rest[3] == "HEAD^{commit}" || rest[3] == head+"^{commit}"):
			case len(rest) == 4 && rest[0] == "status" && rest[1] == "--porcelain" && rest[2] == "-z" && rest[3] == "--untracked-files=normal":
			default:
				t.Fatalf("probe %q is not a read-only rev-parse/status call", c.Argv)
			}
		}
	})
	t.Run("an empty ref is unknown before any probe", func(t *testing.T) {
		// A git that answers every call with a valid commit id resolves
		// anything Git is asked about: only the local empty-ref guard can
		// keep resolveCommitObject("", …) from reporting a resolved id.
		bin := t.TempDir()
		everyGit := reviewGuardFakeGit(t, bin, fakecli.Rule{AnyArgs: true, Stdout: head + "\n"})
		if id, ok := resolveCommitObject(everyGit, tree, ""); ok || id != "" {
			t.Fatalf("an empty ref must be unknown without a probe: id=%q ok=%v", id, ok)
		}
		if n := reviewGuardFakeStarts(t, bin); n != 0 {
			t.Fatalf("an empty ref started %d git processes, want none before any probe", n)
		}
		if id, ok := resolveCommitObject(everyGit, tree, "HEAD"); !ok || id != head {
			t.Fatalf("control: the same fake must resolve HEAD: id=%q ok=%v", id, ok)
		}
	})
}

func TestReviewGuardAmendmentInheritance(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, head := reviewGuardTree(t, env)
	t.Run("amendment without its own lines inherits the review scope", func(t *testing.T) {
		f := ReviewWorktreeGuard("amend.md", "# Amendment\nLook again.\n", reviewGuardBrief(tree, head), "reviewer", "warn", env)
		if !f.Applicable || f.Tree != tree || f.EqualMessage == "" {
			t.Fatalf("the amendment must inherit the tree and the equal baseline: %+v", f)
		}
	})
	t.Run("own declarations win", func(t *testing.T) {
		f := ReviewWorktreeGuard("amend.md", reviewGuardBrief(tree, first), reviewGuardBrief(tree, head), "reviewer", "warn", env)
		if !f.Applicable || f.EqualMessage != "" || f.Baseline != first {
			t.Fatalf("the amendment's own Baseline must decide: %+v", f)
		}
	})
	t.Run("empty own value falls through to the inherited one", func(t *testing.T) {
		f := ReviewWorktreeGuard("amend.md", reviewGuardBrief(tree, "")+"Baseline:\n", reviewGuardBrief(tree, head), "validator", "warn", env)
		if !f.Applicable || f.EqualMessage == "" {
			t.Fatalf("an empty own Baseline must fall through to the inherited value: %+v", f)
		}
	})
	t.Run("an explicit tree that no longer exists is not inherited around", func(t *testing.T) {
		f := ReviewWorktreeGuard("amend.md", reviewGuardBrief(filepath.Join(t.TempDir(), "gone"), ""), reviewGuardBrief(tree, head), "reviewer", "warn", env)
		if f.Applicable || f.EqualMessage != "" || f.DirtyMessage != "" {
			t.Fatalf("ComposeAmendment keeps the explicit stale Worktree line, so the guard must not inherit the original's tree: %+v", f)
		}
	})
	t.Run("own tree without a baseline is unknown but still dirt-checked", func(t *testing.T) {
		writeFileAt(t, tree, "new.txt", "x\n")
		defer os.Remove(filepath.Join(tree, "new.txt"))
		f := ReviewWorktreeGuard("amend.md", reviewGuardBrief(tree, ""), "Worktree: `/no/such/tree`", "reviewer", "warn", env)
		if !f.Applicable || f.EqualMessage != "" || f.DirtyMessage == "" {
			t.Fatalf("missing Baseline must keep the dirty check: %+v", f)
		}
	})
}

func TestReviewGuardRecheck(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, head := reviewGuardTree(t, env)
	allow := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "warn", env)
	if !allow.Applicable || allow.EqualMessage != "" {
		t.Fatalf("the recheck fixture must start allowed: %+v", allow)
	}
	t.Run("tree moving onto the baseline is refused by the recheck", func(t *testing.T) {
		repoTestGit(t, env, tree, "reset", "--hard", first)
		t.Cleanup(func() { repoTestGit(t, env, tree, "reset", "--hard", head) })
		equal, dirty := allow.Recheck(env)
		if equal == "" || dirty != "" {
			t.Fatalf("recheck missed the move: %q %q", equal, dirty)
		}
		for _, want := range []string{"while dispatch waited", "the task state was restored", "nothing was sent"} {
			if !strings.Contains(equal, want) {
				t.Fatalf("recheck message %q lacks %q", equal, want)
			}
		}
	})
	allow = ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "warn", env)
	strict := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "strict", env)
	off := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "off", env)
	alreadyWarned := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "warn", env)
	alreadyWarned.DirtyMessage = "reported at the guard point"
	t.Run("dirt during the wait is reported once for the caller to police", func(t *testing.T) {
		writeFileAt(t, tree, "waited.txt", "x\n")
		t.Cleanup(func() { _ = os.Remove(filepath.Join(tree, "waited.txt")) })
		equal, dirty := allow.Recheck(env)
		if equal != "" || !strings.Contains(dirty, "became dirty before submission") {
			t.Fatalf("a clean-at-guard-point tree that turns dirty must be reported for the send-boundary notice: %q %q", equal, dirty)
		}
		if equal, dirty := strict.Recheck(env); equal != "" || dirty == "" {
			t.Fatalf("strict mode refuses the same report: %q %q", equal, dirty)
		}
		if equal, dirty := off.Recheck(env); equal != "" || dirty != "" {
			t.Fatalf("off must not probe at all: %q %q", equal, dirty)
		}
		if equal, dirty := alreadyWarned.Recheck(env); equal != "" || dirty != "" {
			t.Fatalf("an already-warned dirty must not duplicate: %q %q", equal, dirty)
		}
	})
	t.Run("unapplicable findings never re-probe", func(t *testing.T) {
		na := ReviewWorktreeGuard("brief.md", "Type: review\n", "", "implementer", "strict", env)
		if equal, dirty := na.Recheck(env); equal != "" || dirty != "" {
			t.Fatalf("unapplicable recheck must be empty: %q %q", equal, dirty)
		}
	})
	t.Run("unknown baseline stays allowed", func(t *testing.T) {
		unknown := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, "-b"), "", "reviewer", "warn", env)
		if equal, dirty := unknown.Recheck(env); equal != "" || dirty != "" {
			t.Fatalf("an unresolved baseline never proves equality on recheck: %q %q", equal, dirty)
		}
	})
}

// reviewGuardFakeGit installs a re-executed Go fake as `git` in bin and
// returns the environment that finds it: the fake waits in its own process
// (fakecli delays), records every start before its own delay, and needs no
// shell. Rules are written for the caller's arguments; the fixed global
// arguments the runner puts in front of them are added here, and matching
// is by prefix so the ref operand may follow.
func reviewGuardFakeGit(t *testing.T, bin string, rules ...fakecli.Rule) platform.Env {
	t.Helper()
	prefix := []string{"--no-pager", "--literal-pathspecs", "-c", "color.ui=false"}
	full := make([]fakecli.Rule, 0, len(rules))
	for _, rule := range rules {
		rule.Argv = append(append([]string{}, prefix...), rule.Argv...)
		rule.ArgvPrefix = true
		full = append(full, rule)
	}
	if _, err := fakecli.Install(t, bin, "git", full); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	for _, entry := range fakecli.Env([]string{}, bin) {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env
}

// reviewGuardFakeStarts counts the starts the fake recorded; a start is
// recorded before any delay or rule output, so a call cut off mid-delay
// still counts as a process that ran.
func reviewGuardFakeStarts(t *testing.T, bin string) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "git.calls.jsonl"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(calls)
}

// TestReviewGuardProbeBound proves the probe-bound arithmetic of a shared
// recheck deadline: no deadline keeps the default five-second cap (0), a
// passed deadline skips the probe (-1, answered like any timed-out probe),
// and a live short deadline shortens the bound to the time it leaves
// instead of restoring the standard cap.
func TestReviewGuardProbeBound(t *testing.T) {
	if got := probeBound(time.Time{}); got != 0 {
		t.Fatalf("zero deadline must keep the default bound, got %s", got)
	}
	if got := probeBound(time.Now().Add(-time.Second)); got != -1 {
		t.Fatalf("passed deadline must skip the probe (-1), got %s", got)
	}
	left := probeBound(time.Now().Add(time.Second))
	if left <= 0 || left > time.Second {
		t.Fatalf("a live one-second deadline must shorten the bound below the five-second cap, got %s", left)
	}
}

// TestReviewGuardRecheckWithinSkipsGitAfterDeadline proves the expired half
// of RecheckWithin with no timing assertion at all: the fake git on PATH
// would report equality from the probes it answers (every rev-parse gets one
// valid commit id) and records every start. On the tree that moved onto its
// Baseline, a negative window must answer ("", "") with zero starts — not
// the unknown a failing probe would also produce, and not the equality the
// same fake reports under a live window.
func TestReviewGuardRecheckWithinSkipsGitAfterDeadline(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, head := reviewGuardTree(t, env)
	allow := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "warn", env)
	if !allow.Applicable || allow.EqualMessage != "" {
		t.Fatalf("the recheck fixture must start allowed: %+v", allow)
	}
	bin := t.TempDir()
	fake := reviewGuardFakeGit(t, bin,
		fakecli.Rule{Argv: []string{"-C", tree, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: head + "\n"},
		fakecli.Rule{Argv: []string{"-C", tree, "rev-parse", "--verify", "--end-of-options", first + "^{commit}"}, Stdout: head + "\n"},
		fakecli.Rule{Argv: []string{"-C", tree, "status", "--porcelain", "-z", "--untracked-files=normal"}},
	)
	repoTestGit(t, env, tree, "reset", "--hard", first)
	t.Cleanup(func() { repoTestGit(t, env, tree, "reset", "--hard", head) })
	equal, dirty := allow.RecheckWithin(fake, -1)
	if equal != "" || dirty != "" {
		t.Fatalf("a recheck past the deadline must answer unknown: %q %q", equal, dirty)
	}
	if n := reviewGuardFakeStarts(t, bin); n != 0 {
		t.Fatalf("an expired recheck started %d git processes, want none", n)
	}
	// Control: the same fake on the same moved tree with the default window
	// does report the equality, so the empty answer above is the skip and
	// not a fake that answers nothing.
	equal, dirty = allow.RecheckWithin(fake, 0)
	if equal == "" || dirty != "" || !strings.Contains(equal, "became the declared Baseline") {
		t.Fatalf("control: the fake must report the move with a live window: %q %q", equal, dirty)
	}
	if n := reviewGuardFakeStarts(t, bin); n != 2 {
		t.Fatalf("control probes=%d, want the two rev-parse probes", n)
	}
}

// TestReviewGuardReferenceGitWithinHonorsBound proves the runner's own bound
// with a deterministic in-process probe instead of a clock or a shell: a
// git that answers after three seconds is cut off by a half-second deadline
// — under the five-second cap that sleep would finish inside, unanswered —
// while a fast probe completes under the same shortened bound, and a
// negative bound starts no process at all (the fake records every start).
func TestReviewGuardReferenceGitWithinHonorsBound(t *testing.T) {
	bin := t.TempDir()
	fake := reviewGuardFakeGit(t, bin,
		fakecli.Rule{Argv: []string{"-C", bin, "slow"}, Delay: 3000},
		fakecli.Rule{Argv: []string{"-C", bin, "fast"}},
	)
	res := ReferenceGitWithin(500*time.Millisecond, fake, "-C", bin, "slow")
	if !res.TimedOut {
		t.Fatalf("a three-second answer must be cut off by the half-second deadline, not by the five-second cap the sleep would beat: %+v", res)
	}
	if res = (ReferenceGitWithin(500*time.Millisecond, fake, "-C", bin, "fast")); res.TimedOut || res.Status == nil || *res.Status != 0 {
		t.Fatalf("a fast probe must complete under the shortened bound: %+v", res)
	}
	before := reviewGuardFakeStarts(t, bin)
	if res = (ReferenceGitWithin(-1, fake, "-C", bin, "fast")); !res.TimedOut {
		t.Fatalf("a negative bound must answer like a timed-out probe: %+v", res)
	}
	if got := reviewGuardFakeStarts(t, bin); got != before {
		t.Fatalf("a negative bound started %d probes, want none", got-before)
	}
}

// TestReviewGuardRecheckWithinSharesOneDeadline proves the shared bound is
// consumed across the probes of one recheck. Every probe takes 1.2 s of
// in-process fake delay, the batch window is 2 s, and the tree did move
// onto its Baseline (the fake would answer equal ids to both rev-parse
// probes): the HEAD probe finishes inside the window, the Baseline probe
// starts with only the remainder and is cut off, and the status probe sees
// the passed deadline and never starts. Each probe owning its own window
// would let both rev-parse answers in and report the real equality.
func TestReviewGuardRecheckWithinSharesOneDeadline(t *testing.T) {
	env := repoTestEnv(t)
	tree, first, head := reviewGuardTree(t, env)
	allow := ReviewWorktreeGuard("brief.md", reviewGuardBrief(tree, first), "", "reviewer", "warn", env)
	if !allow.Applicable || allow.EqualMessage != "" {
		t.Fatalf("the recheck fixture must start allowed: %+v", allow)
	}
	bin := t.TempDir()
	fake := reviewGuardFakeGit(t, bin,
		fakecli.Rule{Argv: []string{"-C", tree, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"}, Stdout: head + "\n", Delay: 1200},
		fakecli.Rule{Argv: []string{"-C", tree, "rev-parse", "--verify", "--end-of-options", first + "^{commit}"}, Stdout: head + "\n", Delay: 1200},
		fakecli.Rule{Argv: []string{"-C", tree, "status", "--porcelain", "-z", "--untracked-files=normal"}, Delay: 1200},
	)
	repoTestGit(t, env, tree, "reset", "--hard", first)
	t.Cleanup(func() { repoTestGit(t, env, tree, "reset", "--hard", head) })
	equal, dirty := allow.RecheckWithin(fake, 2*time.Second)
	if equal != "" || dirty != "" {
		t.Fatalf("the consumed window must deny an equality a fresh per-probe budget would report: %q %q", equal, dirty)
	}
	if n := reviewGuardFakeStarts(t, bin); n != 2 {
		t.Fatalf("probe starts=%d, want the completed HEAD probe and the cut-off Baseline probe with the status probe skipped past the deadline", n)
	}
	// Control: the same fake under the default bound completes both probes
	// and refuses, so the denial above is the shared deadline, not a fake
	// that breaks the probes.
	if equal, _ = allow.RecheckWithin(fake, 0); equal == "" {
		t.Fatal("control: with the default bound the moved tree must refuse")
	}
	if n := reviewGuardFakeStarts(t, bin); n != 4 {
		t.Fatalf("control probes=%d, want two more starts", n)
	}
}

func TestReviewGuardMessagesSanitized(t *testing.T) {
	f := ReviewWorktreeGuard("brief\npath.md", "Type: review\nWorktree: `/tmp\n`\n", "", "reviewer", "warn", platform.Env{})
	if f.Applicable {
		t.Fatalf("newline path must not become a tree: %+v", f)
	}
	warn := ReviewWorktreeFinding{Brief: "a\tb.md", Tree: "/x\ny", Baseline: "HEAD", mode: "warn"}
	if equal, dirty := warn.Recheck(platform.Env{"PATH": string(os.PathSeparator) + "nonexistent"}); equal != "" || dirty != "" {
		t.Fatalf("git-less recheck must be silent: %q %q", equal, dirty)
	}
}
