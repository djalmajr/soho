package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// clearDispatchGitEnv removes every inherited GIT_* variable so an origin test
// starts from the same environment on every machine: the capture deliberately
// refuses an origin under an inherited redirect or override.
func clearDispatchGitEnv(env platform.Env) {
	for k := range env {
		if strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			delete(env, k)
		}
	}
}

// readJSONJSObject reads one JSON object file the way the sidecar reader does.
func readJSONJSObject(t *testing.T, path string) *jsonjs.Object {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	o, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("%s is not a JSON object", path)
	}
	return o
}

func jsonjsStringField(t *testing.T, o *jsonjs.Object, key string) string {
	t.Helper()
	value, ok := o.Get(key)
	s, typed := value.(string)
	if !ok || !typed {
		t.Fatalf("%s = %v (%T), want a string in %s", key, value, value, jsonjs.Stringify(o))
	}
	return s
}

// dispatchOriginDigest recomputes the documented binding by hand: the SHA-256
// of the ordered JSON array of the exact absolute tree, the full commit and the
// complete snapshot.
func dispatchOriginDigest(tree, head string, snapshot *jsonjs.Object) string {
	sum := sha256.Sum256([]byte(jsonjs.Stringify([]any{tree, head, snapshot})))
	return hex.EncodeToString(sum[:])
}

// assertDispatchOrigin proves the sidecar carries a valid bound origin: the
// marker is the 64 lowercase hex value written in the worktree's own
// administrative directory, and the recorded digest binds the sidecar's own
// tree, full head and companion snapshot. It also requires the product reader
// to accept the record, so a JSON key with a stale digest fails here.
func assertDispatchOrigin(t *testing.T, root, sidecar string) *jsonjs.Object {
	t.Helper()
	side := readJSONJSObject(t, sidecar)
	value, ok := side.Get("git_worktree_origin")
	if !ok {
		t.Fatalf("no git_worktree_origin in %s", jsonjs.Stringify(side))
	}
	origin, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("git_worktree_origin = %T, want an object", value)
	}
	marker := jsonjsStringField(t, origin, "marker")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(marker) {
		t.Fatalf("marker %q is not 64 lowercase hex", marker)
	}
	digest := jsonjsStringField(t, origin, "baseline_sha256")
	tree := jsonjsStringField(t, side, "git_tree")
	head := jsonjsStringField(t, side, "git_head")
	snapshot := readJSONJSObject(t, sidecar+".snapshot")
	if want := dispatchOriginDigest(tree, head, snapshot); digest != want {
		t.Fatalf("origin digest %s does not bind tree %s head %s snapshot %s (want %s)", digest, tree, head, jsonjs.Stringify(snapshot), want)
	}
	body, err := os.ReadFile(filepath.Join(root, ".git", snapshotOriginMarker))
	if err != nil {
		t.Fatalf("the worktree marker is unreadable: %v", err)
	}
	if got := strings.TrimSpace(string(body)); got != marker {
		t.Fatalf("recorded marker %q differs from the worktree marker %q", marker, got)
	}
	loaded := gittree.Fields(sidecar)
	if _, ok := loaded.Get("git_worktree_origin"); !ok {
		t.Fatalf("the product reader rejected the recorded origin: %s", jsonjs.Stringify(loaded))
	}
	t.Logf("bound origin marker=%s digest=%s", marker, digest)
	return origin
}

// assertNoDispatchOrigin proves an ineligible dispatch recorded no origin and
// left every named administrative directory without a marker: the sidecar
// keeps its ordinary snapshot.
func assertNoDispatchOrigin(t *testing.T, sidecar string, adminDirs ...string) {
	t.Helper()
	side := readJSONJSObject(t, sidecar)
	if value, ok := side.Get("git_worktree_origin"); ok {
		t.Fatalf("unexpected origin %s in %s", jsonjs.Stringify(value), jsonjs.Stringify(side))
	}
	if _, ok := side.Get("git_snapshot_file"); !ok {
		t.Fatalf("the ordinary snapshot is missing from %s", jsonjs.Stringify(side))
	}
	if loaded := gittree.Fields(sidecar); loaded == nil {
		t.Fatal("the sidecar is unreadable")
	} else if value, ok := loaded.Get("git_worktree_origin"); ok {
		t.Fatalf("the product reader accepted an unexpected origin %s", jsonjs.Stringify(value))
	}
	for _, gitDir := range adminDirs {
		if _, err := os.Lstat(gitDir); err != nil {
			continue
		}
		if _, err := os.Lstat(filepath.Join(gitDir, snapshotOriginMarker)); !os.IsNotExist(err) {
			t.Fatalf("an ineligible dispatch left a marker in %s: %v", gitDir, err)
		}
	}
}

func dispatchComposed(t *testing.T, out string) string {
	t.Helper()
	composed, ok := dispatchOutputField(t, out, "composed_prompt")
	if !ok || composed == "" {
		t.Fatalf("no composed prompt in %q", out)
	}
	return composed
}

// TestDispatchGuardOriginFreshCapture proves the accepted first dispatch of an
// edit-role worker in writable mode carries a valid bound origin, not merely
// the JSON key.
func TestDispatchGuardOriginFreshCapture(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	clearDispatchGitEnv(f.env)
	f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	head := headInit(t, f.env, f.root)
	reopenDispatchWrite(t, filepath.Join(f.root, "changed.txt"), "before send\n")
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("dispatch=%d %s %s", code, out, errText)
	}
	sidecar := dispatch.DispatchSidecar(dispatchComposed(t, out))
	if got := headSidecar(t, sidecar)["submission"]; got != "accepted" {
		t.Fatalf("submission = %v, want accepted", got)
	}
	assertDispatchOrigin(t, f.root, sidecar)
	if head != "" && jsonjsStringField(t, readJSONJSObject(t, sidecar), "git_head") != head {
		t.Fatalf("captured head is not the worktree HEAD %s", head)
	}
}

// TestDispatchGuardOriginBusyRetry proves the guarded-busy retry refreshes the
// snapshot and the origin together: the final binding covers the content read
// after the refusal, so the earlier proof cannot survive.
func TestDispatchGuardOriginBusyRetry(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(8, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 1, WaitFile: gate, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 2, Stdout: `{"turn":8,"started":true}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
	}...))
	f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["FAKECLI_WAIT_FILE_TIMEOUT_MS"] = "10000"
	headInit(t, f.env, f.root)
	file := filepath.Join(f.root, "changed.txt")
	reopenDispatchWrite(t, file, "before\n")
	done, stop := make(chan error, 1), make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				done <- fmt.Errorf("stopped before send")
				return
			case <-time.After(5 * time.Millisecond):
			}
			calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "hc.json"))
			if err != nil {
				continue
			}
			for _, call := range calls {
				if len(call.Argv) > 0 && call.Argv[0] == "send" && len(call.Argv) > 1 && call.Argv[1] == "--if" {
					if err := os.WriteFile(file, []byte("during wait\n"), 0600); err != nil {
						done <- err
						return
					}
					done <- os.WriteFile(gate, []byte("ready"), 0600)
					return
				}
			}
		}
	}()
	var once sync.Once
	var err error
	join := func() { once.Do(func() { close(stop); err = <-done }) }
	defer join()
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	join()
	if err != nil || code != 0 {
		t.Fatalf("dispatch=%d out=%s stderr=%s producer=%v", code, out, stderr, err)
	}
	if len(hcSends(f.hcCalls(t))) != 2 {
		t.Fatal("busy send was not retried")
	}
	sidecar := dispatch.DispatchSidecar(dispatchComposed(t, out))
	snapshot := readJSONJSObject(t, sidecar+".snapshot")
	want := fmt.Sprintf("file:false:%x", sha256.Sum256([]byte("during wait\n")))
	if got, _ := snapshot.Get("changed.txt"); got != want {
		t.Fatalf("snapshot=%v want=%s", jsonjs.Stringify(snapshot), want)
	}
	assertDispatchOrigin(t, f.root, sidecar)
}

// TestDispatchGuardOriginIneligible proves a read-only role, an exhausted
// dispatch budget and an inherited Git redirect omit the origin while the
// ordinary snapshot stays exactly as it was.
func TestDispatchGuardOriginIneligible(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		setup func(t *testing.T, f *dispatchArrivalFixture)
	}{
		{"read-only role", []string{"--role", "reviewer"}, func(t *testing.T, f *dispatchArrivalFixture) {
			f.env["SOHO_LANES"] = "off"
		}},
		{"no time left", nil, func(t *testing.T, f *dispatchArrivalFixture) {
			old := dispatchCeilingMargin
			dispatchCeilingMargin = 0
			t.Cleanup(func() { dispatchCeilingMargin = old })
			f.env["SOHO_PROMPT_SETTLE_SECONDS"], f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0", "0"
		}},
		{"redirected git environment", nil, func(t *testing.T, f *dispatchArrivalFixture) {
			other := filepath.Join(f.root, "other-repo")
			if err := os.MkdirAll(other, 0700); err != nil {
				t.Fatal(err)
			}
			headInit(t, f.env, other)
			reopenDispatchWrite(t, filepath.Join(other, "other.txt"), "other\n")
			headGit(t, f.env, other, "add", "other.txt")
			headGit(t, f.env, other, "commit", "-m", "other")
			f.env["GIT_DIR"] = filepath.Join(other, ".git")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			clearDispatchGitEnv(f.env)
			f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
			head := headInit(t, f.env, f.root)
			reopenDispatchWrite(t, filepath.Join(f.root, "changed.txt"), "before send\n")
			tc.setup(t, f)
			args := append([]string{"worker", f.brief, "--no-wait"}, tc.args...)
			code, out, errText := f.run(t, args...)
			if code != 0 {
				t.Fatalf("dispatch=%d %s %s", code, out, errText)
			}
			sidecar := dispatch.DispatchSidecar(dispatchComposed(t, out))
			assertNoDispatchOrigin(t, sidecar, filepath.Join(f.root, ".git"), filepath.Join(f.root, "other-repo", ".git"))
			side := readJSONJSObject(t, sidecar)
			if tree := jsonjsStringField(t, side, "git_tree"); !sameAuthorWorktree(tree, f.root) {
				t.Fatalf("snapshot tree %s is not the dispatched worktree %s", tree, f.root)
			}
			if got := jsonjsStringField(t, side, "git_head"); got != head {
				t.Fatalf("snapshot head %s is not the worktree HEAD %s", got, head)
			}
			snapshot := readJSONJSObject(t, sidecar+".snapshot")
			want := fmt.Sprintf("file:false:%x", sha256.Sum256([]byte("before send\n")))
			if got, _ := snapshot.Get("changed.txt"); got != want {
				t.Fatalf("snapshot=%s want changed.txt=%s", jsonjs.Stringify(snapshot), want)
			}
		})
	}
}

// TestDispatchGuardOriginBudget pins the one optional capture budget: two
// seconds at most, the shared ceiling's remaining time when smaller, and no
// capture at all once the ceiling is spent.
func TestDispatchGuardOriginBudget(t *testing.T) {
	old := dispatchCeilingNow
	t.Cleanup(func() { dispatchCeilingNow = old })
	base := time.Unix(1700000000, 0)
	dispatchCeilingNow = func() time.Time { return base }
	for _, tc := range []struct {
		name    string
		ceiling *dispatchWaitBudget
		want    time.Duration
	}{
		{"no ceiling keeps two seconds", nil, 2 * time.Second},
		{"roomy ceiling keeps two seconds", &dispatchWaitBudget{deadline: base.Add(time.Minute)}, 2 * time.Second},
		{"short ceiling bounds the capture", &dispatchWaitBudget{deadline: base.Add(time.Second)}, time.Second},
		{"spent ceiling admits nothing", &dispatchWaitBudget{deadline: base.Add(-time.Second)}, 0},
		{"ceiling at the deadline admits nothing", &dispatchWaitBudget{deadline: base}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dispatchOriginBudget(tc.ceiling); got != tc.want {
				t.Fatalf("budget = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestDispatchGuardOriginRecheckMismatch replaces or removes the instance
// marker between the snapshot and its recheck: the origin is omitted and the
// marker is never regenerated or overwritten.
func TestDispatchGuardOriginRecheckMismatch(t *testing.T) {
	cases := []struct {
		name string
		act  func(t *testing.T, marker string) string
	}{
		{"marker removed", func(t *testing.T, marker string) string {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
		{"marker replaced", func(t *testing.T, marker string) string {
			replacement := strings.Repeat("e", 64)
			if err := os.WriteFile(marker, []byte(replacement+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			return replacement
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			clearDispatchGitEnv(f.env)
			f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
			headInit(t, f.env, f.root)
			reopenDispatchWrite(t, filepath.Join(f.root, "changed.txt"), "before send\n")
			marker := filepath.Join(f.root, ".git", snapshotOriginMarker)
			want := ""
			dispatchOriginBeforeRecheck = func() {
				dispatchOriginBeforeRecheck = nil
				want = tc.act(t, marker)
			}
			t.Cleanup(func() { dispatchOriginBeforeRecheck = nil })
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != 0 {
				t.Fatalf("dispatch=%d %s %s", code, out, errText)
			}
			sidecar := dispatch.DispatchSidecar(dispatchComposed(t, out))
			side := readJSONJSObject(t, sidecar)
			if value, ok := side.Get("git_worktree_origin"); ok {
				t.Fatalf("a changed instance still bound an origin: %s", jsonjs.Stringify(value))
			}
			if _, ok := side.Get("git_snapshot_file"); !ok {
				t.Fatalf("the ordinary snapshot is missing from %s", jsonjs.Stringify(side))
			}
			body, err := os.ReadFile(marker)
			if want == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("the recheck regenerated a marker: %q", body)
				}
			} else if err != nil || strings.TrimSpace(string(body)) != want {
				t.Fatalf("marker = %q (%v), want the planted %q untouched", body, err, want)
			}
		})
	}
}
