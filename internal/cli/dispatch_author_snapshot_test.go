package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

type snapshotAuthorFixture struct {
	*dispatchArrivalFixture
	repo, src string
}

func newSnapshotAuthorFixture(t *testing.T) snapshotAuthorFixture {
	t.Helper()
	f := roleDispatchFixture(t)
	// The dispatch fixture's PATH holds only the fake transport; the snapshot
	// command runs real git.
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + testutil.HostPath()
	repo := filepath.Join(f.root, "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init"},
		{"config", "--local", "maintenance.auto", "false"},
		{"config", "--local", "gc.auto", "0"},
		{"config", "--local", "user.name", "snapshot fixture"},
		{"config", "--local", "user.email", "fixture@example.invalid"},
		{"add", "-A"},
		{"commit", "-m", "fixture"},
	} {
		snapshotAuthorGit(t, f, repo, args...)
	}
	src := filepath.Join(f.root, "source tree")
	snapshotAuthorGit(t, f, repo, "worktree", "add", "--detach", src)
	if err := os.WriteFile(filepath.Join(src, "tracked.txt"), []byte("working\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return snapshotAuthorFixture{dispatchArrivalFixture: f, repo: repo, src: src}
}

func snapshotAuthorGit(t *testing.T, f *dispatchArrivalFixture, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = f.env.List()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func snapshotAuthorEnv(f *dispatchArrivalFixture) platform.Env {
	env := platform.Env{}
	for k, v := range f.env {
		env[k] = v
	}
	return env
}

func (f snapshotAuthorFixture) freezeAs(t *testing.T, env platform.Env, owner string) map[string]string {
	t.Helper()
	args := []string{"review-snapshot", f.src, "--name", "Slice"}
	if owner != "" {
		args = append(args, "--for", owner)
	}
	code, out, stderr := runIn(t, args, env, f.repo)
	if code != 0 {
		t.Fatalf("review-snapshot exit=%d out=%s err=%s", code, out, stderr)
	}
	var obj map[string]string
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func (f snapshotAuthorFixture) freeze(t *testing.T) map[string]string {
	t.Helper()
	return f.freezeAs(t, f.env, "worker")
}

// authorRecord writes one dispatch record for tree and returns its brief path.
// submission and arrival are the sidecar's delivery state, so a caller can
// stage a record that is not accepted, or one whose prompt was not received.
func (f snapshotAuthorFixture) authorRecord(t *testing.T, name, model, tree, submission, arrival string) string {
	t.Helper()
	base := filepath.Join(f.state, "ws", "briefs", name)
	writeRoleFixture(t, base+".md", "You are running as the `implementer` role\nWorktree: `"+tree+"`\nType: backend\n")
	if err := writeDispatchSidecarWithTask(base+".dispatch.json", "pi", model, "high", filepath.Join(f.state, "ws", "reports", name+".md"), "hash", submission, arrival, "session-"+name, "implementer"); err != nil {
		t.Fatal(err)
	}
	return base + ".md"
}

// authorBrief writes one accepted edit-role dispatch for tree and returns its
// brief path, whose mtime callers can move.
func (f snapshotAuthorFixture) authorBrief(t *testing.T, name, model, tree string) string {
	t.Helper()
	return f.authorRecord(t, name, model, tree, "accepted", "")
}

func TestDispatchAuthorOrdinaryWorktreeKeepsAcceptedRecord(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorRecord(t, "author-20200101T100000", "ordinary-author", f.src, "accepted", "not-received")
	if got := snapshotReviewAuthor(t, f.review(t, f.src)); got != "ordinary-author" {
		t.Fatalf("ordinary worktree author_model=%q, want ordinary-author", got)
	}
}

// rewriteSidecar edits the dispatch record in place, as a replaced or
// re-reported record would change it.
func rewriteSidecar(t *testing.T, sidecar string, edit func(map[string]any)) {
	t.Helper()
	body, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	edit(record)
	updated, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, sidecar, string(updated)+"\n")
}

func (f snapshotAuthorFixture) review(t *testing.T, snapshot string) string {
	t.Helper()
	writeRoleFixture(t, f.brief, "Type: review\nWorktree: `"+snapshot+"`\nReview the slice.\n")
	code, out, msg := runIn(t, []string{"dispatch", "worker", f.brief, "--role", "reviewer", "--no-wait"}, f.env, f.repo)
	if code != 0 {
		t.Fatalf("dispatch rc=%d out=%s stderr=%s", code, out, msg)
	}
	composed, ok := dispatchOutputField(t, out, "composed_prompt")
	if !ok {
		t.Fatalf("no composed prompt: %s", out)
	}
	return composed
}

func snapshotReviewAuthor(t *testing.T, composed string) string {
	t.Helper()
	side := dispatch.DispatchSidecar(composed)
	o := authorObject(side)
	if o == nil {
		t.Fatalf("missing sidecar %s", side)
	}
	return authorString(o, "author_model")
}

func (f snapshotAuthorFixture) reviewReport(t *testing.T, composed string) {
	t.Helper()
	base := strings.TrimSuffix(filepath.Base(composed), ".brief.md")
	dir := filepath.Dir(composed)
	if !strings.HasSuffix(composed, ".brief.md") {
		base = strings.TrimSuffix(filepath.Base(composed), ".md")
		dir = filepath.Join(f.state, "ws", "reports")
	}
	writeRoleFixture(t, filepath.Join(dir, base+".md"), "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n")
}

func (f snapshotAuthorFixture) stats(t *testing.T) string {
	t.Helper()
	code, out, stderr := runIn(t, []string{"stats", "--by", "author-model", "--json"}, f.env, f.repo)
	if code != 0 {
		t.Fatalf("stats rc=%d out=%s err=%s", code, out, stderr)
	}
	return out
}

func snapshotProvenanceRecord(t *testing.T, patch string) snapshotProvenance {
	t.Helper()
	body, err := os.ReadFile(snapshotProvenancePath(patch))
	if err != nil {
		t.Fatal(err)
	}
	var provenance snapshotProvenance
	if err := json.Unmarshal(body, &provenance); err != nil {
		t.Fatal(err)
	}
	return provenance
}

// TestDispatchAuthorReviewSnapshot drives the common entry points: snapshot
// creation, review dispatch and its sidecar, then stats --by author-model.
func TestDispatchAuthorReviewSnapshot(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	provenance := snapshotProvenanceRecord(t, obj["patch"])
	if provenance.Source != f.src || provenance.SHA != obj["sha"] || provenance.PatchSHA256 != obj["patch_sha256"] || provenance.Owner != "worker" {
		t.Fatalf("capture provenance=%+v snapshot=%v", provenance, obj)
	}
	if provenance.Author == nil || provenance.Author.Agent != "author" || provenance.Author.Model != "qwen-author" || provenance.Author.Suffix != 1 {
		t.Fatalf("capture author=%+v; want the accepted edit-role dispatch", provenance.Author)
	}
	rows, err := readReviewSnapshots(filepath.Join(f.state, "ws"))
	if err != nil || len(rows) != 1 {
		t.Fatalf("registry rows=%v err=%v", rows, err)
	}
	created, err := time.Parse(time.RFC3339Nano, provenance.Created)
	if err != nil || !created.Truncate(time.Second).Equal(parseSnapshotCreated(t, rows[0][4])) {
		t.Fatalf("provenance created=%q registry=%q err=%v", provenance.Created, rows[0][4], err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "qwen-author" {
		t.Fatalf("author_model=%q; want the captured worktree's accepted author", got)
	}
	f.reviewReport(t, composed)
	want := `{"by":"author-model","groups":{"qwen-author":{"reviews":1,"pass":1,"fail":0,"fail_rate":0,"severity":{"P0":0,"P1":0,"P2":0,"P3":0},"severity_per_review":{"P0":0,"P1":0,"P2":0,"P3":0},"rounds_per_slice":1}},"reviews_without_author":0}` + "\n"
	if out := f.stats(t); out != want {
		t.Fatalf("stats\ngot %s\nwant %s", out, want)
	}
}

func parseSnapshotCreated(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestDispatchAuthorReviewSnapshotNoProvenance(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	if err := os.Remove(snapshotProvenancePath(obj["patch"])); err != nil {
		t.Fatal(err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("legacy snapshot gained guessed author_model=%q", got)
	}
	f.reviewReport(t, composed)
	if out := f.stats(t); !strings.Contains(out, `"groups":{}`) || !strings.Contains(out, `"reviews_without_author":1`) {
		t.Fatalf("stats=%s", out)
	}
	// Cleanup stays usable for a row without the new provenance.
	code, out, msg := runIn(t, []string{"release", "worker", "--force"}, f.env, f.repo)
	if code != 0 {
		t.Fatalf("release rc=%d out=%s err=%s", code, out, msg)
	}
	if _, err := os.Stat(obj["snapshot"]); !os.IsNotExist(err) {
		t.Fatalf("snapshot not released: %v", err)
	}
}

func TestDispatchAuthorReviewSnapshotAlteredProvenance(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	path := snapshotProvenancePath(obj["patch"])
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	record["patch_sha256"] = strings.Repeat("0", 64)
	altered, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, altered, 0600); err != nil {
		t.Fatal(err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("changed snapshot gained guessed author_model=%q", got)
	}
}

func TestDispatchAuthorReviewSnapshotScope(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	otherState := filepath.Join(f.root, "other-state")
	if err := os.MkdirAll(filepath.Join(otherState, "ws"), 0700); err != nil {
		t.Fatal(err)
	}
	env := snapshotAuthorEnv(f.dispatchArrivalFixture)
	env["SOHO_DIR"] = otherState
	obj := f.freezeAs(t, env, "")
	rows, err := readReviewSnapshots(filepath.Join(otherState, "ws"))
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0][1], obj["snapshot"]) {
		t.Fatalf("other scope registry=%v err=%v", rows, err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("snapshot registered in another state scope attributed %q", got)
	}
}

func TestDispatchAuthorReviewSnapshotAmbiguousRegistry(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	sd := filepath.Join(f.state, "ws")
	rows, err := readReviewSnapshots(sd)
	if err != nil || len(rows) != 1 {
		t.Fatalf("registry rows=%v err=%v", rows, err)
	}
	if err := writeReviewSnapshots(sd, append(rows, append([]string(nil), rows[0]...))); err != nil {
		t.Fatal(err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("duplicate registry rows attributed %q", got)
	}
}

func TestDispatchAuthorReviewSnapshotChronology(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	author := f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	provenance := snapshotProvenanceRecord(t, obj["patch"])
	created, err := time.Parse(time.RFC3339Nano, provenance.Created)
	if err != nil {
		t.Fatal(err)
	}
	// A later accepted task reuses the source worktree after the capture.
	later := f.authorBrief(t, "later-20200102T100000", "later-author", f.src)
	stamp := created.Add(time.Millisecond)
	if err := os.Chtimes(later, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	authorInfo, _ := os.Stat(author)
	laterInfo, _ := os.Stat(later)
	t.Logf("capture=%s author=%s later=%s", created, authorInfo.ModTime(), laterInfo.ModTime())
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "qwen-author" {
		t.Fatalf("author_model=%q; a dispatch after the capture must not be credited", got)
	}
}

// TestDispatchAuthorReviewSnapshotLateAcceptance is the F1 regression: a brief
// written before the capture whose submission is accepted only afterward could
// not have produced the frozen contents, so the review attributes nothing.
func TestDispatchAuthorReviewSnapshotLateAcceptance(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	brief := f.authorRecord(t, "late-20200101T100000", "late-model", f.src, "attempted", "")
	obj := f.freeze(t)
	if author := snapshotProvenanceRecord(t, obj["patch"]).Author; author != nil {
		t.Fatalf("capture recorded an unaccepted dispatch: %+v", author)
	}
	sidecar := strings.TrimSuffix(brief, ".md") + ".dispatch.json"
	if err := writeDispatchSidecarWithTask(sidecar, "pi", "late-model", "high", filepath.Join(f.state, "ws", "reports", "late.md"), "hash", "accepted", "", "session-late", "implementer"); err != nil {
		t.Fatal(err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("late accepted dispatch incorrectly attributed %q", got)
	}
}

// TestDispatchAuthorReviewSnapshotAmbiguous records two accepted dispatches
// for one source that tie at the latest position: no author is defensible.
func TestDispatchAuthorReviewSnapshotAmbiguous(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	first := f.authorRecord(t, "alpha-20200101T100000", "alpha-model", f.src, "accepted", "")
	second := f.authorRecord(t, "beta-20200101T100000", "beta-model", f.src, "accepted", "")
	stamp := time.Unix(1700000000, 0)
	for _, brief := range []string{first, second} {
		if err := os.Chtimes(brief, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	obj := f.freeze(t)
	if author := snapshotProvenanceRecord(t, obj["patch"]).Author; author != nil {
		t.Fatalf("ambiguous capture recorded %+v", author)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("ambiguous capture attributed %q", got)
	}
}

// TestDispatchAuthorReviewSnapshotChangedRecord rewrites the recorded brief or
// its dispatch after the capture: the recorded identity no longer matches, so
// the review attributes nothing.
func TestDispatchAuthorReviewSnapshotChangedRecord(t *testing.T) {
	for _, mode := range []string{"brief", "model", "failed", "not-received", "role"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			brief := f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			obj := f.freeze(t)
			record := snapshotProvenanceRecord(t, obj["patch"]).Author
			if record == nil || record.Model != "qwen-author" {
				t.Fatalf("capture did not record the accepted author: %+v", record)
			}
			sidecar := strings.TrimSuffix(brief, ".md") + ".dispatch.json"
			switch mode {
			case "brief":
				info, err := os.Stat(brief)
				if err != nil {
					t.Fatal(err)
				}
				writeRoleFixture(t, brief, "You are running as the `implementer` role\nWorktree: `"+f.src+"`\nType: backend\n# Amended\n")
				// Keep the original mtime: only the content identity rejects it.
				if err := os.Chtimes(brief, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			case "model":
				rewriteSidecar(t, sidecar, func(record map[string]any) { record["model"] = "replaced-model" })
			case "failed":
				rewriteSidecar(t, sidecar, func(record map[string]any) { record["submission"] = "failed" })
			case "not-received":
				rewriteSidecar(t, sidecar, func(record map[string]any) { record["arrival"] = "not-received" })
			case "role":
				rewriteSidecar(t, sidecar, func(record map[string]any) { record["role"] = "reviewer" })
			}
			composed := f.review(t, obj["snapshot"])
			if got := snapshotReviewAuthor(t, composed); got != "" {
				t.Fatalf("%s after capture attributed %q", mode, got)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotInterimProvenance keeps a capture whose
// provenance has no recorded dispatch identity usable, but unattributed: it
// never falls back to selecting by timestamp.
func TestDispatchAuthorReviewSnapshotInterimProvenance(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	path := snapshotProvenancePath(obj["patch"])
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	delete(record, "author")
	interim, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, interim, 0600); err != nil {
		t.Fatal(err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("interim provenance without a captured identity attributed %q", got)
	}
}

func (f snapshotAuthorFixture) snapshotHead(t *testing.T, snapshot string) string {
	t.Helper()
	return strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, snapshot, "rev-parse", "HEAD"))
}

// TestDispatchAuthorReviewSnapshotWorktreeMatchesCapture is the F2 regression:
// a registered snapshot keeps its HEAD, patch and receipts after its worktree
// changes, so attribution must also prove the reviewed worktree still shows
// the capture. Every case keeps HEAD; only a clean worktree (ignored files
// aside) attributes the captured author, and a changed one stays unattributed
// downstream.
func TestDispatchAuthorReviewSnapshotWorktreeMatchesCapture(t *testing.T) {
	cases := []struct {
		name   string
		keeps  bool
		change func(t *testing.T, f snapshotAuthorFixture, snapshot string)
	}{
		{name: "clean", keeps: true, change: func(*testing.T, snapshotAuthorFixture, string) {}},
		{name: "ignored-file", keeps: true, change: func(t *testing.T, f snapshotAuthorFixture, snapshot string) {
			exclude := filepath.Join(f.repo, ".git", "info", "exclude")
			body, err := os.ReadFile(exclude)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(exclude), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exclude, append(body, []byte("*.log\n")...), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(snapshot, "debug.log"), []byte("ignored\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "tracked-unstaged", change: func(t *testing.T, _ snapshotAuthorFixture, snapshot string) {
			if err := os.WriteFile(filepath.Join(snapshot, "tracked.txt"), []byte("changed\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "tracked-staged", change: func(t *testing.T, f snapshotAuthorFixture, snapshot string) {
			if err := os.WriteFile(filepath.Join(snapshot, "tracked.txt"), []byte("staged\n"), 0600); err != nil {
				t.Fatal(err)
			}
			snapshotAuthorGit(t, f.dispatchArrivalFixture, snapshot, "add", "tracked.txt")
		}},
		{name: "untracked", change: func(t *testing.T, _ snapshotAuthorFixture, snapshot string) {
			if err := os.WriteFile(filepath.Join(snapshot, "new.txt"), []byte("new\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "deleted", change: func(t *testing.T, _ snapshotAuthorFixture, snapshot string) {
			if err := os.Remove(filepath.Join(snapshot, "tracked.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "assume-unchanged", change: func(t *testing.T, f snapshotAuthorFixture, snapshot string) {
			snapshotAuthorGit(t, f.dispatchArrivalFixture, snapshot, "update-index", "--assume-unchanged", "tracked.txt")
			if err := os.WriteFile(filepath.Join(snapshot, "tracked.txt"), []byte("hidden\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "skip-worktree", change: func(t *testing.T, f snapshotAuthorFixture, snapshot string) {
			snapshotAuthorGit(t, f.dispatchArrivalFixture, snapshot, "update-index", "--skip-worktree", "tracked.txt")
			if err := os.WriteFile(filepath.Join(snapshot, "tracked.txt"), []byte("hidden\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "status-failure", change: func(t *testing.T, f snapshotAuthorFixture, snapshot string) {
			index := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, snapshot, "rev-parse", "--path-format=absolute", "--git-path", "index"))
			if err := os.WriteFile(index, []byte("garbage"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			obj := f.freeze(t)
			snapshot := obj["snapshot"]
			head := f.snapshotHead(t, snapshot)
			tc.change(t, f, snapshot)
			if got := f.snapshotHead(t, snapshot); got != head {
				t.Fatalf("HEAD changed from %s to %s; the case must keep the capture's HEAD", head, got)
			}
			composed := f.review(t, snapshot)
			got := snapshotReviewAuthor(t, composed)
			if tc.keeps {
				if got != "qwen-author" {
					t.Fatalf("clean snapshot author_model=%q; want the captured author", got)
				}
				return
			}
			if got != "" {
				t.Fatalf("changed snapshot author_model=%q; want no author", got)
			}
			f.reviewReport(t, composed)
			if out := f.stats(t); !strings.Contains(out, `"groups":{}`) || !strings.Contains(out, `"reviews_without_author":1`) {
				t.Fatalf("downstream stats=%s; want the review counted without an author", out)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotChangedWorktreeCleanup keeps cleanup usable
// when attribution is absent: a changed review worktree attributes nothing,
// and release still removes it with its artifacts and registry row.
func TestDispatchAuthorReviewSnapshotChangedWorktreeCleanup(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	if err := os.WriteFile(filepath.Join(obj["snapshot"], "tracked.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "" {
		t.Fatalf("changed snapshot attributed %q", got)
	}
	code, out, msg := runIn(t, []string{"release", "worker", "--force"}, f.env, f.repo)
	if code != 0 {
		t.Fatalf("release rc=%d out=%s err=%s", code, out, msg)
	}
	for _, path := range []string{obj["snapshot"], obj["patch"], obj["patch"] + ".sha256", snapshotProvenancePath(obj["patch"])} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("release kept %s: %v", path, err)
		}
	}
	if rows, err := readReviewSnapshots(filepath.Join(f.state, "ws")); err != nil || len(rows) != 0 {
		t.Fatalf("registry rows=%v err=%v", rows, err)
	}
}

// TestDispatchAuthorReviewSnapshotLeavesIndexUnwritten makes a stat-only change
// in the snapshot worktree: an ordinary status would refresh and write the
// index, so identical index bytes prove the attribution check read without
// writing, and the unchanged content still attributes.
func TestDispatchAuthorReviewSnapshotLeavesIndexUnwritten(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	snapshot := obj["snapshot"]
	tracked := filepath.Join(snapshot, "tracked.txt")
	stamp := time.Unix(1600000000, 0)
	if err := os.Chtimes(tracked, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	index := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, snapshot, "rev-parse", "--path-format=absolute", "--git-path", "index"))
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshotReviewAuthor(t, f.review(t, snapshot)); got != "qwen-author" {
		t.Fatalf("stat-only change attributed %q; want the captured author", got)
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("attribution check wrote the snapshot index")
	}
}

// TestSnapshotWorktreeCleanSubmoduleVisibility proves the clean check does not
// let submodule ignore settings hide a changed submodule: an ordinary status is
// silent under the repository setting, but the explicit mode still reports it.
func TestSnapshotWorktreeCleanSubmoduleVisibility(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	repo := f.repo
	sub := filepath.Join(f.root, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	snapshotAuthorGit(t, f.dispatchArrivalFixture, sub, "init")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, sub, "config", "user.name", "sub")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, sub, "config", "user.email", "sub@example.invalid")
	writeRoleFixture(t, filepath.Join(sub, "s.txt"), "s1\n")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, sub, "add", "-A")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, sub, "commit", "-m", "sub")
	subHead := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, sub, "rev-parse", "HEAD"))
	snapshotAuthorGit(t, f.dispatchArrivalFixture, repo, "update-index", "--add", "--cacheinfo", "160000,"+subHead+",submod")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, repo, "commit", "-m", "gitlink")
	// A checkout materializes the submodule directory empty, which is clean.
	if err := os.MkdirAll(filepath.Join(repo, "submod"), 0700); err != nil {
		t.Fatal(err)
	}
	if !snapshotWorktreeClean(f.env, repo) {
		t.Fatal("a gitlink with an uninitialized submodule is not clean")
	}
	// A submodule checked out at another commit is a changed worktree.
	submod := filepath.Join(repo, "submod")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, submod, "init")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, submod, "config", "user.name", "sub")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, submod, "config", "user.email", "sub@example.invalid")
	writeRoleFixture(t, filepath.Join(submod, "s.txt"), "s2\n")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, submod, "add", "-A")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, submod, "commit", "-m", "moved")
	if snapshotWorktreeClean(f.env, repo) {
		t.Fatal("a changed submodule was considered clean")
	}
	snapshotAuthorGit(t, f.dispatchArrivalFixture, repo, "config", "diff.ignoreSubmodules", "all")
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = repo
	cmd.Env = f.env.List()
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("plain status still reports %q err=%v; the fixture does not prove visibility", out, err)
	}
	if snapshotWorktreeClean(f.env, repo) {
		t.Fatal("submodule ignore config hid the change")
	}
}

// TestDispatchAuthorReviewSnapshotAdjacentRecords sweeps neighboring pending,
// failed and no-delivery dispatches: only the accepted, delivered record can
// be the capture's author.
func TestDispatchAuthorReviewSnapshotAdjacentRecords(t *testing.T) {
	for _, mode := range []string{"pending", "failed", "not-received"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			submission, arrival := mode, ""
			if mode == "not-received" {
				submission, arrival = "accepted", "not-received"
			}
			f.authorRecord(t, "adjacent-20200102T100000", "wrong-"+mode, f.src, submission, arrival)
			obj := f.freeze(t)
			record := snapshotProvenanceRecord(t, obj["patch"]).Author
			if record == nil || record.Model != "qwen-author" {
				t.Fatalf("%s adjacent record replaced the accepted author: %+v", mode, record)
			}
			composed := f.review(t, obj["snapshot"])
			if got := snapshotReviewAuthor(t, composed); got != "qwen-author" {
				t.Fatalf("%s adjacent record attributed %q", mode, got)
			}
		})
	}
}
