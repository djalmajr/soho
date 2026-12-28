//go:build !windows

package queue

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func enqueueSpec(t *testing.T, o Options, label string, spec EnqueueSpec) *Ticket {
	t.Helper()
	tk, err := EnqueueWith(o, PriorityNormal, label, "proj", spec)
	if err != nil {
		t.Fatalf("EnqueueWith %s: %v", label, err)
	}
	time.Sleep(2 * time.Millisecond)
	return tk
}

func mustAcquire(t *testing.T, o Options, tk *Ticket) *Hold {
	t.Helper()
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire %s = ok=%v err=%v, want hold", tk.Label, ok, err)
	}
	return hold
}

func mustNotAcquire(t *testing.T, o Options, tk *Ticket) {
	t.Helper()
	if hold, ok, err := TryAcquire(o, tk); err != nil || ok {
		t.Fatalf("TryAcquire %s = ok=%v hold=%v err=%v, want not-ok", tk.Label, ok, hold, err)
	}
}

func TestLockSharedNameSerializes(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 3, Env: platform.EnvFromOS()}
	a := enqueueSpec(t, o, "A", EnqueueSpec{Locks: []string{"screen"}})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Locks: []string{"screen"}})
	c := enqueueSpec(t, o, "C", EnqueueSpec{})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b)
	hc := mustAcquire(t, o, c) // unrelated job runs at the same time
	if err := ha.Release(); err != nil {
		t.Fatal(err)
	}
	hb := mustAcquire(t, o, b)
	_ = hb.Release()
	_ = hc.Release()
}

func TestLockTwoNamesSharedOne(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 3, Env: platform.EnvFromOS()}
	a := enqueueSpec(t, o, "A", EnqueueSpec{Locks: []string{"a", "b"}})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Locks: []string{"b", "c"}})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b) // shares b with holder A
	if err := ha.Release(); err != nil {
		t.Fatal(err)
	}
	hb := mustAcquire(t, o, b)
	_ = hb.Release()
}

func TestLockDuplicateInOneCall(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	tk := enqueueSpec(t, o, "dup", EnqueueSpec{Locks: []string{"screen", "screen"}})
	if len(tk.Locks) != 1 || tk.Locks[0] != "screen" {
		t.Fatalf("dedupe locks = %v, want [screen]", tk.Locks)
	}
	h := mustAcquire(t, o, tk)
	_ = h.Release()
}

func TestLockParseValidation(t *testing.T) {
	bad := [][]string{
		{"run", "--lock", "Screen", "--", "true"},
		{"run", "--lock", "", "--", "true"},
		{"run", "--lock", strings.Repeat("a", 65), "--", "true"},
		{"run", "--lock", "-x", "--", "true"},
		{"run", "--lock", "a/b", "--", "true"},
		{"run", "--lock"},
	}
	for _, args := range bad {
		if _, problem := parseRunArgs(args); problem == "" {
			t.Fatalf("parseRunArgs(%v) accepted, want usage problem", args)
		}
	}
	// 8 locks accepted, 9 refused.
	eight := []string{"run"}
	for i := 0; i < 8; i++ {
		eight = append(eight, "--lock", "l"+string(rune('a'+i)))
	}
	eight = append(eight, "--", "true")
	if _, problem := parseRunArgs(eight); problem != "" {
		t.Fatalf("8 locks problem = %q, want none", problem)
	}
	nine := []string{"run"}
	for i := 0; i < 9; i++ {
		nine = append(nine, "--lock", "l"+string(rune('a'+i)))
	}
	nine = append(nine, "--", "true")
	if _, problem := parseRunArgs(nine); problem == "" {
		t.Fatal("9 locks accepted, want usage problem")
	}
	req, problem := parseRunArgs([]string{"run", "--lock=port-9423", "--lock", "screen", "--alone", "--parallel", "--", "true"})
	if problem != "" {
		t.Fatalf("valid parse problem = %q", problem)
	}
	if strings.Join(req.locks, ",") != "port-9423,screen" || !req.alone || !req.parallel {
		t.Fatalf("req locks=%v alone=%v parallel=%v", req.locks, req.alone, req.parallel)
	}
	if _, problem := parseRunArgs([]string{"run", "--lock", strings.Repeat("a", 64), "--", "true"}); problem != "" {
		t.Fatalf("64-char lock problem = %q, want none", problem)
	}
}

func TestAloneWaitsForAllSlots(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	h1 := mustAcquire(t, o, enqueueSpec(t, o, "H1", EnqueueSpec{}))
	alone := enqueueSpec(t, o, "alone", EnqueueSpec{Alone: true})
	mustNotAcquire(t, o, alone) // one slot still busy
	if err := h1.Release(); err != nil {
		t.Fatal(err)
	}
	h := mustAcquire(t, o, alone)
	_ = h.Release()
}

func TestAloneHeadBlocksAll(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	holder := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{}))
	alone := enqueueSpec(t, o, "alone-first", EnqueueSpec{Alone: true})
	later := enqueueSpec(t, o, "later", EnqueueSpec{})
	mustNotAcquire(t, o, alone) // busy slot: alone waits for all free
	mustNotAcquire(t, o, later) // head alone holds back later jobs
	if err := holder.Release(); err != nil {
		t.Fatal(err)
	}
	h := mustAcquire(t, o, alone)
	_ = h.Release()
	h2 := mustAcquire(t, o, later)
	_ = h2.Release()
}

func TestAloneBehindHeadPasses(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 3, Env: platform.EnvFromOS()}
	holder := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Locks: []string{"screen"}}))
	head := enqueueSpec(t, o, "head", EnqueueSpec{Locks: []string{"screen"}})
	alone := enqueueSpec(t, o, "alone-second", EnqueueSpec{Alone: true})
	third := enqueueSpec(t, o, "third", EnqueueSpec{})
	mustNotAcquire(t, o, head)  // held back by the holder's lock
	mustNotAcquire(t, o, alone) // busy slot: alone waits for all free
	// Behind the head, alone holds back nobody: third is first
	// grantable and passes both blocked jobs.
	h3 := mustAcquire(t, o, third)
	if err := h3.Release(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Release()
	hh := mustAcquire(t, o, head)
	_ = hh.Release()
	ha := mustAcquire(t, o, alone)
	_ = ha.Release()
}

func TestAloneHolderBlocksAll(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	h := mustAcquire(t, o, enqueueSpec(t, o, "alone-holder", EnqueueSpec{Alone: true}))
	mustNotAcquire(t, o, enqueueSpec(t, o, "other", EnqueueSpec{}))
	_ = h.Release()
}

func TestParallelSameRepoSerializesWithoutParallel(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-a"})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-b"})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b)
	_ = ha.Release()
	hb := mustAcquire(t, o, b)
	_ = hb.Release()
}

func TestParallelBothParallelDifferentWorktrees(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-a", Parallel: true})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-b", Parallel: true})
	ha := mustAcquire(t, o, a)
	hb := mustAcquire(t, o, b)
	_ = ha.Release()
	_ = hb.Release()
}

func TestParallelOneParallelOnlyStillSerializes(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-a", Parallel: true})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-b"})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b) // both must say --parallel
	_ = ha.Release()
}

func TestParallelSameWorktreeNever(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt", Parallel: true})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt", Parallel: true})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b) // same worktree, even with --parallel
	_ = ha.Release()
}

func TestPassHeldBackDoesNotBlockUnrelated(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 3, Env: platform.EnvFromOS()}
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Locks: []string{"screen"}}))
	blocked := enqueueSpec(t, o, "blocked", EnqueueSpec{Locks: []string{"screen"}})
	free := enqueueSpec(t, o, "free", EnqueueSpec{})
	mustNotAcquire(t, o, blocked)
	hf := mustAcquire(t, o, free) // passes the blocked job
	_ = hf.Release()
	_ = h.Release()
	hb := mustAcquire(t, o, blocked)
	_ = hb.Release()
}

func TestPassTakenClaimBlocksLater(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 3, Env: platform.EnvFromOS()}
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Locks: []string{"screen"}}))
	blocked := enqueueSpec(t, o, "blocked", EnqueueSpec{Locks: []string{"screen"}})
	second := enqueueSpec(t, o, "second", EnqueueSpec{Locks: []string{"screen"}})
	mustNotAcquire(t, o, blocked)
	mustNotAcquire(t, o, second) // blocked job's claim is taken
	_ = h.Release()
	hb := mustAcquire(t, o, blocked)
	mustNotAcquire(t, o, second)
	_ = hb.Release()
}

func TestPassChainTakenClaims(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 3, Env: platform.EnvFromOS()}
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder-a", EnqueueSpec{Locks: []string{"a"}}))
	w1 := enqueueSpec(t, o, "w-ab", EnqueueSpec{Locks: []string{"a", "b"}})
	w2 := enqueueSpec(t, o, "w-bc", EnqueueSpec{Locks: []string{"b", "c"}})
	w3 := enqueueSpec(t, o, "w-c", EnqueueSpec{Locks: []string{"c"}})
	mustNotAcquire(t, o, w1) // a held
	mustNotAcquire(t, o, w2) // b taken by w1
	mustNotAcquire(t, o, w3) // c taken by w2
	_ = h.Release()
	h1 := mustAcquire(t, o, w1)
	mustNotAcquire(t, o, w2)
	_ = h1.Release()
	h2 := mustAcquire(t, o, w2)
	_ = h2.Release()
	h3 := mustAcquire(t, o, w3)
	_ = h3.Release()
}

func TestPassTakenLockFromBlockedRepoWaiter(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	// Holder of repository R1; A is blocked by that repository and
	// asks for lock x; B asks only for lock x from another
	// repository. B must be held back by A's taken claim, not by
	// the holder (which shares neither repository nor lock with B).
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Repo: "/repo-r1", Worktree: "/wt-holder"}))
	a := enqueueSpec(t, o, "blocked-repo", EnqueueSpec{Repo: "/repo-r1", Worktree: "/wt-a", Locks: []string{"x"}})
	b := enqueueSpec(t, o, "b", EnqueueSpec{Repo: "/repo-r2", Worktree: "/wt-b", Locks: []string{"x"}})
	mustNotAcquire(t, o, a)
	mustNotAcquire(t, o, b)
	_ = h.Release()
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b)
	_ = ha.Release()
	hb := mustAcquire(t, o, b)
	_ = hb.Release()
}

func TestPassHeldBackJobHoldsBackNothingElse(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Locks: []string{"screen"}}))
	blocked := enqueueSpec(t, o, "blocked", EnqueueSpec{Locks: []string{"screen"}})
	other := enqueueSpec(t, o, "other", EnqueueSpec{Locks: []string{"device"}})
	mustNotAcquire(t, o, blocked)
	ho := mustAcquire(t, o, other) // different lock passes
	_ = ho.Release()
	_ = h.Release()
	hb := mustAcquire(t, o, blocked)
	_ = hb.Release()
}

func TestLockLeavesWithSlotAfterRecordRemoval(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Locks: []string{"screen"}}))
	// Supervisor exits normally: record removed, lock file meta kept.
	if err := os.Remove(slotRecordPath(qdir, h.Slot)); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 2 || !snap.Holders[0].Held {
		t.Fatalf("holders after record removal = %+v, want slot 0 held", snap.Holders)
	}
	if len(snap.Holders[0].Ticket.Locks) != 1 || snap.Holders[0].Ticket.Locks[0] != "screen" {
		t.Fatalf("holder locks from lock file = %v, want [screen]", snap.Holders[0].Ticket.Locks)
	}
	waiterScreen := enqueueSpec(t, o, "waiter-screen", EnqueueSpec{Locks: []string{"screen"}})
	mustNotAcquire(t, o, waiterScreen)
	other := mustAcquire(t, o, enqueueSpec(t, o, "waiter-other", EnqueueSpec{}))
	_ = other.Release()
	// Release keeps the lock-file contents but frees the lock; stale
	// names must not block the next job.
	if err := h.Release(); err != nil {
		t.Fatal(err)
	}
	next := mustAcquire(t, o, waiterScreen)
	_ = next.Release()
}

func TestLockOldRecordWithoutFields(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	// A holder with a lock, then an old-format ticket (no new fields).
	h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Locks: []string{"screen"}}))
	// Hand-write an old ticket JSON matching its file name.
	now := time.Now().UTC()
	pid := os.Getpid()
	name := ticketName(PriorityNormal, now, pid)
	data := []byte(`{"priority":2,"arrival_ns":` + itoa(now.UnixNano()) + `,"pid":` + itoa(int64(pid)) + `,"identity":"","label":"old-waiter","project":"proj"}`)
	if err := os.WriteFile(filepath.Join(waitingDir(qdir), name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	tk := &Ticket{Name: name, Priority: PriorityNormal, Arrival: now, PID: pid, Label: "old-waiter", Project: "proj", dir: qdir}
	// Old record has no known repository and no lock: it takes a slot.
	hold := mustAcquire(t, o, tk)
	_ = hold.Release()
	_ = h.Release()
}

func TestLockNewRecordReadableByOldReader(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	tk := enqueueSpec(t, o, "new", EnqueueSpec{Locks: []string{"screen"}, Alone: true, Parallel: true, Repo: "/repo", Worktree: "/wt"})
	raw, err := os.ReadFile(filepath.Join(waitingDir(qdir), tk.Name))
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatalf("new record not JSON: %v", err)
	}
	if old["locks"] == nil || old["alone"] == nil {
		t.Fatalf("new record missing fields: %s", raw)
	}
	// An old reader (decoding only old fields) still works.
	var oldView struct {
		Priority int    `json:"priority"`
		Label    string `json:"label"`
	}
	if err := json.Unmarshal(raw, &oldView); err != nil || oldView.Label != "new" {
		t.Fatalf("old view = %+v err=%v", oldView, err)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@b.c", "GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@b.c")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

func TestResolveIdentityNonGitAndGit(t *testing.T) {
	plain := filepath.Join(t.TempDir(), "plain", "sub")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, wt := ResolveIdentity(plain)
	if repo != plain || wt != plain {
		t.Fatalf("non-git identity = %q %q, want %q", repo, wt, plain)
	}
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	runGit(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, wt = ResolveIdentity(sub)
	if wt != canonicalPath(root) {
		t.Fatalf("worktree = %q, want %q", wt, canonicalPath(root))
	}
	if repo != canonicalPath(filepath.Join(root, ".git")) {
		t.Fatalf("repo = %q, want %q", repo, canonicalPath(filepath.Join(root, ".git")))
	}
}

func TestResolveIdentityLinkedWorktree(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	runGit(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	wtPath := filepath.Join(t.TempDir(), "linked")
	runGit(t, root, "worktree", "add", "-q", wtPath, "HEAD")
	repo1, wt1 := ResolveIdentity(root)
	repo2, wt2 := ResolveIdentity(filepath.Join(wtPath, "deep"))
	if repo1 != repo2 {
		t.Fatalf("linked worktree repo = %q, want main repo %q", repo2, repo1)
	}
	if wt1 == wt2 || wt2 != canonicalPath(wtPath) {
		t.Fatalf("linked worktree = %q (main %q), want %q", wt2, wt1, canonicalPath(wtPath))
	}
}

func TestResolveIdentitySubmodule(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	runGit(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	subrepo := t.TempDir()
	runGit(t, subrepo, "init", "-q")
	runGit(t, subrepo, "commit", "-q", "--allow-empty", "-m", "init")
	runGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", subrepo, "submod")
	superRepo, _ := ResolveIdentity(root)
	modRepo, modWt := ResolveIdentity(filepath.Join(root, "submod"))
	if modRepo == superRepo {
		t.Fatalf("submodule repo = %q, want its own, not the superproject %q", modRepo, superRepo)
	}
	if modWt != canonicalPath(filepath.Join(root, "submod")) {
		t.Fatalf("submodule worktree = %q, want %q", modWt, canonicalPath(filepath.Join(root, "submod")))
	}
}

func TestResolveIdentityMutationCopy(t *testing.T) {
	copyRoot := filepath.Join(t.TempDir(), "copy")
	if err := os.MkdirAll(copyRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := "project=/some/.git\nsource=/some\ncreated=2026-01-01T00:00:00Z\n"
	if err := os.WriteFile(copyRoot+".soho-origin", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	repo, wt := ResolveIdentity(filepath.Join(copyRoot, "sub"))
	if repo != "/some/.git" || wt != canonicalPath(copyRoot) {
		t.Fatalf("mutation copy identity = %q %q, want /some/.git %q", repo, wt, canonicalPath(copyRoot))
	}
}

func TestLockRunWaitingLineNamesLock(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 2,
		append([]string{"run", "--label", "app: ui tests", "--lock", "screen"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	_ = waitFile(t, pidFile)
	waiter := startQueueRun(t, p, qdir, 2,
		append([]string{"run", "--label", "web: e2e", "--lock", "screen"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	_ = waitForWaiting(t, Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}, "web: e2e")
	time.Sleep(400 * time.Millisecond)
	if se := waiter.stderr(); !strings.Contains(se, `lock screen held by "app: ui tests"`) {
		t.Fatalf("waiter stderr = %q, want lock screen held by the holder", se)
	}
	killPayloadPid(t, pidFile)
	if code := holder.waitCode(t); code != 137 {
		t.Fatalf("holder = %d (stderr=%q), want 137", code, holder.stderr())
	}
	if code := waiter.waitCode(t); code != 0 {
		t.Fatalf("waiter = %d (stderr=%q)", code, waiter.stderr())
	}
}

func TestLockStatusJSONAndText(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	// Holder and waiter with the same lock; waiter enqueued after holder.
	h := mustAcquire(t, o, enqueueSpec(t, o, "web: e2e", EnqueueSpec{Locks: []string{"screen"}}))
	defer func() { _ = h.Release() }()
	_ = enqueueSpec(t, o, "app: ui", EnqueueSpec{Locks: []string{"screen"}})
	// Status through the CLI surface.
	var out, errBuf strings.Builder
	code := Status([]string{"status", "--json"}, RunConfig{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	raw := out.String()
	if !strings.Contains(raw, `"locks":["screen"]`) || !strings.Contains(raw, `"blocked_by"`) {
		t.Fatalf("status json = %s", raw)
	}
	var doc struct {
		Waiting []struct {
			Locks     []string `json:"locks"`
			BlockedBy []string `json:"blocked_by"`
		} `json:"waiting"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || len(doc.Waiting) != 1 {
		t.Fatalf("status json decode = %v doc=%+v raw=%s", err, doc, raw)
	}
	if len(doc.Waiting[0].Locks) != 1 || doc.Waiting[0].Locks[0] != "screen" ||
		len(doc.Waiting[0].BlockedBy) == 0 || !strings.HasPrefix(doc.Waiting[0].BlockedBy[0], `waiting for lock screen, held by "web: e2e"`) {
		t.Fatalf("waiting = %+v, want lock screen blocked by web: e2e", doc.Waiting[0])
	}
	if !strings.Contains(raw, `"schema":1`) {
		t.Fatalf("status json schema changed: %s", raw)
	}
	out.Reset()
	if code := Status([]string{"status"}, RunConfig{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}, &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d err=%q", code, errBuf.String())
	}
	text := out.String()
	if !strings.Contains(text, "screen") || !strings.Contains(text, `waiting for lock screen, held by "web: e2e"`) {
		t.Fatalf("status text = %q", text)
	}
}
