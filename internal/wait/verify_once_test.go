package wait

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/once"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

func verifyOnceGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t), "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %s: %v", strings.Join(args, " "), out, err)
	}
}

func verifyOnceRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	verifyOnceGit(t, repo, "init", "-q", "-b", "main")
	verifyOnceGit(t, repo, "config", "user.email", "once@example.invalid")
	verifyOnceGit(t, repo, "config", "user.name", "Once Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	verifyOnceGit(t, repo, "add", "tracked.txt")
	verifyOnceGit(t, repo, "commit", "-q", "-m", "initial")
	return repo
}

func verifyOnceCounter(t *testing.T, counter string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "counter.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf x >> "+counter+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func verifyOnceEnv(t *testing.T, state string) platform.Env {
	return platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
}

func verifyOnceRecord(t *testing.T, env platform.Env, repo, script string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := once.Run(once.Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, AllowWrite: true, MaxAgeDays: once.DefaultMaxAgeDays})
	if code != 0 {
		t.Fatalf("once.Run code=%d err=%q", code, errOut.String())
	}
}

func verifyOnceRuns(t *testing.T, counter string) int {
	t.Helper()
	data, err := os.ReadFile(counter)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

func itemField(t *testing.T, item any, key string) any {
	t.Helper()
	obj, ok := item.(*jsonjs.Object)
	if !ok {
		t.Fatalf("verify item is not an object: %T", item)
	}
	v, ok := obj.Get(key)
	if !ok {
		t.Fatalf("verify item has no %s: %v", key, obj)
	}
	return v
}

func TestVerifyReusesOncePass(t *testing.T) { // E1
	if runtime.GOOS == "windows" {
		t.Skip("POSIX counter script")
	}
	repo := verifyOnceRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := verifyOnceCounter(t, counter)
	env := verifyOnceEnv(t, state)
	verifyOnceRecord(t, env, repo, script)
	if got := verifyOnceRuns(t, counter); got != 1 {
		t.Fatalf("runs=%d, want 1 after once", got)
	}
	sd := t.TempDir()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	v := briefverify.Verify{Line: 7, Command: script, Expect: "exit", ExitCode: 0}
	items, logDir := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, true)
	if len(items) != 1 {
		t.Fatalf("items=%v", items)
	}
	if itemField(t, items[0], "status") != "verified" || itemField(t, items[0], "reused") != true {
		t.Fatalf("item=%v, want verified reused", items[0])
	}
	if _, ok := itemField(t, items[0], "passed_at").(string); !ok {
		t.Fatalf("passed_at missing: %v", items[0])
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if itemField(t, items[0], "reused_from") != resolved {
		t.Fatalf("reused_from=%v, want %s", itemField(t, items[0], "reused_from"), resolved)
	}
	if _, err := os.Stat(filepath.Join(logDir, "1.reused.json")); err != nil {
		t.Fatalf("reused evidence missing: %v", err)
	}
	if got := verifyOnceRuns(t, counter); got != 1 {
		t.Fatalf("runs=%d, want 1 (reused, nothing ran)", got)
	}
	// A byte change runs the line again.
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items, _ = runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, true)
	if itemField(t, items[0], "status") != "verified" {
		t.Fatalf("after change item=%v", items[0])
	}
	if _, has := items[0].(*jsonjs.Object).Get("reused"); has {
		t.Fatalf("after change item reused: %v", items[0])
	}
	if got := verifyOnceRuns(t, counter); got != 2 {
		t.Fatalf("runs=%d, want 2 after change", got)
	}
}

func TestVerifyRecordsVerifiedRun(t *testing.T) { // E5
	if runtime.GOOS == "windows" {
		t.Skip("POSIX counter script")
	}
	repo := verifyOnceRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := verifyOnceCounter(t, counter)
	env := verifyOnceEnv(t, state)
	sd := t.TempDir()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	v := briefverify.Verify{Line: 3, Command: script, Expect: "exit", ExitCode: 0}
	items, _ := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, true)
	if itemField(t, items[0], "status") != "verified" {
		t.Fatalf("item=%v", items[0])
	}
	if got := verifyOnceRuns(t, counter); got != 1 {
		t.Fatalf("runs=%d, want 1", got)
	}
	// The wait recorded it: --check in the same PATH says passed.
	var out, errOut bytes.Buffer
	code := once.Run(once.Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Check: true, JSON: true, AllowWrite: true, MaxAgeDays: once.DefaultMaxAgeDays})
	if code != 0 || !strings.Contains(out.String(), `"passed":true`) {
		t.Fatalf("check code=%d out=%q err=%q, want passed", code, out.String(), errOut.String())
	}
}

func TestVerifyRunThatChangesContentRecordsNothing(t *testing.T) { // E5
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mutator script")
	}
	repo := verifyOnceRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	mutator := filepath.Join(t.TempDir(), "mutate.sh")
	if err := os.WriteFile(mutator, []byte("#!/bin/sh\nprintf 'changed\\n' > "+filepath.Join(repo, "tracked.txt")+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := verifyOnceEnv(t, state)
	sd := t.TempDir()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	v := briefverify.Verify{Line: 2, Command: mutator, Expect: "exit", ExitCode: 0}
	items, _ := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, true)
	if itemField(t, items[0], "status") != "verified" {
		t.Fatalf("item=%v, want verified", items[0])
	}
	// Revert to the before content: a pass recorded from the run
	// would answer here, so a --check must still fail.
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := once.Run(once.Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{mutator}, Check: true, JSON: true, AllowWrite: true, MaxAgeDays: once.DefaultMaxAgeDays})
	if code == 0 || !strings.Contains(out.String(), `"passed":false`) {
		t.Fatalf("check code=%d out=%q, want not passed (key changed during run)", code, out.String())
	}
}

func TestVerifyNoReuseCases(t *testing.T) { // E3: exit 3, text, verify_once=off, Hard
	if runtime.GOOS == "windows" {
		t.Skip("POSIX counter script")
	}
	repo := verifyOnceRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := verifyOnceCounter(t, counter)
	env := verifyOnceEnv(t, state)
	verifyOnceRecord(t, env, repo, script)
	sd := t.TempDir()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	before := verifyOnceRuns(t, counter)
	cases := []struct {
		name  string
		v     briefverify.Verify
		reuse bool
	}{
		{"exit 3 expectation", briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 3}, true},
		{"text expectation", briefverify.Verify{Line: 1, Command: script, Expect: "text", Text: "x"}, true},
		{"Hard path", briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items, _ := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{tc.v}, 1, nil, ctx, env, tc.reuse)
			if _, has := items[0].(*jsonjs.Object).Get("reused"); has {
				t.Fatalf("item reused: %v", items[0])
			}
		})
	}
	// verify_once=off: the line runs even with a pass on record.
	offCtx := &core.Config{Entries: map[string]core.ConfigEntry{"verify_once": {Value: "off"}}}
	v := briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}
	items, _ := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, offCtx, env, verifyOnceEnabled(offCtx, env))
	if _, has := items[0].(*jsonjs.Object).Get("reused"); has {
		t.Fatalf("verify_once=off item reused: %v", items[0])
	}
	if verifyOnceRuns(t, counter) <= before {
		t.Fatalf("verify_once=off did not run: runs=%d before=%d", verifyOnceRuns(t, counter), before)
	}
}
