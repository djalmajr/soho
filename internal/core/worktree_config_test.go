package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// linkedWorktreeRepo builds a git repository with an initial commit and a
// linked worktree beside it, returning the environment, the main checkout
// root, the worktree root, and the main checkout's new-style project file.
func linkedWorktreeRepo(t *testing.T) (platform.Env, string, string, string) {
	t.Helper()
	env, repo := fixture(t)
	root, err := filepath.EvalSymlinks(filepath.Dir(repo))
	if err != nil {
		t.Fatal(err)
	}
	canonicalRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonicalRepo, "tracked"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, canonicalRepo, "config", "user.email", "test@example.invalid")
	gitRun(t, canonicalRepo, "config", "user.name", "Test")
	gitRun(t, canonicalRepo, "add", "tracked")
	gitRun(t, canonicalRepo, "commit", "-qm", "initial")
	wt := filepath.Join(root, "wt")
	gitRun(t, canonicalRepo, "worktree", "add", "-q", "-b", "wt-branch", wt)
	canonicalWt, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}
	mainConf := filepath.Join(canonicalRepo, ".agents", "soho.conf")
	return env, canonicalRepo, canonicalWt, mainConf
}

func TestA13LinkedWorktreeProjectConfig(t *testing.T) {
	t.Run("file only in the main checkout: the linked worktree reads and writes it", func(t *testing.T) {
		env, repo, wt, mainConf := linkedWorktreeRepo(t)
		write(t, mainConf, "max_workers=7\nlane.review.kind=claude\n")
		used := ProjectConfigFileUsed(env, wt)
		if used != mainConf {
			t.Fatalf("project file used from the worktree = %q, want %q", used, mainConf)
		}
		ctx := LoadConfig(env, wt)
		if got := Cfg(&ctx, "max_workers", "", env); got != "7" || CfgSource(&ctx, "max_workers", env) != "project" {
			t.Fatalf("max_workers from the worktree = %q (%s), want 7 (project)", got, CfgSource(&ctx, "max_workers", env))
		}
		if got := Cfg(&ctx, "lane_review_kind", "", env); got != "claude" || CfgSource(&ctx, "lane_review_kind", env) != "project" {
			t.Fatalf("lane.review.kind from the worktree = %q (%s), want claude (project)", got, CfgSource(&ctx, "lane_review_kind", env))
		}
		// config set --project writes to the same target the read used.
		out, _ := capture(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if !strings.Contains(out, "set max_workers=9 in "+mainConf) {
			t.Fatalf("config set out=%q", out)
		}
		data, err := os.ReadFile(mainConf)
		if err != nil || !strings.Contains(string(data), "max_workers=9") {
			t.Fatalf("main checkout file = %q err=%v", data, err)
		}
		if _, err := os.Stat(filepath.Join(wt, ".agents", "soho.conf")); !os.IsNotExist(err) {
			t.Fatalf("config set created a file in the worktree: %v", err)
		}
		refreshed := LoadConfig(env, wt)
		if got := Cfg(&refreshed, "max_workers", "", env); got != "9" {
			t.Fatalf("after config set, max_workers = %q", got)
		}
		// The main checkout still reads the same file.
		mainCtx := LoadConfig(env, repo)
		if got := Cfg(&mainCtx, "max_workers", "", env); got != "9" || CfgSource(&mainCtx, "max_workers", env) != "project" {
			t.Fatalf("main checkout max_workers = %q (%s)", got, CfgSource(&mainCtx, "max_workers", env))
		}
	})
	t.Run("file in both: the main checkout's file is the project layer in the worktree", func(t *testing.T) {
		env, repo, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, mainConf, "max_workers=7\n")
		write(t, wtConf, "max_workers=5\n")
		var used string
		_, errOut := capture(t, func() {
			used = ProjectConfigFileUsed(env, wt)
			_ = LoadConfig(env, wt)
		})
		if used != mainConf {
			t.Fatalf("project file used from the worktree = %q, want %q", used, mainConf)
		}
		want := fmt.Sprintf("soho: project config: using %s; this worktree's %s differs and is ignored\n", mainConf, wtConf)
		if errOut != want {
			t.Fatalf("stderr = %q, want exactly the one warning %q", errOut, want)
		}
		wtCtx := LoadConfig(env, wt)
		if got := Cfg(&wtCtx, "max_workers", "", env); got != "7" || CfgSource(&wtCtx, "max_workers", env) != "project" {
			t.Fatalf("worktree max_workers = %q (%s), want 7 (project)", got, CfgSource(&wtCtx, "max_workers", env))
		}
		repoCtx := LoadConfig(env, repo)
		if got := Cfg(&repoCtx, "max_workers", "", env); got != "7" {
			t.Fatalf("main checkout max_workers = %q, want 7", got)
		}
		// The write target follows the read preference: config set --project
		// names the main checkout's file even when the worktree has a copy.
		if got := ConfigFileFor("project", env, wt); got != mainConf {
			t.Fatalf("config set target from the worktree = %q, want %q", got, mainConf)
		}
	})
	t.Run("config set --project from the worktree writes the main checkout's file", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, mainConf, "max_workers=7\n")
		write(t, wtConf, "max_workers=5\n")
		ctx := LoadConfig(env, wt)
		out, _ := capture(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if !strings.Contains(out, "set max_workers=9 in "+mainConf) {
			t.Fatalf("config set out=%q, want the main checkout's file %s", out, mainConf)
		}
		data, err := os.ReadFile(mainConf)
		if err != nil || !strings.Contains(string(data), "max_workers=9") {
			t.Fatalf("main checkout file = %q err=%v, want max_workers=9", data, err)
		}
		wtData, err := os.ReadFile(wtConf)
		if err != nil || strings.Contains(string(wtData), "max_workers=9") {
			t.Fatalf("worktree file = %q err=%v, want the ignored copy untouched", wtData, err)
		}
		refreshed := LoadConfig(env, wt)
		if got := Cfg(&refreshed, "max_workers", "", env); got != "9" {
			t.Fatalf("after config set from the worktree, max_workers = %q, want 9", got)
		}
	})
	t.Run("identical copies in both roots: the main file is used and nothing is warned", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, mainConf, "max_workers=5\n")
		write(t, wtConf, "max_workers=5\n")
		_, errOut := capture(t, func() {
			if got := ProjectConfigFileUsed(env, wt); got != mainConf {
				t.Fatalf("project file used from the worktree = %q, want %q", got, mainConf)
			}
			_ = LoadConfig(env, wt)
		})
		if strings.Contains(errOut, "differs and is ignored") {
			t.Fatalf("identical copies warned: %q", errOut)
		}
		wtCtx := LoadConfig(env, wt)
		if got := Cfg(&wtCtx, "max_workers", "", env); got != "5" {
			t.Fatalf("worktree max_workers = %q, want 5", got)
		}
	})
	t.Run("main checkout without a config: the worktree's own copy is the fallback", func(t *testing.T) {
		env, _, wt, _ := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, wtConf, "max_workers=5\n")
		_, errOut := capture(t, func() {
			if got := ProjectConfigFileUsed(env, wt); got != wtConf {
				t.Fatalf("project file used = %q, want the worktree's %q", got, wtConf)
			}
		})
		if errOut != "" {
			t.Fatalf("unexpected stderr: %q", errOut)
		}
		wtCtx := LoadConfig(env, wt)
		if got := Cfg(&wtCtx, "max_workers", "", env); got != "5" || CfgSource(&wtCtx, "max_workers", env) != "project" {
			t.Fatalf("max_workers = %q (%s), want 5 (project)", got, CfgSource(&wtCtx, "max_workers", env))
		}
	})
	t.Run("main checkout's path present but not a regular file: no silent fallback, the problem names it", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, wtConf, "max_workers=5\n")
		if err := os.MkdirAll(mainConf, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := ProjectConfigFileUsed(env, wt); got != "" {
			t.Fatalf("project file used = %q, want none (the main path is present but unusable)", got)
		}
		ctx := LoadConfig(env, wt)
		var problem *ConfigLayer
		for i := range ctx.Layers {
			if ctx.Layers[i].Source == "project" && ctx.Layers[i].ReadError != nil {
				problem = &ctx.Layers[i]
			}
		}
		if problem == nil || problem.File != mainConf {
			t.Fatalf("layers = %+v, want a project problem naming %s", ctx.Layers, mainConf)
		}
		if got := Cfg(&ctx, "max_workers", "", env); got != "3" || CfgSource(&ctx, "max_workers", env) == "project" {
			t.Fatalf("max_workers = %q (%s), want the default 3: the worktree copy is not a silent fallback", got, CfgSource(&ctx, "max_workers", env))
		}
	})
	t.Run("linked worktree without any config: the write target is the main checkout's file", func(t *testing.T) {
		env, repo, wt, mainConf := linkedWorktreeRepo(t)
		if got := ProjectConfigFileUsed(env, wt); got != "" {
			t.Fatalf("project file used = %q, want none", got)
		}
		if got := ConfigFileFor("project", env, wt); got != mainConf {
			t.Fatalf("config set target = %q, want %q", got, mainConf)
		}
		wtCtx := LoadConfig(env, wt)
		if got := Cfg(&wtCtx, "max_workers", "", env); got != "3" {
			t.Fatalf("max_workers = %q, want the default 3", got)
		}
		if got := CfgSource(&wtCtx, "max_workers", env); got == "project" {
			t.Fatalf("max_workers source = %q, want no project layer", got)
		}
		// An ordinary checkout keeps its own new-style path as the target.
		if got := ConfigFileFor("project", env, repo); got != mainConf {
			t.Fatalf("main checkout config set target = %q, want %q", got, mainConf)
		}
	})
	t.Run("linked worktree without a soho config does not fall back to the main checkout's former file", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		mainLegacy := strings.TrimSuffix(mainConf, "soho.conf") + "herdr-soho.conf"
		write(t, mainLegacy, "max_workers=11\n")
		if got := ProjectConfigFileUsed(env, wt); got != "" {
			t.Fatalf("project file used from the worktree = %q, want none", got)
		}
		ctx := LoadConfig(env, wt)
		if got := Cfg(&ctx, "max_workers", "", env); got != "3" || CfgSource(&ctx, "max_workers", env) == "project" {
			t.Fatalf("max_workers = %q (%s), want the default 3 with no project layer", got, CfgSource(&ctx, "max_workers", env))
		}
		if got := ConfigFileFor("project", env, wt); got != mainConf {
			t.Fatalf("config set target = %q, want the soho path %q", got, mainConf)
		}
	})
	// F1.1: both files present — reads and writes stay on the main file.
	t.Run("both files present: set and unset from the worktree use the main checkout's file", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, mainConf, "max_workers=7\nlane.review.kind=claude\n")
		write(t, wtConf, "max_workers=5\n")
		ctx := LoadConfig(env, wt)
		out, _ := capture(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if !strings.Contains(out, "set max_workers=9 in "+mainConf) {
			t.Fatalf("config set out=%q, want the main checkout's file %s", out, mainConf)
		}
		data, err := os.ReadFile(mainConf)
		if err != nil || !strings.Contains(string(data), "max_workers=9") || !strings.Contains(string(data), "lane.review.kind=claude") {
			t.Fatalf("main checkout file = %q err=%v, want the kept keys with max_workers=9", data, err)
		}
		wtData, err := os.ReadFile(wtConf)
		if err != nil || strings.Contains(string(wtData), "max_workers=9") {
			t.Fatalf("worktree file = %q err=%v, want the ignored copy untouched", wtData, err)
		}
		out, _ = capture(t, func() {
			CmdConfigUnset([]string{"--project", "lane.review.kind"}, env, wt)
		})
		if !strings.Contains(out, "unset lane.review.kind in "+mainConf) {
			t.Fatalf("config unset out=%q, want the main checkout's file %s", out, mainConf)
		}
		data, err = os.ReadFile(mainConf)
		if err != nil || strings.Contains(string(data), "lane.review.kind") {
			t.Fatalf("main checkout file = %q err=%v, want the key removed there", data, err)
		}
	})
	// F1.2: main missing, worktree present — reads and writes use the
	// worktree's own file; unset removes the key there.
	t.Run("no main file: set and unset from the worktree use the worktree's own file", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, wtConf, "max_workers=5\nlane.review.kind=claude\n")
		ctx := LoadConfig(env, wt)
		out, _ := capture(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if !strings.Contains(out, "set max_workers=9 in "+wtConf) {
			t.Fatalf("config set out=%q, want the worktree's file %s", out, wtConf)
		}
		data, err := os.ReadFile(wtConf)
		if err != nil || !strings.Contains(string(data), "max_workers=9") {
			t.Fatalf("worktree file = %q err=%v, want max_workers=9", data, err)
		}
		if _, err := os.Lstat(mainConf); !os.IsNotExist(err) {
			t.Fatalf("config set created the main checkout's file: %v", err)
		}
		refreshed := LoadConfig(env, wt)
		if got := Cfg(&refreshed, "max_workers", "", env); got != "9" {
			t.Fatalf("after config set from the worktree, max_workers = %q, want 9", got)
		}
		out, _ = capture(t, func() {
			CmdConfigUnset([]string{"--project", "max_workers"}, env, wt)
		})
		if !strings.Contains(out, "unset max_workers in "+wtConf) {
			t.Fatalf("config unset out=%q, want the worktree's file %s", out, wtConf)
		}
		data, err = os.ReadFile(wtConf)
		if err != nil || strings.Contains(string(data), "max_workers") {
			t.Fatalf("worktree file = %q err=%v, want max_workers removed there", data, err)
		}
		if !strings.Contains(string(data), "lane.review.kind=claude") {
			t.Fatalf("worktree file = %q, want the other keys kept", data)
		}
		if _, err := os.Lstat(mainConf); !os.IsNotExist(err) {
			t.Fatalf("config unset created the main checkout's file: %v", err)
		}
		refreshed = LoadConfig(env, wt)
		if got := Cfg(&refreshed, "max_workers", "", env); got != "3" {
			t.Fatalf("after config unset from the worktree, max_workers = %q, want the default 3", got)
		}
	})
	// F1.3: neither file present — set creates the main checkout's file.
	t.Run("no file in either root: set from the worktree creates the main checkout's file", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		ctx := LoadConfig(env, wt)
		out, _ := capture(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if !strings.Contains(out, "set max_workers=9 in "+mainConf) {
			t.Fatalf("config set out=%q, want the main checkout's file %s", out, mainConf)
		}
		data, err := os.ReadFile(mainConf)
		if err != nil || !strings.Contains(string(data), "max_workers=9") {
			t.Fatalf("main checkout file = %q err=%v, want max_workers=9", data, err)
		}
		if _, err := os.Lstat(wtConf); !os.IsNotExist(err) {
			t.Fatalf("config set created a file in the worktree: %v", err)
		}
		refreshed := LoadConfig(env, wt)
		if got := Cfg(&refreshed, "max_workers", "", env); got != "9" {
			t.Fatalf("after config set from the worktree, max_workers = %q, want 9", got)
		}
	})
	// F1.4 write side: the main path present but not regular — the write
	// fails on the main path and never reaches the worktree's file.
	t.Run("main path present but a directory: set from the worktree fails without writing the worktree file", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, wtConf, "max_workers=5\n")
		if err := os.MkdirAll(mainConf, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := LoadConfig(env, wt)
		_, exit := captureDie(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if exit == nil {
			t.Fatal("config set succeeded over the unusable main path")
		}
		if exit.Code != 4 {
			t.Fatalf("config set exit code = %d (%v), want 4", exit.Code, exit)
		}
		data, err := os.ReadFile(wtConf)
		if err != nil || strings.Contains(string(data), "max_workers=9") {
			t.Fatalf("worktree file = %q err=%v, want the untouched copy", data, err)
		}
	})
	// F3.1: the main checkout is the skill directory — the refusal sees the
	// resolved destination's directory, not the worktree root.
	t.Run("main checkout is the skill directory: set and unset from the linked worktree are refused", func(t *testing.T) {
		env, repo, wt, mainConf := linkedWorktreeRepo(t)
		env["SOHO_SKILL_DIR"] = repo
		write(t, mainConf, "max_workers=7\n")
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		ctx := LoadConfig(env, wt)
		_, exit := captureDie(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config set exit = %v, want the skill refusal (exit 2)", exit)
		}
		if !strings.Contains(exit.Error(), "inside the soho skill") || !strings.Contains(exit.Error(), repo) {
			t.Fatalf("config set refusal = %q, want the skill refusal naming %s", exit, repo)
		}
		data, err := os.ReadFile(mainConf)
		if err != nil || !strings.Contains(string(data), "max_workers=7") {
			t.Fatalf("main checkout file = %q err=%v, want the refused write left untouched", data, err)
		}
		if _, err := os.Lstat(wtConf); !os.IsNotExist(err) {
			t.Fatalf("the refused set created the worktree's file: %v", err)
		}
		_, exit = captureDie(t, func() {
			CmdConfigUnset([]string{"--project", "max_workers"}, env, wt)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config unset exit = %v, want the skill refusal (exit 2)", exit)
		}
		if !strings.Contains(exit.Error(), "inside the soho skill") {
			t.Fatalf("config unset refusal = %q, want the skill refusal", exit)
		}
		data, err = os.ReadFile(mainConf)
		if err != nil || !strings.Contains(string(data), "max_workers=7") {
			t.Fatalf("main checkout file = %q err=%v, want the refused unset left untouched", data, err)
		}
	})
}

// captureDie runs fn under capture and returns stdout plus the exit error fn
// died with (platform.Die panics with *platform.ExitError), or nil when fn
// returned normally.
func captureDie(t *testing.T, fn func()) (string, *platform.ExitError) {
	t.Helper()
	var exit *platform.ExitError
	out, _ := capture(t, func() {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			e, ok := r.(*platform.ExitError)
			if !ok {
				panic(r)
			}
			exit = e
		}()
		fn()
	})
	return out, exit
}

// symlinkOrSkip creates the link target -> link and skips the test when the
// platform refuses it (Windows needs the symlink privilege unless developer
// mode is on): the variant then stays unproven there instead of failing the
// suite.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink %s -> %s not supported here: %v", link, target, err)
	}
}

// TestA13SymlinkSkillRefusal is the review's F1 class
// (soh813-rev-20261218T160741): the skill guard must check the destination
// the writer resolves to — the config file's symlinks followed, the same
// target CmdConfigSet/CmdConfigUnset write — not only the lexical path, so a
// config symlink into the skill is refused before any write (E1).
func TestA13SymlinkSkillRefusal(t *testing.T) {
	// F1.1: the main config is a symlink into the skill and the worktree
	// keeps a copy; the resolved destination is the skill file.
	t.Run("F1.1 main config symlink into the skill: set and unset from the worktree are refused", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		skill := filepath.Join(t.TempDir(), "skill")
		if err := os.MkdirAll(skill, 0o700); err != nil {
			t.Fatal(err)
		}
		skillConf := filepath.Join(skill, "soho.conf")
		write(t, skillConf, "lane.review.kind=claude\n")
		wtConf := filepath.Join(wt, ".agents", "soho.conf")
		write(t, wtConf, "max_workers=5\n")
		symlinkOrSkip(t, skillConf, mainConf)
		env["SOHO_SKILL_DIR"] = skill
		ctx := LoadConfig(env, wt)
		_, exit := captureDie(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config set exit = %v, want the skill refusal (exit 2)", exit)
		}
		if !strings.Contains(exit.Error(), "inside the soho skill") {
			t.Fatalf("config set refusal = %q, want the skill refusal", exit)
		}
		data, err := os.ReadFile(skillConf)
		if err != nil || string(data) != "lane.review.kind=claude\n" {
			t.Fatalf("skill file = %q err=%v, want the refused write untouched", data, err)
		}
		wtData, err := os.ReadFile(wtConf)
		if err != nil || strings.Contains(string(wtData), "max_workers=9") {
			t.Fatalf("worktree file = %q err=%v, want the untouched copy", wtData, err)
		}
		_, exit = captureDie(t, func() {
			CmdConfigUnset([]string{"--project", "lane.review.kind"}, env, wt)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config unset exit = %v, want the skill refusal (exit 2)", exit)
		}
		data, err = os.ReadFile(skillConf)
		if err != nil || string(data) != "lane.review.kind=claude\n" {
			t.Fatalf("skill file = %q err=%v, want the refused unset untouched", data, err)
		}
	})
	// F1.1b: no main file and the worktree's own config is a symlink into
	// the skill — the fallback destination itself is the attack.
	t.Run("F1.1b worktree config symlink into the skill: set from the worktree is refused", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		skill := filepath.Join(t.TempDir(), "skill")
		if err := os.MkdirAll(skill, 0o700); err != nil {
			t.Fatal(err)
		}
		skillConf := filepath.Join(skill, "soho.conf")
		write(t, skillConf, "lane.review.kind=claude\n")
		symlinkOrSkip(t, skillConf, filepath.Join(wt, ".agents", "soho.conf"))
		env["SOHO_SKILL_DIR"] = skill
		ctx := LoadConfig(env, wt)
		_, exit := captureDie(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config set exit = %v, want the skill refusal (exit 2)", exit)
		}
		data, err := os.ReadFile(skillConf)
		if err != nil || string(data) != "lane.review.kind=claude\n" {
			t.Fatalf("skill file = %q err=%v, want the refused write untouched", data, err)
		}
		if _, err := os.Lstat(mainConf); !os.IsNotExist(err) {
			t.Fatalf("the refused set created the main checkout's file: %v", err)
		}
	})
	// F1.1c: the main config is a dangling symlink whose final target is in
	// the skill; the refusal must fire before the writer creates anything.
	t.Run("F1.1c dangling main symlink into the skill: set is refused and creates nothing there", func(t *testing.T) {
		env, _, wt, mainConf := linkedWorktreeRepo(t)
		skill := filepath.Join(t.TempDir(), "skill")
		if err := os.MkdirAll(skill, 0o700); err != nil {
			t.Fatal(err)
		}
		dangling := filepath.Join(skill, "soho.conf")
		symlinkOrSkip(t, dangling, mainConf)
		env["SOHO_SKILL_DIR"] = skill
		ctx := LoadConfig(env, wt)
		_, exit := captureDie(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, wt)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config set exit = %v, want the skill refusal (exit 2)", exit)
		}
		if _, err := os.Lstat(dangling); !os.IsNotExist(err) {
			t.Fatalf("the refused set created the skill's target file: %v", err)
		}
		if entries, err := os.ReadDir(skill); err == nil && len(entries) != 0 {
			t.Fatalf("skill dir holds %d entries after the refusal, want none", len(entries))
		}
	})
	// F1.2: the main config does not exist and .agents is a symlink into the
	// skill — the destination resolves through its nearest existing ancestor.
	t.Run("F1.2 main config missing, .agents symlinked into the skill: set is refused", func(t *testing.T) {
		env, repo, _, _ := linkedWorktreeRepo(t)
		skill := filepath.Join(t.TempDir(), "skill")
		if err := os.MkdirAll(skill, 0o700); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, skill, filepath.Join(repo, ".agents"))
		env["SOHO_SKILL_DIR"] = skill
		ctx := LoadConfig(env, repo)
		_, exit := captureDie(t, func() {
			CmdConfigSet([]string{"--project", "max_workers", "9"}, &ctx, env, repo)
		})
		if exit == nil || exit.Code != 2 {
			t.Fatalf("config set exit = %v, want the skill refusal (exit 2)", exit)
		}
		if entries, err := os.ReadDir(skill); err == nil && len(entries) != 0 {
			t.Fatalf("skill dir holds %d entries after the refusal, want none", len(entries))
		}
	})
}

// TestA13ConfigListingNamesResolvedProjectFile is the E2 guard: the listing's
// project-file line names the one resolved project path (ProjectConfigPath)
// when the readable file is empty, not the worktree root's path.
func TestA13ConfigListingNamesResolvedProjectFile(t *testing.T) {
	env, _, wt, mainConf := linkedWorktreeRepo(t)
	wtConf := filepath.Join(wt, ".agents", "soho.conf")
	write(t, wtConf, "max_workers=5\n")
	if err := os.MkdirAll(mainConf, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := LoadConfig(env, wt)
	out, _ := capture(t, func() {
		CmdConfig(&ctx, env, wt)
	})
	if !strings.Contains(out, "project file: "+mainConf) {
		t.Fatalf("listing out=%q, want the project file line naming the resolved main path %s", out, mainConf)
	}
}
