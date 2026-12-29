package wait

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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

// TestVerifyOnceOffWritesNoPass: with verify_once=off a verified line
// leaves no record.
func TestVerifyOnceOffWritesNoPass(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX counter script")
	}
	repo := verifyOnceRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := verifyOnceCounter(t, filepath.Join(t.TempDir(), "count"))
	env := verifyOnceEnv(t, state)
	v := briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}
	records := func() int {
		files, _ := filepath.Glob(filepath.Join(state, "soho", "once", "*.json"))
		return len(files)
	}
	for _, tc := range []struct {
		value string
		want  int
	}{{"off", 0}, {"on", 1}} {
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{"verify_once": {Value: tc.value}}}
		items, _ := runVerifyItems(t.TempDir(), "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, verifyOnceEnabled(ctx, env))
		if itemField(t, items[0], "status") != "verified" {
			t.Fatalf("verify_once=%s item=%v, want verified", tc.value, items[0])
		}
		if got := records(); got != tc.want {
			t.Fatalf("verify_once=%s left %d records, want %d", tc.value, got, tc.want)
		}
	}
}

// TestVerifyCutRunRemovesBase: a line that the time limit or a signal
// ended puts an older pass of the same content in doubt, so the pass
// leaves; a line that never started takes nothing away.
// A gate that refuses before it starts the program (here the preflight)
// takes no pass away; one that wrote command.json and no result does.
func TestVerifyGateWithoutResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	prefix := filepath.Join(t.TempDir(), "1")
	if reason := gateWithoutResult(prefix, 125, "soho: gate: preflight failed\n"); reason != "gate exited 125 without a result: soho: gate: preflight failed" || verifyCutReason(reason) {
		t.Fatalf("reason=%q cut=%v, want the refusal and no cut", reason, verifyCutReason(reason))
	}
	if err := os.WriteFile(prefix+".command.json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reason := gateWithoutResult(prefix, 1, ""); reason != "result lost: gate exited 1 without a result" || !verifyCutReason(reason) {
		t.Fatalf("reason=%q cut=%v, want a lost result and a cut", reason, verifyCutReason(reason))
	}

	repo := verifyOnceRepo(t)
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents", "soho.conf"), []byte("gate_preflight=false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := verifyOnceEnv(t, filepath.Join(t.TempDir(), "state"))
	verifyOnceRecord(t, env, repo, script)
	v := briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}
	item := runVerifyItemOnce(repo, t.TempDir(), "worker", 1, v, time.Minute, nil, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, false)
	reason, _ := itemField(t, item, "reason").(string)
	if itemField(t, item, "status") != "not-run" || !strings.Contains(reason, "preflight failed") {
		t.Fatalf("item=%v, want the refusal of the preflight", item)
	}
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}); rec == nil {
		t.Fatal("a refusal before the start took the pass away")
	}
}

func TestVerifyCutRunRemovesBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	for _, tc := range []struct{ name, body, reason string }{
		{"time limit", "sleep 30", verifyTimeoutReason},
		{"signal", "kill -KILL $$", verifySignalReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := verifyOnceRepo(t)
			state := filepath.Join(t.TempDir(), "state")
			dir := t.TempDir()
			script := filepath.Join(dir, "cut.sh")
			if err := os.WriteFile(script, []byte("#!/bin/sh\nif [ -f \"$(dirname \"$0\")/cut\" ]; then "+tc.body+"; fi\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			env := verifyOnceEnv(t, state)
			verifyOnceRecord(t, env, repo, script)
			opts := once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}
			if rec, _ := once.LookupReuse(opts); rec == nil {
				t.Fatal("no pass to reuse before the cut run")
			}
			if err := os.WriteFile(filepath.Join(dir, "cut"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			v := briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}
			item := runVerifyItemOnce(repo, t.TempDir(), "worker", 1, v, time.Second, nil, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, false)
			reason, _ := itemField(t, item, "reason").(string)
			if itemField(t, item, "status") != "not-run" || !strings.HasPrefix(reason, tc.reason) {
				t.Fatalf("item=%v, want not-run with %q", item, tc.reason)
			}
			if rec, _ := once.LookupReuse(opts); rec != nil {
				t.Fatalf("the old pass is still reused after a cut run: %v", rec)
			}
		})
	}
	for _, reason := range []string{verifyTimeoutReason, verifySignalReason + "killed", "wait failed: x", "child outcome unknown", "gate evidence unreadable", "result lost: gate exited 1 without a result: x"} {
		if !verifyCutReason(reason) {
			t.Errorf("verifyCutReason(%q) = false, want true", reason)
		}
	}
	for _, reason := range []string{verifyStartReason + "x", verifyQueueWaitReason, verifyShellSyntaxReason + "|)", "child failed: x", ""} {
		if verifyCutReason(reason) {
			t.Errorf("verifyCutReason(%q) = true, want false", reason)
		}
	}
}

// TestVerifyFailureRemovesBase: a failed ok line takes every pass of
// the base away, Verify and Hard alike (E1).
func TestVerifyFailureRemovesBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX counter script")
	}
	repo := verifyOnceRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	// Same argv for the pass and the failure: the script exits 1
	// only while a marker file sits beside it, so both share a base.
	scriptDir := t.TempDir()
	script := filepath.Join(scriptDir, "pathfail.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nif [ -f \"$(dirname \"$0\")/fail\" ]; then exit 1; fi\nprintf x >> "+counter+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(scriptDir, "fail")
	env := verifyOnceEnv(t, state)
	verifyOnceRecord(t, env, repo, script)
	sd := t.TempDir()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	v := briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}
	// A same-base record the lookup skips on the cheap Dir check:
	// the run happens, fails, and takes it away too.
	recDir := filepath.Join(state, "soho", "once")
	entries, err := os.ReadDir(recDir)
	if err != nil {
		t.Fatal(err)
	}
	var good *once.Record
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			data, _ := os.ReadFile(filepath.Join(recDir, e.Name()))
			var rec once.Record
			if json.Unmarshal(data, &rec) == nil {
				good = &rec
			}
		}
	}
	if good == nil {
		t.Fatal("no good record written")
	}
	planted := *good
	planted.Key = strings.Repeat("e", 64)
	planted.Dir = "sub"
	data, _ := json.Marshal(planted)
	if err := os.WriteFile(filepath.Join(recDir, planted.Key+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// With the good record gone the lookup misses (the planted one
	// is skipped on the Dir check), so the line runs.
	if err := os.Remove(filepath.Join(recDir, good.Key+".json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	items, _ := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, true)
	if itemField(t, items[0], "status") != "failed" {
		t.Fatalf("item=%v, want failed", items[0])
	}
	if _, err := os.Stat(filepath.Join(recDir, planted.Key+".json")); !os.IsNotExist(err) {
		t.Fatalf("same-base planted record survived a failed Verify line (err=%v)", err)
	}
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("after Verify failure: rec=%v, want no reuse", rec)
	}
	// Hard: record again, then a failed Hard line takes it away.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	verifyOnceRecord(t, env, repo, script)
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	items, _ = runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, nil, ctx, env, false)
	if itemField(t, items[0], "status") != "failed" {
		t.Fatalf("Hard item=%v, want failed", items[0])
	}
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("after Hard failure: rec=%v, want no reuse", rec)
	}
	// A not-run line takes nothing away.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	verifyOnceRecord(t, env, repo, script)
	shell := briefverify.Verify{Line: 1, Command: script + " && true", Expect: "exit", ExitCode: 0}
	items, _ = runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{shell}, 1, nil, ctx, env, true)
	if itemField(t, items[0], "status") != "not-run" {
		t.Fatalf("shell item=%v, want not-run", items[0])
	}
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}); rec == nil {
		t.Fatal("not-run line removed the pass")
	}
}

// TestVerifyChildRecordsNothingWithoutProof: on the Core child path a
// verified line leaves no record when the child ran without the wait's
// PATH, or when the project declares once.env (E3).
func TestVerifyChildRecordsNothingWithoutProof(t *testing.T) {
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
	v := briefverify.Verify{Line: 1, Command: script, Expect: "exit", ExitCode: 0}
	runChild := func(child *verifyCore) {
		t.Helper()
		items, _ := runVerifyItems(sd, "worker", verifyBrief(repo, ""), []briefverify.Verify{v}, 1, child, ctx, env, true)
		if itemField(t, items[0], "status") != "verified" {
			t.Fatalf("child item=%v, want verified", items[0])
		}
	}
	childWithPath := func(path string) *verifyCore {
		fake := &fakeVerifyRunner{address: "t1", resultExit: 0}
		return &verifyCore{runner: fake, runtime: &fakeVerifyRuntime{runner: fake}, launcher: "soho", stateDir: sd, path: path}
	}
	// Without the wait's PATH: no record.
	runChild(childWithPath(""))
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("child without PATH recorded: %v", rec)
	}
	// With the wait's PATH and no once.env: records.
	runChild(childWithPath(env["PATH"]))
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: once.DefaultMaxAgeDays}); rec == nil {
		t.Fatal("child with PATH and no once.env did not record")
	}
	// With once.env declared: no record, even with the PATH. A
	// fresh repo, so the reuse lookup cannot answer first.
	repo2 := verifyOnceRepo(t)
	counter2 := filepath.Join(t.TempDir(), "count2")
	script2 := verifyOnceCounter(t, counter2)
	if err := os.MkdirAll(filepath.Join(repo2, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo2, ".agents", "soho.conf"), []byte("once_env=FOO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &fakeVerifyRunner{address: "t1", resultExit: 0}
	child2 := &verifyCore{runner: fake, runtime: &fakeVerifyRuntime{runner: fake}, launcher: "soho", stateDir: sd, path: env["PATH"]}
	v2 := briefverify.Verify{Line: 1, Command: script2, Expect: "exit", ExitCode: 0}
	items, _ := runVerifyItems(sd, "worker", verifyBrief(repo2, ""), []briefverify.Verify{v2}, 1, child2, ctx, env, true)
	if itemField(t, items[0], "status") != "verified" {
		t.Fatalf("child with once.env item=%v, want verified", items[0])
	}
	if rec, _ := once.LookupReuse(once.Options{Env: env, Cwd: repo2, Argv: []string{script2}, EnvNames: "FOO", MaxAgeDays: once.DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("child with once.env declared recorded: %v", rec)
	}
}

func TestVerifyChildRecordsDecision(t *testing.T) {
	child := &verifyCore{path: "/usr/bin"}
	if !verifyChildRecords(child, platform.Env{"PATH": "/usr/bin"}, "") {
		t.Fatal("same PATH, no declaration: want record")
	}
	if verifyChildRecords(child, platform.Env{"PATH": "/usr/bin"}, "FOO") {
		t.Fatal("once.env declared: want no record")
	}
	if verifyChildRecords(&verifyCore{path: ""}, platform.Env{"PATH": "/usr/bin"}, "") {
		t.Fatal("no PATH handed: want no record")
	}
	if verifyChildRecords(&verifyCore{path: "/other"}, platform.Env{"PATH": "/usr/bin"}, "") {
		t.Fatal("different PATH: want no record")
	}
	if !verifyChildRecords(nil, platform.Env{}, "") {
		t.Fatal("gate path: want record")
	}
}
