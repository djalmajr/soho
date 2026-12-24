package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

func soh838File(t *testing.T, content string, parts ...string) string {
	t.Helper()
	file := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func soh838Age(t *testing.T, paths ...string) {
	t.Helper()
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, path := range paths {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

// soh838Index is an index.tsv with one line, in the form that wait writes.
func soh838Index(kept string) string {
	return "/copies/one/" + kept + "\t" + kept + "\t" + strings.Repeat("0a", 32) + "\n"
}

func soh838Gone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err != nil
}

// E2, the whole round trip: wait keeps the cited log, release --close removes
// the copy, and the kept file still has the bytes and the hash of the index.
func TestSoh838EvidenceSurvivesRelease(t *testing.T) {
	f := newCopiesFixture(t, []fakecli.Rule{
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		{Argv: []string{"pane", "close", "p-worker"}},
	})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	state := filepath.Join(f.state, "ws")
	addReleaseReport(t, state, "worker", false)
	copyDir := filepath.Join(f.tmp, "soho-mutation-evidence")
	log := soh838File(t, "mutant killed\n", copyDir, "logs", "run.log")
	f.writeCopies(t, []core.CopyRow{{Path: copyDir, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}})
	soh838File(t, "# Report\n\n- [done] see `"+log+"`\n", state, "reports", "worker.md")

	code, out, stderr := f.run(t, f.env, "wait", "worker", "--timeout", "5000")
	if code != 0 || !strings.Contains(out, `"evidence_kept":1`) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	code, out, stderr = f.run(t, f.env, "release", "worker", "--close", "--keep-procs")
	if code != 0 || !soh838Gone(t, copyDir) {
		t.Fatalf("release exit=%d stdout=%q stderr=%q; want the copy removed", code, out, stderr)
	}
	folder := filepath.Join(state, "reports", "worker.evidence")
	kept, err := os.ReadFile(filepath.Join(folder, "logs", "run.log"))
	if err != nil || string(kept) != "mutant killed\n" {
		t.Fatalf("kept file = %q, err=%v", kept, err)
	}
	sum := sha256.Sum256(kept)
	index, err := os.ReadFile(filepath.Join(folder, "index.tsv"))
	if err != nil || string(index) != log+"\tlogs/run.log\t"+hex.EncodeToString(sum[:])+"\n" {
		t.Fatalf("index = %q, err=%v", index, err)
	}
}

// E6: clean removes the folder with its report, keeps it while the report
// stays, however old its files are, and removes an old folder without report.
func TestSoh838CleanTreatsTheFolderWithItsReport(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	reports := filepath.Join(state, "reports")
	folder := func(name string, age bool) string {
		dir := filepath.Join(reports, name)
		files := []string{soh838File(t, "log", dir, "logs", "run.md"), soh838File(t, soh838Index("logs/run.md"), dir, "index.tsv")}
		if age {
			soh838Age(t, append(files, filepath.Join(dir, "logs"), dir)...)
		}
		return dir
	}
	oldReport := soh838File(t, "# Report\n", reports, "old-20261101T100000.md")
	soh838Age(t, oldReport)
	oldFolder := folder("old-20261101T100000.evidence", false)
	newReport := soh838File(t, "# Report\n", reports, "new-20261224T100000.md")
	newFolder := folder("new-20261224T100000.evidence", true)
	oldOrphan, newOrphan := folder("gone-20261101T100000.evidence", true), folder("gone-20261224T100000.evidence", false)
	oldStage, newStage := folder(".soho-evidence-A.tmp", true), folder(".soho-evidence-B.tmp", false)
	nestedReport := soh838File(t, "# Report\n", reports, "old", "old-20261101T110000.md")
	soh838Age(t, nestedReport)
	nestedFolder := folder(filepath.Join("old", "old-20261101T110000.evidence"), false)

	code, out, stderr := runCommandOutput(t, []string{"clean", "--older-than", "7"}, env)
	if code != 0 {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	for _, path := range []string{oldReport, oldFolder, oldOrphan, oldStage, nestedReport, nestedFolder} {
		if !soh838Gone(t, path) {
			t.Errorf("%s stayed", path)
		}
	}
	for _, path := range []string{newReport, newOrphan, newStage, filepath.Join(newFolder, "logs", "run.md"), filepath.Join(newFolder, "index.tsv")} {
		if soh838Gone(t, path) {
			t.Errorf("%s was removed", path)
		}
	}
	// Two reports, and two files in each of the four folders.
	if !strings.Contains(out, "removed 10 files older than 7 days") {
		t.Errorf("stdout=%q, want 10 files", out)
	}
}

// A link with the name of the folder never makes clean remove its target.
func TestSoh838CleanDoesNotFollowALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a link needs a right that the runner does not have")
	}
	env, state := newCleanWaitFixture(t)
	outside := t.TempDir()
	secret := soh838File(t, "keep me", outside, "secret")
	report := soh838File(t, "# Report\n", state, "reports", "old-20261101T100000.md")
	soh838Age(t, report, secret)
	if err := os.Symlink(outside, filepath.Join(state, "reports", "old-20261101T100000.evidence")); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := runCommandOutput(t, []string{"clean"}, env); code != 0 || !soh838Gone(t, report) {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if soh838Gone(t, secret) {
		t.Fatal("clean followed the link")
	}
}

// F5: a folder with the suffix that wait did not write follows the rule of
// every other folder: each file by its own age, with or without a report.
func TestSoh838CleanLeavesAForeignFolderToTheFileRule(t *testing.T) {
	for name, index := range map[string]string{"no-index": "", "other-index": "path\tnote\n", "bad-hash": "/a\tb\t" + strings.Repeat("zz", 32) + "\n"} {
		for _, withReport := range []bool{false, true} {
			t.Run(name+map[bool]string{true: "-report"}[withReport], func(t *testing.T) {
				env, state := newCleanWaitFixture(t)
				reports := filepath.Join(state, "reports")
				dir := filepath.Join(reports, "notes.evidence")
				fresh := soh838File(t, "today", dir, "sub", "today.log")
				old := soh838File(t, "old", dir, "sub", "old.log")
				soh838Age(t, old)
				if index != "" {
					soh838File(t, index, dir, "index.tsv")
				}
				if withReport {
					soh838Age(t, soh838File(t, "# Report\n", reports, "notes.md"))
				}
				soh838Age(t, filepath.Join(dir, "sub"), dir)
				code, out, stderr := runCommandOutput(t, []string{"clean"}, env)
				if code != 0 || soh838Gone(t, fresh) || !soh838Gone(t, old) {
					t.Fatalf("clean exit=%d fresh gone=%v old gone=%v stdout=%q stderr=%q", code, soh838Gone(t, fresh), soh838Gone(t, old), out, stderr)
				}
			})
		}
	}
}

// soh838Queue is a worker whose sandbox could not write the state dir: its
// copy is in the queue, and its report cites a log of that copy.
type soh838Queue struct {
	*copiesFixture
	sd, copyDir, log, folder string
}

func newSoh838Queue(t *testing.T) *soh838Queue {
	t.Helper()
	f := newCopiesFixture(t, []fakecli.Rule{
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		{Argv: []string{"pane", "close", "p-worker"}},
	})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	q := &soh838Queue{copiesFixture: f, sd: filepath.Join(f.state, "ws")}
	addReleaseReport(t, q.sd, "worker", false)
	q.copyDir = filepath.Join(f.tmp, "soho-mutation-evidence")
	q.log = soh838File(t, "mutant killed\n", q.copyDir, "logs", "run.log")
	q.folder = filepath.Join(q.sd, "reports", "worker.evidence")
	q.queue(t, q.copyDir, "worker")
	q.cite(t, q.log)
	if err := os.MkdirAll(filepath.Join(q.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	return q
}

func (q *soh838Queue) queue(t *testing.T, path, owner string) {
	t.Helper()
	if _, err := core.QueueCopy(q.env, "ws", q.sd, core.CopyRow{Path: path, Owner: owner, Pane: "p-" + owner, Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}); err != nil {
		t.Fatal(err)
	}
}

func (q *soh838Queue) cite(t *testing.T, paths ...string) {
	t.Helper()
	soh838File(t, "# Report\n\n- [done] see `"+strings.Join(paths, "` and `")+"`\n", q.sd, "reports", "worker.md")
}

func (q *soh838Queue) wait(t *testing.T) (string, string) {
	t.Helper()
	code, out, stderr := 0, "", ""
	if core.Nowrite(q.env) {
		// The command line refuses wait there; the settle itself must hold too.
		var outBuf, errBuf bytes.Buffer
		oldOut, oldErr := platform.Stdout, platform.Stderr
		platform.Stdout, platform.Stderr = &outBuf, &errBuf
		code = waitpkg.WaitFor([]string{"worker"}, q.sd, &core.Config{Entries: map[string]core.ConfigEntry{}}, q.env, 5000, false, q.cwd)
		platform.Stdout, platform.Stderr = oldOut, oldErr
		out, stderr = outBuf.String(), errBuf.String()
	} else {
		code, out, stderr = q.run(t, q.env, "wait", "worker", "--timeout", "5000")
	}
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	return out, stderr
}

func (q *soh838Queue) wantKept(t *testing.T) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(q.folder, "logs", "run.log")); err != nil || string(got) != "mutant killed\n" {
		t.Fatalf("kept file = %q, err=%v", got, err)
	}
}

func (q *soh838Queue) queueText(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(core.PendingCopiesFile(q.env, "ws"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// E1, F1.1: the round trip of a queued copy, also when another command moved
// the queue into the registry first.
func TestSoh838QueuedCopyRoundTrip(t *testing.T) {
	for _, first := range []string{"", "gc"} {
		t.Run("first="+first, func(t *testing.T) {
			q := newSoh838Queue(t)
			if first != "" {
				if code, out, stderr := q.run(t, q.env, first); code != 0 || q.queueText(t) != "" {
					t.Fatalf("gc exit=%d stdout=%q stderr=%q queue=%q", code, out, stderr, q.queueText(t))
				}
			}
			q.wait(t)
			q.wantKept(t)
			if rows := q.copiesRows(t); len(rows) != 1 || rows[0].Path != q.copyDir || rows[0].Owner != "worker" || q.queueText(t) != "" {
				t.Fatalf("registry=%+v queue=%q; want the row registered and no queue", rows, q.queueText(t))
			}
			code, out, stderr := q.run(t, q.env, "release", "worker", "--close", "--keep-procs")
			if code != 0 || !soh838Gone(t, q.copyDir) {
				t.Fatalf("release exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			q.wantKept(t)
		})
	}
}

// E1, F1.1: a queued row that release refuses is refused here, with or
// without write: nothing below it is read or named as a copy.
func TestSoh838QueuedRowThatReleaseRefuses(t *testing.T) {
	for _, nowrite := range []bool{false, true} {
		for name, pick := range map[string]func(q *soh838Queue) string{
			"home":         func(q *soh838Queue) string { return q.env.Get("HOME") },
			"project-root": func(q *soh838Queue) string { return q.repo },
		} {
			t.Run(name+map[bool]string{true: "-nowrite"}[nowrite], func(t *testing.T) {
				q := newSoh838Queue(t)
				protected := pick(q)
				q.queue(t, protected, "worker")
				secret := soh838File(t, "not evidence", protected, "notes", "private.log")
				q.cite(t, secret)
				if nowrite {
					q.env["SOHO_NOWRITE"] = "1"
				}
				_, stderr := q.wait(t)
				if !soh838Gone(t, q.folder) || strings.Contains(stderr, "inside a mutation copy") {
					t.Fatalf("folder gone=%v stderr=%q", soh838Gone(t, q.folder), stderr)
				}
				if nowrite {
					return
				}
				if !strings.Contains(stderr, "wait: dropped the queued copy '"+protected+"'") {
					t.Fatalf("stderr=%q, want the refused row named", stderr)
				}
				if rows := q.copiesRows(t); len(rows) != 1 || rows[0].Path != q.copyDir {
					t.Fatalf("registry=%+v, want only the real copy", rows)
				}
			})
		}
	}
}

// Only the rows of this worker leave the queue: those of a peer and a
// malformed line wait for the command that acts on all of them.
func TestSoh838OnlyOwnRowsLeaveTheQueue(t *testing.T) {
	q := newSoh838Queue(t)
	peerDir := filepath.Join(q.tmp, "soho-mutation-peer")
	peerLog := soh838File(t, "theirs", peerDir, "run.log")
	q.queue(t, peerDir, "peer")
	inner := filepath.Join(q.copyDir, "inner")
	innerLog := soh838File(t, "theirs too", inner, "run.log")
	q.queue(t, inner, "peer")
	malformed := q.sd + "\tonly-a-path"
	file := core.PendingCopiesFile(q.env, "ws")
	soh838File(t, q.queueText(t)+malformed+"\nno state dir\n", file)
	q.cite(t, q.log, peerLog, innerLog)
	q.wait(t)
	q.wantKept(t)
	if got := q.queueText(t); strings.Contains(got, "\tworker\t") || !strings.Contains(got, "\tpeer\t") || !strings.Contains(got, malformed+"\n") || !strings.Contains(got, "no state dir\n") {
		t.Fatalf("queue = %q, want the lines of others only", got)
	}
	if rows := q.copiesRows(t); len(rows) != 1 || rows[0].Owner != "worker" {
		t.Fatalf("registry = %+v", rows)
	}
	if !soh838Gone(t, filepath.Join(q.folder, "run.log")) || !soh838Gone(t, filepath.Join(q.folder, "inner")) {
		t.Fatal("the file of the peer was kept")
	}
	before := q.queueText(t)
	q.wait(t)
	if q.queueText(t) != before {
		t.Fatal("a second wait changed the queue")
	}
}

// F1: SOHO_NOWRITE=1 reads the queue and only warns.
func TestSoh838NowriteReadsTheQueue(t *testing.T) {
	q := newSoh838Queue(t)
	before := q.queueText(t)
	q.env["SOHO_NOWRITE"] = "1"
	_, stderr := q.wait(t)
	if !strings.Contains(stderr, "cites '"+q.log+"', inside a mutation copy") || !soh838Gone(t, q.folder) {
		t.Fatalf("folder gone=%v stderr=%q", soh838Gone(t, q.folder), stderr)
	}
	if q.queueText(t) != before || !soh838Gone(t, core.CopiesFile(q.sd)) {
		t.Fatal("SOHO_NOWRITE=1 changed the queue or the registry")
	}
}

// E3: a queue that cannot be read is a warning. The registered copies of the
// worker are still kept and the exit code is the same.
func TestSoh838QueueThatCannotBeRead(t *testing.T) {
	for _, kind := range []string{"folder", "closed"} {
		for _, nowrite := range []bool{false, true} {
			t.Run(kind+map[bool]string{true: "-nowrite"}[nowrite], func(t *testing.T) {
				q := newSoh838Queue(t)
				file := core.PendingCopiesFile(q.env, "ws")
				switch kind {
				case "folder":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(file, 0o700); err != nil {
						t.Fatal(err)
					}
				case "closed":
					if runtime.GOOS == "windows" || os.Getuid() == 0 {
						t.Skip("the mode does not close the file here")
					}
					if err := os.Chmod(file, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
				}
				q.writeCopies(t, []core.CopyRow{{Path: q.copyDir, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}})
				if nowrite {
					q.env["SOHO_NOWRITE"] = "1"
				}
				_, stderr := q.wait(t)
				if strings.Count(stderr, "wait: the queued copy registrations in "+file+" were not incorporated") != 1 {
					t.Fatalf("stderr=%q, want one line about the queue", stderr)
				}
				if !nowrite {
					q.wantKept(t)
				}
			})
		}
	}
}

// A registry that another soho holds does not lose the evidence: the checked
// row is used from the queue, which stays for the next command.
func TestSoh838QueueWithABusyRegistry(t *testing.T) {
	q := newSoh838Queue(t)
	old := core.CopiesLockTimeout
	core.CopiesLockTimeout = 100 * time.Millisecond
	t.Cleanup(func() { core.CopiesLockTimeout = old })
	unlock, err := core.LockCopies(q.sd)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	before := q.queueText(t)
	_, stderr := q.wait(t)
	q.wantKept(t)
	if q.queueText(t) != before || !strings.Contains(stderr, "were not incorporated") {
		t.Fatalf("queue=%q stderr=%q", q.queueText(t), stderr)
	}
}

// TestSoh838WaitHelper is one wait in a process of its own; it runs only when
// TestSoh838TwoWaitsOverOneQueue starts it, with its environment in a file.
// The file name is the only argument after the flags.
func TestSoh838WaitHelper(t *testing.T) {
	if flag.NArg() != 1 || filepath.Base(flag.Arg(0)) != "wait-env.json" {
		t.Skip("only a child of TestSoh838TwoWaitsOverOneQueue")
	}
	file := flag.Arg(0)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(filepath.Dir(file), "repo"))
	if code := Run([]string{"wait", "worker", "--timeout", "5000"}, env); code != 0 {
		t.Fatalf("wait exit=%d", code)
	}
}

// F1.2: two waits at once, each in its own process, over one queue register
// the row once, and both see the evidence.
func TestSoh838TwoWaitsOverOneQueue(t *testing.T) {
	q := newSoh838Queue(t)
	raw, err := json.Marshal(orchestratorEnv(q.env, []string{"wait"}))
	if err != nil {
		t.Fatal(err)
	}
	file := soh838File(t, string(raw), q.root, "wait-env.json")
	childEnv := testutil.CleanEnv(t)
	outputs, errs := make([]string, 2), make([]error, 2)
	var done sync.WaitGroup
	for i := range outputs {
		done.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, testBinaryFile(t), "-test.run", "^TestSoh838WaitHelper$", "-test.v", file)
			cmd.Env = childEnv
			raw, err := cmd.CombinedOutput()
			outputs[i], errs[i] = string(raw), err
		})
	}
	done.Wait()
	for i, out := range outputs {
		if errs[i] != nil || !strings.Contains(out, `"evidence_kept":1`) {
			t.Fatalf("wait %d: err=%v output=%s", i, errs[i], out)
		}
	}
	q.wantKept(t)
	if rows := q.copiesRows(t); len(rows) != 1 || q.queueText(t) != "" {
		t.Fatalf("registry=%+v queue=%q", rows, q.queueText(t))
	}
}

// While the registry is busy, a queued row that names the registered copy of a
// peer changes nothing: the registry says whose copy it is.
func TestSoh838QueuedRowNeverTakesARegisteredCopy(t *testing.T) {
	q := newSoh838Queue(t)
	peerDir := filepath.Join(q.tmp, "soho-mutation-peer")
	peerLog := soh838File(t, "theirs", peerDir, "peer.log")
	q.writeCopies(t, []core.CopyRow{{Path: peerDir, Owner: "peer", Pane: "p-peer", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}})
	q.queue(t, peerDir, "worker")
	q.cite(t, peerLog, q.log)
	old := core.CopiesLockTimeout
	core.CopiesLockTimeout = 100 * time.Millisecond
	t.Cleanup(func() { core.CopiesLockTimeout = old })
	unlock, err := core.LockCopies(q.sd)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	q.wait(t)
	q.wantKept(t)
	if !soh838Gone(t, filepath.Join(q.folder, "peer.log")) {
		t.Fatal("wait kept the file of a peer")
	}
}
