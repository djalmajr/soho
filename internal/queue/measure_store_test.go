//go:build !windows

package queue

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
)

func testWeightRun() weightRun {
	return weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0}
}

func TestRecordWeightRoundTrip(t *testing.T) {
	qdir := t.TempDir()
	recordWeight(qdir, "/repo", "lbl", testWeightRun())
	recordWeight(qdir, "/repo", "lbl", weightRun{Ended: "2026-12-28T01:00:00Z", WallMs: 1000, CpuMs: 100, PeakBytes: 50 << 20, Exit: 0})
	rows, skipped := readWeights(qdir)
	if skipped != 0 || len(rows) != 1 {
		t.Fatalf("rows=%v skipped=%d, want one row and none skipped", rows, skipped)
	}
	if rows[0].Runs != 2 || rows[0].PeakBytes != 100<<20 || rows[0].LastWallMs != 1000 || rows[0].LongestWallMs != 2000 {
		t.Fatalf("row=%+v, want runs=2 peak=100MiB last=1000 longest=2000", rows[0])
	}
	info, err := os.Stat(weightsDir(qdir))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("weights dir info=%v err=%v, want mode 0700", info, err)
	}
	fi, err := os.Stat(filepath.Join(weightsDir(qdir), weightRecordName("/repo", "lbl")))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record file info=%v err=%v, want mode 0600", fi, err)
	}
	// A different label is a different record.
	recordWeight(qdir, "/repo", "other", testWeightRun())
	if rows, _ := readWeights(qdir); len(rows) != 2 {
		t.Fatalf("rows=%d, want 2 after a second label", len(rows))
	}
}

func TestRecordWeightLockBusyDrops(t *testing.T) {
	qdir := t.TempDir()
	if err := os.MkdirAll(weightsDir(qdir), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := core.TryLockPath(filepath.Join(weightsDir(qdir), weightRecordName("/repo", "lbl")+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	recordWeight(qdir, "/repo", "lbl", testWeightRun())
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("recordWeight returned after %v, want about the 1s lock wait", time.Since(start))
	}
	if _, err := os.Stat(filepath.Join(weightsDir(qdir), weightRecordName("/repo", "lbl"))); !os.IsNotExist(err) {
		t.Fatalf("record written under a held lock: err=%v", err)
	}
}

func TestRecordWeightSymlinkDirDropped(t *testing.T) {
	qdir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, weightsDir(qdir)); err != nil {
		t.Fatal(err)
	}
	recordWeight(qdir, "/repo", "lbl", testWeightRun())
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 0 {
		t.Fatalf("entries=%v err=%v, want nothing written through the link", entries, err)
	}
}

func TestReadWeightsSkipsBroken(t *testing.T) {
	qdir := t.TempDir()
	recordWeight(qdir, "/repo", "good", testWeightRun())
	wdir := weightsDir(qdir)
	broken := filepath.Join(wdir, weightRecordName("/repo", "broken"))
	if err := os.WriteFile(broken, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	neg := weightRecord{Schema: 1, Repo: "/repo", Label: "neg", Runs: []weightRun{{Ended: "2026-12-28T00:00:00Z", WallMs: -1, CpuMs: 1, PeakBytes: 1, Exit: 0}}}
	data, _ := json.Marshal(neg)
	if err := os.WriteFile(filepath.Join(wdir, weightRecordName("/repo", "neg")), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(broken, filepath.Join(wdir, weightRecordName("/repo", "link"))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wdir, "README"), []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, skipped := readWeights(qdir)
	if len(rows) != 1 || rows[0].Label != "good" {
		t.Fatalf("rows=%v, want only the good record", rows)
	}
	if skipped != 3 {
		t.Fatalf("skipped=%d, want 3 (broken, negative, link; foreign names are not records)", skipped)
	}
}

// A record under the name of another one is not listed, and a run of that
// name starts a new history.
func TestWeightRecordUnderAnotherName(t *testing.T) {
	qdir := t.TempDir()
	recordWeight(qdir, "/repo", "heavy", testWeightRun())
	wdir := weightsDir(qdir)
	light := filepath.Join(wdir, weightRecordName("/repo", "light"))
	if err := os.Rename(filepath.Join(wdir, weightRecordName("/repo", "heavy")), light); err != nil {
		t.Fatal(err)
	}
	if rows, skipped := readWeights(qdir); len(rows) != 0 || skipped != 1 {
		t.Fatalf("rows=%v skipped=%d, want no row and one skipped", rows, skipped)
	}
	recordWeight(qdir, "/repo", "light", weightRun{Ended: "2026-12-28T01:00:00Z", WallMs: 1000, CpuMs: 100, PeakBytes: 5 << 20})
	rows, skipped := readWeights(qdir)
	if len(rows) != 1 || skipped != 0 || rows[0].Label != "light" || rows[0].Runs != 1 || rows[0].PeakBytes != 5<<20 {
		t.Fatalf("rows=%+v skipped=%d, want the one new run of light", rows, skipped)
	}
}

// A label that is not UTF-8 keeps one history too.
func TestWeightRecordOfALabelThatIsNotUTF8(t *testing.T) {
	qdir := t.TempDir()
	for i := 0; i < 2; i++ {
		recordWeight(qdir, "/repo", "caf\xe9 \xff\xfe", testWeightRun())
	}
	if rows, skipped := readWeights(qdir); len(rows) != 1 || skipped != 0 || rows[0].Runs != 2 {
		t.Fatalf("rows=%+v skipped=%d, want one record with two runs", rows, skipped)
	}
}

func TestReadWeightsMissingDir(t *testing.T) {
	rows, skipped := readWeights(t.TempDir())
	if rows != nil || skipped != 0 {
		t.Fatalf("rows=%v skipped=%d, want empty", rows, skipped)
	}
}

func TestPruneWeights(t *testing.T) {
	wdir := filepath.Join(t.TempDir(), "weights")
	if err := os.MkdirAll(wdir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 0; i < 501; i++ {
		name := weightRecordName("/repo", "r"+strconv.Itoa(i))
		if err := os.WriteFile(filepath.Join(wdir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(wdir, weightRecordName("/repo", "ancient"))
	if err := os.WriteFile(old, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, now.Add(-91*24*time.Hour), now.Add(-91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wdir, "keep-me.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pruneWeights(wdir, now)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("91-day-old record kept: err=%v", err)
	}
	entries, err := os.ReadDir(wdir)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if weightRecordFileRe.MatchString(e.Name()) {
			count++
		}
	}
	if count != 500 {
		t.Fatalf("records after prune=%d, want 500", count)
	}
	if _, err := os.Stat(filepath.Join(wdir, "keep-me.txt")); err != nil {
		t.Fatalf("foreign file removed by prune: %v", err)
	}
}

// The age limit works alone, far below the limit of 500 records.
func TestPruneWeightsByAge(t *testing.T) {
	wdir := t.TempDir()
	now := time.Now()
	for label, days := range map[string]int{"new": 0, "89 days": 89, "91 days": 91} {
		path := filepath.Join(wdir, weightRecordName("/repo", label))
		writeFile(t, path, "{}")
		at := now.Add(-time.Duration(days) * 24 * time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	pruneWeights(wdir, now)
	for label, want := range map[string]bool{"new": true, "89 days": true, "91 days": false} {
		_, err := os.Stat(filepath.Join(wdir, weightRecordName("/repo", label)))
		if got := err == nil; got != want {
			t.Errorf("record %q kept=%v, want %v", label, got, want)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// E3: two worktrees of one repository share a record key, a mutation
// copy belongs to its marker's project, a folder with no Git is
// itself, and a call through a link resolves to the same key.
func TestResolveRepoPath(t *testing.T) {
	root := t.TempDir()
	common := filepath.Join(root, "repo.git")
	for _, wt := range []string{"wt-a", "wt-b"} {
		writeFile(t, filepath.Join(root, wt, ".git"), "gitdir: "+filepath.Join(common, "worktrees", wt)+"\n")
		writeFile(t, filepath.Join(common, "worktrees", wt, "commondir"), common+"\n")
	}
	want, err := filepath.EvalSymlinks(common)
	if err != nil {
		t.Fatal(err)
	}
	a := resolveRepoPath(filepath.Join(root, "wt-a"))
	b := resolveRepoPath(filepath.Join(root, "wt-b"))
	if a != b || a != want {
		t.Fatalf("worktree keys a=%q b=%q, want both %q", a, b, want)
	}
	link := filepath.Join(root, "link-to-a")
	if err := os.Symlink(filepath.Join(root, "wt-a"), link); err != nil {
		t.Fatal(err)
	}
	if got := resolveRepoPath(link); got != want {
		t.Fatalf("through a link=%q, want %q", got, want)
	}
	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	plainWant, err := filepath.EvalSymlinks(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolveRepoPath(plain); got != plainWant {
		t.Fatalf("no-Git key=%q, want the folder itself %q", got, plainWant)
	}
	copyDir := filepath.Join(root, "copy")
	if err := os.MkdirAll(copyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, copyDir+".soho-origin", "project="+common+"\n")
	if got := resolveRepoPath(copyDir); got != want {
		t.Fatalf("mutation copy key=%q, want %q from the marker", got, want)
	}
}

func TestEnqueueSpecMemoryCoresRoundTrip(t *testing.T) {
	qdir, _ := queueDir(t)
	_, err := EnqueueWith(Options{Dir: qdir, Slots: 1}, PriorityNormal, "lbl", "/proj", EnqueueSpec{
		Repo: "/repo", Worktree: "/wt", MemoryBytes: 6 << 30, Cores: 1.5,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(qdir, "waiting"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%v err=%v, want one ticket", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(qdir, "waiting", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["memory_bytes"] != float64(6<<30) || rec["cores"] != 1.5 {
		t.Fatalf("ticket fields=%v, want memory_bytes 6 GiB and cores 1.5", rec)
	}
}
