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
}
