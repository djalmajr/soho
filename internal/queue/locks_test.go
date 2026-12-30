//go:build !windows

package queue

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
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

// fitOptions is the Options of a lock test with a fake machine that
// never holds a job back: 64 GiB of memory and 16 cores, all of it
// available, and an empty process table. Lock, alone and parallel
// rules are what these tests exercise; the machine is not.
func fitOptions(qdir string, slots int) Options {
	return Options{Dir: qdir, Slots: slots, Env: platform.EnvFromOS(),
		MachineReader: func() hostpressure.Machine {
			return hostpressure.Machine{
				LoadOneMinute:        fp(0),
				CPUs:                 ip(16),
				Memory:               "normal",
				MemoryTotalBytes:     ip64(64 << 30),
				MemoryAvailableBytes: ip64(64 << 30),
			}
		},
		ProcReader: func() ([]procInfo, error) { return nil, nil },
	}
}

func ip64(v int64) *int64 { return &v }

func TestLockSharedNameSerializes(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 3)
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
	o := fitOptions(qdir, 3)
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
	o := fitOptions(qdir, 1)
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
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 3)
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
	o := fitOptions(qdir, 2)
	h := mustAcquire(t, o, enqueueSpec(t, o, "alone-holder", EnqueueSpec{Alone: true}))
	mustNotAcquire(t, o, enqueueSpec(t, o, "other", EnqueueSpec{}))
	_ = h.Release()
}

func TestParallelSameRepoSerializesWithoutParallel(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 2)
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-a", Parallel: true})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-b", Parallel: true})
	ha := mustAcquire(t, o, a)
	hb := mustAcquire(t, o, b)
	_ = ha.Release()
	_ = hb.Release()
}

func TestParallelOneParallelOnlyStillSerializes(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-a", Parallel: true})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-b"})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b) // both must say --parallel
	_ = ha.Release()
}

func TestParallelSameWorktreeNever(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
	a := enqueueSpec(t, o, "A", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt", Parallel: true})
	b := enqueueSpec(t, o, "B", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt", Parallel: true})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b) // same worktree, even with --parallel
	_ = ha.Release()
}

func TestPassHeldBackDoesNotBlockUnrelated(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 3)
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
	o := fitOptions(qdir, 3)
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
	o := fitOptions(qdir, 3)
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
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 2)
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
	o := fitOptions(qdir, 1)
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
	cmd.Env = append(testutil.HermeticGitEnv(testutil.CleanEnv(t)), "GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@b.c", "GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@b.c")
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
	if repo != fileIdentity(plain) || wt != fileIdentity(plain) {
		t.Fatalf("non-git identity = %q %q, want dev:ino %q", repo, wt, fileIdentity(plain))
	}
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	runGit(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, wt = ResolveIdentity(sub)
	if wt != fileIdentity(root) {
		t.Fatalf("worktree = %q, want dev:ino %q", wt, fileIdentity(root))
	}
	if repo != fileIdentity(filepath.Join(root, ".git")) {
		t.Fatalf("repo = %q, want dev:ino %q", repo, fileIdentity(filepath.Join(root, ".git")))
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
	if wt1 == wt2 || wt2 != fileIdentity(wtPath) {
		t.Fatalf("linked worktree = %q (main %q), want dev:ino %q", wt2, wt1, fileIdentity(wtPath))
	}
}

// A copy with no .git right below .worktrees/ is a worktree of its own
// in the repository around it; two copies never share a worktree.
func TestResolveIdentityCopyBelowWorktrees(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	runGit(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	mkdir := func(parts ...string) string {
		dir := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	one := mkdir(".worktrees", "one")
	oneDeep := mkdir(".worktrees", "one", "pkg", "deep")
	two := mkdir(".worktrees", "two")
	nested := mkdir(".worktrees", "one", ".worktrees", "inner")
	linked := filepath.Join(root, ".worktrees", "linked")
	runGit(t, root, "worktree", "add", "-q", linked, "HEAD")
	linkedDeep := mkdir(".worktrees", "linked", "pkg")
	inLinked := mkdir(".worktrees", "linked", ".worktrees", "copy")
	repo := fileIdentity(filepath.Join(root, ".git"))
	for _, tc := range []struct{ name, cwd, worktree string }{
		{"copy", one, one},
		{"below the copy", oneDeep, one},
		{"another copy", two, two},
		{"a copy inside a copy", nested, nested},
		{"a real worktree", linkedDeep, linked},
		{"a copy inside a real worktree", inLinked, inLinked},
		{"the .worktrees folder", filepath.Join(root, ".worktrees"), root},
		{"the checkout", root, root},
	} {
		gotRepo, gotWt := ResolveIdentity(tc.cwd)
		if gotRepo != repo || gotWt != fileIdentity(tc.worktree) {
			t.Errorf("%s: identity = %q %q, want repository %q and worktree %q", tc.name, gotRepo, gotWt, repo, fileIdentity(tc.worktree))
		}
	}
	// A copy with its own .git keeps being a repository of its own.
	runGit(t, two, "init", "-q")
	if gotRepo, gotWt := ResolveIdentity(two); gotRepo != fileIdentity(filepath.Join(two, ".git")) || gotWt != fileIdentity(two) {
		t.Errorf("copy with .git: identity = %q %q, want its own", gotRepo, gotWt)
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
	if modWt != fileIdentity(filepath.Join(root, "submod")) {
		t.Fatalf("submodule worktree = %q, want dev:ino %q", modWt, fileIdentity(filepath.Join(root, "submod")))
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
	if repo != "/some/.git" || wt != fileIdentity(copyRoot) {
		t.Fatalf("mutation copy identity = %q %q, want /some/.git (project folder gone: path fallback) and dev:ino %q", repo, wt, fileIdentity(copyRoot))
	}
}

func TestIdentityCaseAndSymlinkOneFolder(t *testing.T) {
	base := t.TempDir()
	plain := filepath.Join(base, "RealRepo")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
	repoReal, wtReal := ResolveIdentity(plain)
	repoLink, wtLink := ResolveIdentity(link)
	if repoReal != repoLink || wtReal != wtLink {
		t.Fatalf("symlink identity = %q/%q, want same as %q/%q", repoLink, wtLink, repoReal, wtReal)
	}
	if _, err := os.Stat(filepath.Join(base, "REALREPO")); err == nil {
		// Case-insensitive volume: the upper-case spelling is the
		// same folder and must give the same identity.
		repoUpper, wtUpper := ResolveIdentity(filepath.Join(base, "REALREPO"))
		if repoUpper != repoReal || wtUpper != wtReal {
			t.Fatalf("case identity = %q/%q, want same as %q/%q", repoUpper, wtUpper, repoReal, wtReal)
		}
	} // else: case-sensitive disk, the case variant is another folder.

	// Same through Git: a symlinked checkout root is one worktree.
	runGit(t, plain, "init", "-q")
	runGit(t, plain, "commit", "-q", "--allow-empty", "-m", "init")
	repoReal, wtReal = ResolveIdentity(plain)
	repoLink, wtLink = ResolveIdentity(link)
	if repoReal != repoLink || wtReal != wtLink {
		t.Fatalf("git symlink identity = %q/%q, want same as %q/%q", repoLink, wtLink, repoReal, wtReal)
	}
	if _, err := os.Stat(filepath.Join(base, "REALREPO")); err == nil {
		repoUpper, wtUpper := ResolveIdentity(filepath.Join(base, "REALREPO"))
		if repoUpper != repoReal || wtUpper != wtReal {
			t.Fatalf("git case identity = %q/%q, want same as %q/%q", repoUpper, wtUpper, repoReal, wtReal)
		}
	}
	// A text (older-version) identity never matches a dev:ino one.
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
	old := enqueueSpec(t, o, "old-text", EnqueueSpec{Repo: "/some/.git", Worktree: "/some"})
	newID := enqueueSpec(t, o, "new-id", EnqueueSpec{Repo: repoReal, Worktree: wtReal})
	h1 := mustAcquire(t, o, old)
	h2 := mustAcquire(t, o, newID) // no conflict across identity forms
	_ = h1.Release()
	_ = h2.Release()
}

func TestIdentityRemovedFolderKeepsIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, wt := ResolveIdentity(dir)
	if repo == "" || wt == "" {
		t.Fatalf("identity of existing folder = %q %q", repo, wt)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	repo2, wt2 := ResolveIdentity(dir)
	if repo2 == "" || wt2 == "" {
		t.Fatalf("removed folder identity = %q %q, want path fallback", repo2, wt2)
	}
	// The enqueued identity survives removal: two tickets carrying
	// the stored identity still conflict with each other.
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
	a := enqueueSpec(t, o, "a", EnqueueSpec{Repo: repo, Worktree: wt})
	b := enqueueSpec(t, o, "b", EnqueueSpec{Repo: repo, Worktree: wt})
	ha := mustAcquire(t, o, a)
	mustNotAcquire(t, o, b)
	_ = ha.Release()
}

func TestRetiredSlotStillBlocksLock(t *testing.T) {
	qdir, _ := queueDir(t)
	o3 := fitOptions(qdir, 3)
	h0 := mustAcquire(t, o3, enqueueSpec(t, o3, "slot0", EnqueueSpec{}))
	h1 := mustAcquire(t, o3, enqueueSpec(t, o3, "slot1", EnqueueSpec{}))
	screen := mustAcquire(t, o3, enqueueSpec(t, o3, "screen-holder", EnqueueSpec{Locks: []string{"screen"}}))
	if screen.Slot != 2 {
		t.Fatalf("screen holder slot = %d, want 2", screen.Slot)
	}
	// Free the configured slots; slot 2 stays held.
	_ = h0.Release()
	_ = h1.Release()
	// Shrink: only slot 0 is configured now. The retired slot 2 is
	// never granted, but its lock still blocks a screen waiter, and
	// its held slot still counts toward the limit of 1: a job without
	// the lock waits too, and starts on slot 0 only once the retired
	// holder ends.
	o1 := fitOptions(qdir, 1)
	waiter := enqueueSpec(t, o1, "screen-waiter", EnqueueSpec{Locks: []string{"screen"}})
	mustNotAcquire(t, o1, waiter)
	plain := enqueueSpec(t, o1, "plain", EnqueueSpec{})
	mustNotAcquire(t, o1, plain) // one held slot, limit 1
	// Status with the shrunk count shows the retired holder.
	var out, errBuf strings.Builder
	if code := Status([]string{"status", "--json"}, RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"slot":2`) || !strings.Contains(out.String(), `"locks":["screen"]`) {
		t.Fatalf("status after shrink = %s, want retired slot 2 holder with screen", out.String())
	}
	if err := screen.Release(); err != nil {
		t.Fatal(err)
	}
	if err := waiter.Remove(); err != nil {
		t.Fatal(err)
	}
	h := mustAcquire(t, o1, plain)
	if h.Slot != 0 {
		t.Fatalf("plain job slot = %d, want configured slot 0", h.Slot)
	}
	_ = h.Release()
}

// TestRetiredSlotFirstNumberAboveTheCount: the slot with the number of
// queue_slots itself, the first one that no longer counts, still blocks.
func TestRetiredSlotFirstNumberAboveTheCount(t *testing.T) {
	qdir, _ := queueDir(t)
	o3 := fitOptions(qdir, 3)
	h0 := mustAcquire(t, o3, enqueueSpec(t, o3, "slot0", EnqueueSpec{}))
	h1 := mustAcquire(t, o3, enqueueSpec(t, o3, "slot1", EnqueueSpec{}))
	screen := mustAcquire(t, o3, enqueueSpec(t, o3, "screen-holder", EnqueueSpec{Locks: []string{"screen"}}))
	if screen.Slot != 2 {
		t.Fatalf("screen holder slot = %d, want 2", screen.Slot)
	}
	_ = h0.Release()
	_ = h1.Release()
	cfg := RunConfig{Dir: qdir, Slots: 2, Env: platform.EnvFromOS()}
	o2 := fitOptions(qdir, 2)
	mustNotAcquire(t, o2, enqueueSpec(t, o2, "screen-waiter", EnqueueSpec{Locks: []string{"screen"}}))
	var out, errBuf strings.Builder
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"slot":2`) || !strings.Contains(out.String(), "screen-holder") {
		t.Fatalf("status = %s, want the holder of slot 2", out.String())
	}
	snap, err := Read(o2)
	if err != nil || len(snap.Holders) != 3 || !snap.Holders[2].Held {
		t.Fatalf("holders = %+v err=%v, want slot 2 held", snap.Holders, err)
	}
	_ = screen.Release()
}

// TestIdentityThroughALinkBelowTheRoot: a link from outside to a folder
// inside a worktree, a repository whose .git is a link, and a link into a
// mutation copy give the identity of the real folder.
func TestIdentityThroughALinkBelowTheRoot(t *testing.T) {
	base := t.TempDir()
	check := func(name, real string) {
		t.Helper()
		link := filepath.Join(base, "link-"+name)
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		repo, wt := ResolveIdentity(real)
		lrepo, lwt := ResolveIdentity(link)
		if repo == "" || repo != lrepo || wt != lwt {
			t.Fatalf("%s: real = %q %q, through the link = %q %q", name, repo, wt, lrepo, lwt)
		}
	}
	root := filepath.Join(base, "repo")
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "-q")
	rootRepo, rootWt := ResolveIdentity(root)
	if repo, wt := ResolveIdentity(sub); repo != rootRepo || wt != rootWt {
		t.Fatalf("subfolder = %q %q, root = %q %q", repo, wt, rootRepo, rootWt)
	}
	check("sub", sub)

	moved := filepath.Join(base, "gitlink")
	inside := filepath.Join(moved, "x")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".git"), filepath.Join(moved, ".git")); err != nil {
		t.Fatal(err)
	}
	if repo, wt := ResolveIdentity(inside); repo != rootRepo || wt != fileIdentity(moved) {
		t.Fatalf(".git link = %q %q, want %q %q", repo, wt, rootRepo, fileIdentity(moved))
	}

	copyRoot := filepath.Join(base, "copy")
	copySub := filepath.Join(copyRoot, "c")
	if err := os.MkdirAll(copySub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyRoot+".soho-origin", []byte("project="+root+"/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if repo, wt := ResolveIdentity(copySub); repo != rootRepo || wt != fileIdentity(copyRoot) {
		t.Fatalf("copy = %q %q, want %q %q", repo, wt, rootRepo, fileIdentity(copyRoot))
	}
	check("copy", copySub)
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
	o := fitOptions(qdir, 2)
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

func TestRetiredSlotFileAboveLimitAndSymlink(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 1)
	// A held lock file far above the configured count is shown
	// while held and never granted, and it counts toward the
	// limit: with one held slot and a limit of 1, an unrelated
	// job waits too, and starts on slot 0 once the file frees.
	high := slotLockPath(qdir, 999)
	f, err := os.OpenFile(high, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }()
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, h := range snap.Holders {
		if h.Slot == 999 && h.Held {
			found = true
		}
	}
	if !found {
		t.Fatalf("holders = %+v, want held slot 999", snap.Holders)
	}
	plain := enqueueSpec(t, o, "plain", EnqueueSpec{})
	mustNotAcquire(t, o, plain) // one held slot, limit 1
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	h := mustAcquire(t, o, plain)
	if h.Slot != 0 {
		t.Fatalf("plain slot = %d, want 0", h.Slot)
	}
	_ = h.Release()
	// A symlinked slot file is not a holder.
	link := slotLockPath(qdir, 5)
	if err := os.Symlink(high, link); err != nil {
		t.Fatal(err)
	}
	snap, err = Read(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range snap.Holders {
		if h.Slot == 5 {
			t.Fatalf("symlinked slot 5 surfaced as holder: %+v", h)
		}
	}
}

func TestRunWaitingLineSlotFullOldText(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	_ = waitFile(t, pidFile)
	// The waiter runs from a different project, so it conflicts
	// with the holder on nothing: only the slot-full holder line
	// names it, byte for byte.
	other := projectDir(t)
	waiter := startQueueRun(t, other, qdir, 1,
		append([]string{"run", "--label", "waiter"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	_ = waitForWaiting(t, Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, "waiter")
	time.Sleep(400 * time.Millisecond)
	snap, err := Read(Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()})
	if err != nil || len(snap.Holders) != 1 || !snap.Holders[0].Held {
		t.Fatalf("snapshot holders = %+v err=%v", snap.Holders, err)
	}
	want := regexp.MustCompile(`^soho queue: \d{2}:\d{2}:\d{2} waiting: position 1 of 1; slot held by holder \(` +
		regexp.QuoteMeta(canonicalPath(p)) + `, pid ` + strconv.Itoa(holder.cmd.Process.Pid) + `\) since ` +
		snap.Holders[0].Since.Local().Format("15:04") + `$`)
	for _, line := range strings.Split(waiter.stderr(), "\n") {
		if want.MatchString(line) {
			killPayloadPid(t, pidFile)
			if code := holder.waitCode(t); code != 137 {
				t.Fatalf("holder = %d (stderr=%q), want 137", code, holder.stderr())
			}
			if code := waiter.waitCode(t); code != 0 {
				t.Fatalf("waiter = %d (stderr=%q)", code, waiter.stderr())
			}
			return
		}
	}
	t.Fatalf("waiter stderr = %q, want a whole old slot-full line for pid %d since %s",
		waiter.stderr(), holder.cmd.Process.Pid, snap.Holders[0].Since.Local().Format("15:04"))
}

func TestReadableRecordIgnoresStaleSlotMetaLocks(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
	first := mustAcquire(t, o, enqueueSpec(t, o, "first-screen", EnqueueSpec{Locks: []string{"screen"}}))
	if err := first.Release(); err != nil { // lock-file meta keeps screen
		t.Fatal(err)
	}
	// Hold slot 0 manually (its lock file still carries the stale
	// screen meta) while a readable holder record with no locks
	// says the holder asks for nothing. The record must win.
	f, err := os.OpenFile(slotLockPath(qdir, 0), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }()
	if err := writeHolderRecord(qdir, 0, Ticket{
		Priority: PriorityNormal, Arrival: time.Now().UTC().Add(-time.Minute), PID: os.Getpid(),
		Label: "second-plain", Project: "proj",
	}, time.Now().UTC().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil || len(snap.Holders) < 1 || !snap.Holders[0].Held {
		t.Fatalf("holders = %+v err=%v", snap.Holders, err)
	}
	if len(snap.Holders[0].Ticket.Locks) != 0 {
		t.Fatalf("holder locks = %v, want none (readable record beats stale lock-file meta)", snap.Holders[0].Ticket.Locks)
	}
	third := mustAcquire(t, o, enqueueSpec(t, o, "third-screen", EnqueueSpec{Locks: []string{"screen"}}))
	_ = third.Release()
}

func TestRecordLockNamesRevalidated(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 1)
	now := time.Now().UTC()
	if err := writeHolderRecord(qdir, 0, Ticket{
		Priority: PriorityNormal, Arrival: now.Add(-time.Minute), PID: os.Getpid(),
		Label: "holder", Project: "proj",
		Locks: []string{"screen", "bad\nname", "UPPER", "ok-1", "with space"},
	}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	got := snap.Holders[0].Ticket.Locks
	if len(got) != 2 || got[0] != "screen" || got[1] != "ok-1" {
		t.Fatalf("holder locks after revalidation = %q, want [screen ok-1]", got)
	}
	// The same applies to a waiting ticket record.
	writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: now, PID: os.Getpid(),
		Label: "waiter", Project: "proj", Locks: []string{"good", "bad\ttab"},
	})
	snap, err = Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Waiting) != 1 || len(snap.Waiting[0].Locks) != 1 || snap.Waiting[0].Locks[0] != "good" {
		t.Fatalf("waiting locks after revalidation = %+v, want [good]", snap.Waiting)
	}
	var out, errBuf strings.Builder
	if code := Status([]string{"status"}, RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d err=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), "bad") {
		t.Fatalf("status text leaks an invalid lock name: %q", out.String())
	}
}
