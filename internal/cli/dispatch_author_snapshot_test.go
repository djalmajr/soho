package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	return f.freezeNamed(t, env, owner, "Slice", f.src)
}

func (f snapshotAuthorFixture) freezeNamed(t *testing.T, env platform.Env, owner, name, source string) map[string]string {
	t.Helper()
	args := []string{"review-snapshot", source, "--name", name}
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

// originMarker locates the per-instance marker through the worktree's own Git
// directory, never through a path a capture recorded.
func (f snapshotAuthorFixture) originMarker(t *testing.T, worktree string) string {
	t.Helper()
	dir := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, worktree, "rev-parse", "--path-format=absolute", "--git-dir"))
	return filepath.Join(dir, snapshotOriginMarker)
}

// markerState reads the marker without following a link, so a test can prove a
// review neither creates nor rewrites it.
func markerState(t *testing.T, marker string) string {
	t.Helper()
	info, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(marker)
		if err != nil {
			t.Fatal(err)
		}
		return "symlink:" + target
	}
	if info.IsDir() {
		return "dir"
	}
	body, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().String() + ":" + string(body)
}

func rewriteSnapshotProvenance(t *testing.T, patch string, edit func(map[string]any)) {
	t.Helper()
	path := snapshotProvenancePath(patch)
	body, err := os.ReadFile(path)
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
	if err := os.WriteFile(path, updated, 0600); err != nil {
		t.Fatal(err)
	}
}

// TestDispatchAuthorReviewSnapshotRecreatedSource is the F3 regression: Git
// reuses a removed worktree's path, commit and admin directory spelling, so a
// capture's author must not survive the instance that produced it.
func TestDispatchAuthorReviewSnapshotRecreatedSource(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author == nil || !snapshotOriginValue.MatchString(record.SourceOrigin) {
		t.Fatalf("capture did not record author and origin: %+v", record)
	}
	head := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, f.src, "rev-parse", "HEAD"))
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "remove", "--force", f.src)
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "add", "--detach", f.src, head)
	if _, err := os.Lstat(f.originMarker(t, f.src)); !os.IsNotExist(err) {
		t.Fatalf("recreated worktree kept a marker: %v", err)
	}
	composed := f.review(t, obj["snapshot"])
	if got := snapshotReviewAuthor(t, composed); got != "" {
		t.Fatalf("recreated source incorrectly attributed %q", got)
	}
	f.reviewReport(t, composed)
	if out := f.stats(t); !strings.Contains(out, `"groups":{}`) || !strings.Contains(out, `"reviews_without_author":1`) {
		t.Fatalf("stats=%s", out)
	}
}

// TestDispatchAuthorReviewSnapshotRepeatCapture proves one worktree instance
// shares its marker across captures: a second snapshot of the same source
// still attributes.
func TestDispatchAuthorReviewSnapshotRepeatCapture(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	first := f.freezeNamed(t, f.env, "worker", "First", f.src)
	second := f.freezeNamed(t, f.env, "worker", "Second", f.src)
	firstOrigin := snapshotProvenanceRecord(t, first["patch"]).SourceOrigin
	secondOrigin := snapshotProvenanceRecord(t, second["patch"]).SourceOrigin
	if firstOrigin == "" || firstOrigin != secondOrigin {
		t.Fatalf("origins first=%q second=%q; want one shared marker", firstOrigin, secondOrigin)
	}
	for _, obj := range []map[string]string{first, second} {
		if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "qwen-author" {
			t.Fatalf("capture %s attributed %q", obj["snapshot"], got)
		}
	}
}

// TestDispatchAuthorReviewSnapshotSourceOrigin covers the marker states a
// review must refuse while leaving the marker exactly as it found it.
func TestDispatchAuthorReviewSnapshotSourceOrigin(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, f snapshotAuthorFixture, marker, origin string)
	}{
		{name: "absent", change: func(t *testing.T, _ snapshotAuthorFixture, marker, _ string) {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "replaced", change: func(t *testing.T, _ snapshotAuthorFixture, marker, _ string) {
			writeRoleFixture(t, marker, strings.Repeat("b", 64)+"\n")
		}},
		{name: "malformed", change: func(t *testing.T, _ snapshotAuthorFixture, marker, _ string) {
			writeRoleFixture(t, marker, "not a marker\n")
		}},
		{name: "truncated", change: func(t *testing.T, _ snapshotAuthorFixture, marker, origin string) {
			writeRoleFixture(t, marker, origin[:32]+"\n")
		}},
		{name: "no-newline", change: func(t *testing.T, _ snapshotAuthorFixture, marker, origin string) {
			writeRoleFixture(t, marker, origin)
		}},
		{name: "symlink", change: func(t *testing.T, f snapshotAuthorFixture, marker, origin string) {
			target := filepath.Join(f.root, "origin-target")
			writeRoleFixture(t, target, origin+"\n")
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, marker); err != nil {
				t.Skipf("marker symlink unavailable: %v", err)
			}
		}},
		{name: "directory", change: func(t *testing.T, _ snapshotAuthorFixture, marker, _ string) {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(marker, 0700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			obj := f.freeze(t)
			origin := snapshotProvenanceRecord(t, obj["patch"]).SourceOrigin
			if origin == "" {
				t.Fatal("capture recorded no origin")
			}
			marker := f.originMarker(t, f.src)
			tc.change(t, f, marker, origin)
			before := markerState(t, marker)
			if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "" {
				t.Fatalf("marker state %s attributed %q", tc.name, got)
			}
			if after := markerState(t, marker); after != before {
				t.Fatalf("review changed the marker: before=%s after=%s", before, after)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotOriginRecord refuses provenance whose
// origin is missing, empty, malformed or not the instance's marker.
func TestDispatchAuthorReviewSnapshotOriginRecord(t *testing.T) {
	for _, mode := range []string{"missing", "empty", "changed", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			obj := f.freeze(t)
			rewriteSnapshotProvenance(t, obj["patch"], func(record map[string]any) {
				switch mode {
				case "missing":
					delete(record, "source_origin")
				case "empty":
					record["source_origin"] = ""
				case "changed":
					record["source_origin"] = strings.Repeat("c", 64)
				case "malformed":
					record["source_origin"] = "HEAD"
				}
			})
			if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "" {
				t.Fatalf("%s origin attributed %q", mode, got)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotSourceHeadFormat proves a recorded HEAD is
// validated before it reaches Git: a symbolic or abbreviated value attributes
// nobody.
func TestDispatchAuthorReviewSnapshotSourceHeadFormat(t *testing.T) {
	for _, value := range []string{"HEAD", "abc1234", strings.Repeat("z", 40)} {
		t.Run(value, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			obj := f.freeze(t)
			rewriteSnapshotProvenance(t, obj["patch"], func(record map[string]any) {
				record["source_head"] = value
			})
			if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "" {
				t.Fatalf("source_head %q attributed %q", value, got)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotNoAuthorNoMarker: a capture without an
// eligible author never touches the source instance.
func TestDispatchAuthorReviewSnapshotNoAuthorNoMarker(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	obj := f.freeze(t)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author != nil || record.SourceOrigin != "" {
		t.Fatalf("capture without an eligible author recorded %+v", record)
	}
	if state := markerState(t, f.originMarker(t, f.src)); state != "absent" {
		t.Fatalf("capture without an eligible author wrote %s", state)
	}
}

// TestDispatchAuthorReviewSnapshotMalformedOriginCapture is the interrupted
// initialization case: a preexisting malformed marker is never replaced, the
// capture succeeds without authorship, and cleanup stays available.
func TestDispatchAuthorReviewSnapshotMalformedOriginCapture(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	marker := f.originMarker(t, f.src)
	writeRoleFixture(t, marker, "interrupted")
	obj := f.freeze(t)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author != nil || record.SourceOrigin != "" {
		t.Fatalf("malformed marker still attributed: %+v", record)
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != "interrupted" {
		t.Fatalf("capture overwrote the malformed marker: %q %v", body, err)
	}
	if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "" {
		t.Fatalf("malformed marker attributed %q", got)
	}
	code, out, msg := runIn(t, []string{"release", "worker", "--force"}, f.env, f.repo)
	if code != 0 {
		t.Fatalf("release rc=%d out=%s err=%s", code, out, msg)
	}
	if _, err := os.Stat(obj["snapshot"]); !os.IsNotExist(err) {
		t.Fatalf("snapshot not released: %v", err)
	}
}

// TestDispatchAuthorReviewSnapshotPrimaryWorktree covers the primary worktree:
// it may use the repository's common Git directory as its own marker location
// only because the worktree listing proves it is the primary root.
func TestDispatchAuthorReviewSnapshotPrimaryWorktree(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.repo)
	obj := f.freezeNamed(t, f.env, "worker", "Primary", f.repo)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author == nil || record.SourceOrigin == "" {
		t.Fatalf("primary capture did not record author and origin: %+v", record)
	}
	marker := f.originMarker(t, f.repo)
	if filepath.Dir(marker) != filepath.Join(f.repo, ".git") {
		t.Fatalf("primary marker %s is not in the common Git directory", marker)
	}
	if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "qwen-author" {
		t.Fatalf("primary worktree attributed %q", got)
	}
}

// TestDispatchAuthorReviewSnapshotTwoWorktreesOneHead proves markers belong to
// the instance: two worktrees at the same commit have distinct markers, each
// capture attributes its own author, and removing one leaves the other.
func TestDispatchAuthorReviewSnapshotTwoWorktreesOneHead(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	second := filepath.Join(f.root, "second tree")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "add", "--detach", second)
	f.authorBrief(t, "first-20200101T100000", "first-model", f.src)
	f.authorBrief(t, "second-20200101T100000", "second-model", second)
	first := f.freezeNamed(t, f.env, "worker", "First", f.src)
	secondObj := f.freezeNamed(t, f.env, "worker", "Second", second)
	firstOrigin := snapshotProvenanceRecord(t, first["patch"]).SourceOrigin
	secondOrigin := snapshotProvenanceRecord(t, secondObj["patch"]).SourceOrigin
	if firstOrigin == "" || secondOrigin == "" || firstOrigin == secondOrigin {
		t.Fatalf("origins first=%q second=%q; want one marker per instance", firstOrigin, secondOrigin)
	}
	if got := snapshotReviewAuthor(t, f.review(t, first["snapshot"])); got != "first-model" {
		t.Fatalf("first worktree attributed %q", got)
	}
	if got := snapshotReviewAuthor(t, f.review(t, secondObj["snapshot"])); got != "second-model" {
		t.Fatalf("second worktree attributed %q", got)
	}
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "remove", "--force", f.src)
	if got := snapshotReviewAuthor(t, f.review(t, secondObj["snapshot"])); got != "second-model" {
		t.Fatalf("removing the first worktree changed the second's attribution to %q", got)
	}
}

// TestDispatchAuthorReviewSnapshotOriginCreateRace interleaves a second
// capture in the create window: the loser must reuse the winner's valid value.
func TestDispatchAuthorReviewSnapshotOriginCreateRace(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	var raced string
	snapshotOriginBeforeCreate = func() {
		snapshotOriginBeforeCreate = nil
		origin := snapshotOriginOpen(f.env, f.repo, f.src)
		if origin == nil {
			t.Errorf("concurrent origin open failed")
			return
		}
		defer origin.Close()
		var ok bool
		raced, ok = origin.ensure()
		if !ok {
			t.Errorf("concurrent marker create failed")
		}
	}
	defer func() { snapshotOriginBeforeCreate = nil }()
	obj := f.freeze(t)
	origin := snapshotProvenanceRecord(t, obj["patch"]).SourceOrigin
	if raced == "" || origin != raced {
		t.Fatalf("origins capture=%q concurrent=%q; want the winner's value", origin, raced)
	}
	body, err := os.ReadFile(f.originMarker(t, f.src))
	if err != nil || string(body) != raced+"\n" {
		t.Fatalf("marker=%q err=%v; want one value %q", body, err, raced)
	}
}

// TestDispatchAuthorReviewSnapshotOriginCreateRaceMalformed: a concurrent
// writer that leaves an invalid marker stops the capture from attributing,
// and its value is never overwritten.
func TestDispatchAuthorReviewSnapshotOriginCreateRaceMalformed(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	marker := f.originMarker(t, f.src)
	snapshotOriginBeforeCreate = func() {
		snapshotOriginBeforeCreate = nil
		if err := os.WriteFile(marker, []byte("raced"), 0600); err != nil {
			t.Errorf("racing write: %v", err)
		}
	}
	defer func() { snapshotOriginBeforeCreate = nil }()
	obj := f.freeze(t)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author != nil || record.SourceOrigin != "" {
		t.Fatalf("raced malformed marker attributed: %+v", record)
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != "raced" {
		t.Fatalf("marker=%q err=%v; want the raced value untouched", body, err)
	}
}

// TestDispatchAuthorReviewSnapshotOriginRecheck replaces the source worktree
// between freezing the tree and recording provenance: the capture must drop the
// attribution it can no longer tie to the frozen instance.
func TestDispatchAuthorReviewSnapshotOriginRecheck(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	head := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, f.src, "rev-parse", "HEAD"))
	snapshotOriginBeforeRecheck = func() {
		snapshotOriginBeforeRecheck = nil
		snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "remove", "--force", f.src)
		snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "add", "--detach", f.src, head)
	}
	defer func() { snapshotOriginBeforeRecheck = nil }()
	obj := f.freeze(t)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author != nil || record.SourceOrigin != "" {
		t.Fatalf("replacement during freezing kept attribution: %+v", record)
	}
	if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "" {
		t.Fatalf("recreated source attributed %q", got)
	}
}

// worktreeAdmin returns a linked worktree's own administrative Git directory
// as Git reports it, before a test tampers with the registration.
func (f snapshotAuthorFixture) worktreeAdmin(t *testing.T, worktree string) string {
	t.Helper()
	return filepath.Dir(f.originMarker(t, worktree))
}

// protectSecondWorktree adds a second linked worktree, captures it with its own
// author and returns its path, snapshot and the marker state a later mismatch
// must leave untouched.
func protectSecondWorktree(t *testing.T, f snapshotAuthorFixture) (second string, snapshot string, marker string, state string) {
	t.Helper()
	second = filepath.Join(f.root, "second tree")
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "add", "--detach", second)
	f.authorBrief(t, "second-20200101T100000", "second-model", second)
	secondObj := f.freezeNamed(t, f.env, "worker", "Second", second)
	marker = f.originMarker(t, second)
	state = markerState(t, marker)
	if state == "absent" {
		t.Fatal("second worktree has no marker to protect")
	}
	return second, secondObj["snapshot"], marker, state
}

// TestDispatchAuthorReviewSnapshotOriginBacklinkMismatch is the F1
// regression: a linked checkout whose registration disagrees in either
// direction with the admin record it selects must not attribute, must not
// create a marker in the other worktree's admin directory, and must leave that
// worktree's marker and attribution exactly as they were.
func TestDispatchAuthorReviewSnapshotOriginBacklinkMismatch(t *testing.T) {
	for _, mode := range []string{"source-dotgit", "admin-gitdir", "review"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			second, secondSnapshot, secondMarker, secondState := protectSecondWorktree(t, f)
			f.authorBrief(t, "first-20200101T100000", "first-model", f.src)
			firstMarker := f.originMarker(t, f.src)
			firstState := markerState(t, firstMarker)
			reviewSnapshot := ""
			if mode == "review" {
				obj := f.freezeNamed(t, f.env, "worker", "First", f.src)
				if snapshotProvenanceRecord(t, obj["patch"]).SourceOrigin == "" {
					t.Fatal("first capture recorded no origin")
				}
				reviewSnapshot = obj["snapshot"]
				firstState = markerState(t, firstMarker)
			}
			switch mode {
			case "source-dotgit", "review":
				// The source's .git names the other worktree's admin record.
				body, err := os.ReadFile(filepath.Join(second, ".git"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.src, ".git"), body, 0600); err != nil {
					t.Fatal(err)
				}
			case "admin-gitdir":
				// The selected admin record names the other worktree's .git.
				body, err := os.ReadFile(filepath.Join(f.worktreeAdmin(t, second), "gitdir"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.worktreeAdmin(t, f.src), "gitdir"), body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "review" {
				if got := snapshotReviewAuthor(t, f.review(t, reviewSnapshot)); got != "" {
					t.Fatalf("mismatched registration attributed %q", got)
				}
			} else {
				obj := f.freezeNamed(t, f.env, "worker", "First", f.src)
				record := snapshotProvenanceRecord(t, obj["patch"])
				if record.Author != nil || record.SourceOrigin != "" {
					t.Fatalf("mismatched registration recorded %+v", record)
				}
			}
			if got := markerState(t, secondMarker); got != secondState {
				t.Fatalf("other worktree marker changed: before=%s after=%s", secondState, got)
			}
			if got := markerState(t, firstMarker); got != firstState {
				t.Fatalf("source worktree marker changed: before=%s after=%s", firstState, got)
			}
			if got := snapshotReviewAuthor(t, f.review(t, secondSnapshot)); got != "second-model" {
				t.Fatalf("other worktree lost its attribution: %q", got)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotOriginBacklinkStates covers backlink records
// a capture must refuse as unavailable: it never follows them and never touches
// either worktree's marker.
func TestDispatchAuthorReviewSnapshotOriginBacklinkStates(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, f snapshotAuthorFixture, srcAdmin, srcDotGit, second string)
	}{
		{name: "record-symlink", change: func(t *testing.T, f snapshotAuthorFixture, srcAdmin, _, second string) {
			record := filepath.Join(srcAdmin, "gitdir")
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.worktreeAdmin(t, second), "gitdir"), record); err != nil {
				t.Skipf("record symlink unavailable: %v", err)
			}
		}},
		{name: "record-alias", change: func(t *testing.T, _ snapshotAuthorFixture, srcAdmin, _, second string) {
			alias := filepath.Join(srcAdmin, "alias")
			if err := os.Symlink(filepath.Join(second, ".git"), alias); err != nil {
				t.Skipf("record alias unavailable: %v", err)
			}
			writeRoleFixture(t, filepath.Join(srcAdmin, "gitdir"), alias+"\n")
		}},
		{name: "record-empty", change: func(t *testing.T, _ snapshotAuthorFixture, srcAdmin, _, _ string) {
			writeRoleFixture(t, filepath.Join(srcAdmin, "gitdir"), "")
		}},
		{name: "record-no-newline", change: func(t *testing.T, _ snapshotAuthorFixture, srcAdmin, srcDotGit, _ string) {
			writeRoleFixture(t, filepath.Join(srcAdmin, "gitdir"), srcDotGit)
		}},
		{name: "record-multiple-lines", change: func(t *testing.T, _ snapshotAuthorFixture, srcAdmin, srcDotGit, _ string) {
			writeRoleFixture(t, filepath.Join(srcAdmin, "gitdir"), srcDotGit+"\n"+srcDotGit+"\n")
		}},
		{name: "record-oversized", change: func(t *testing.T, _ snapshotAuthorFixture, srcAdmin, _, _ string) {
			writeRoleFixture(t, filepath.Join(srcAdmin, "gitdir"), strings.Repeat("a", snapshotOriginGitdirLimit)+"\n")
		}},
		{name: "dotgit-symlink", change: func(t *testing.T, _ snapshotAuthorFixture, _, srcDotGit, _ string) {
			target := filepath.Join(filepath.Dir(srcDotGit), "dotgit-target")
			body, err := os.ReadFile(srcDotGit)
			if err != nil {
				t.Fatal(err)
			}
			writeRoleFixture(t, target, string(body))
			if err := os.Remove(srcDotGit); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, srcDotGit); err != nil {
				t.Skipf("dotgit symlink unavailable: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			second, secondSnapshot, secondMarker, secondState := protectSecondWorktree(t, f)
			f.authorBrief(t, "first-20200101T100000", "first-model", f.src)
			srcAdmin := f.worktreeAdmin(t, f.src)
			srcMarker := filepath.Join(srcAdmin, snapshotOriginMarker)
			tc.change(t, f, srcAdmin, filepath.Join(f.src, ".git"), second)
			before := markerState(t, srcMarker)
			obj := f.freezeNamed(t, f.env, "worker", "First", f.src)
			record := snapshotProvenanceRecord(t, obj["patch"])
			if record.Author != nil || record.SourceOrigin != "" {
				t.Fatalf("unavailable backlink recorded %+v", record)
			}
			if after := markerState(t, srcMarker); after != before {
				t.Fatalf("capture changed the source marker: before=%s after=%s", before, after)
			}
			if got := markerState(t, secondMarker); got != secondState {
				t.Fatalf("other worktree marker changed: before=%s after=%s", secondState, got)
			}
			if got := snapshotReviewAuthor(t, f.review(t, secondSnapshot)); got != "second-model" {
				t.Fatalf("other worktree lost its attribution: %q", got)
			}
		})
	}
}

// TestDispatchAuthorReviewSnapshotOriginBacklinkRelative covers the relative
// gitdir form Git writes with worktree.useRelativePaths: the record is relative
// to the admin directory and still names the source's own .git file.
func TestDispatchAuthorReviewSnapshotOriginBacklinkRelative(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	rel := filepath.Join(f.root, "relative tree")
	cmd := exec.Command("git", "worktree", "add", "--detach", "--relative-paths", rel)
	cmd.Dir = f.repo
	cmd.Env = f.env.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("host git cannot write a relative worktree registration: %v\n%s", err, out)
	}
	admin := f.worktreeAdmin(t, rel)
	body, err := os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(strings.TrimSpace(string(body))) {
		t.Fatalf("worktree registration is not relative: %q", body)
	}
	f.authorBrief(t, "relative-20200101T100000", "relative-model", rel)
	obj := f.freezeNamed(t, f.env, "worker", "Relative", rel)
	record := snapshotProvenanceRecord(t, obj["patch"])
	if record.Author == nil || record.SourceOrigin == "" {
		t.Fatalf("relative registration lost attribution: %+v", record)
	}
	if got := snapshotReviewAuthor(t, f.review(t, obj["snapshot"])); got != "relative-model" {
		t.Fatalf("relative registration attributed %q", got)
	}
}

// inertSnapshotOrigin opens an origin over inert temporary directories, with
// no Git repository: a source worktree holding a regular .git file and an admin
// directory whose gitdir record names it. It goes through the production
// openSnapshotRoot and returns the origin plus the admin path.
func inertSnapshotOrigin(t *testing.T) (*snapshotOrigin, string) {
	t.Helper()
	base := t.TempDir()
	source := filepath.Join(base, "source tree")
	admin := filepath.Join(base, "admin")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(admin, 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(source, ".git"), "gitdir: "+admin+"\n")
	writeRoleFixture(t, filepath.Join(admin, "gitdir"), filepath.Join(source, ".git")+"\n")
	root, err := openSnapshotRoot(admin)
	if err != nil {
		t.Fatal(err)
	}
	return &snapshotOrigin{root: root, admin: admin, source: source, windows: runtime.GOOS == "windows"}, admin
}

// TestSnapshotOriginVerifiedRootIdentity checks that a marker from a held root
// is accepted only while that root's registration remains current.
func TestSnapshotOriginVerifiedRootIdentity(t *testing.T) {
	t.Run("replaced-linked-directory", func(t *testing.T) {
		origin, admin := inertSnapshotOrigin(t)
		defer origin.Close()
		value, ok := origin.ensure()
		if !ok {
			t.Fatal("ensure failed on a valid origin")
		}
		held := admin + ".held"
		review545SwapHeldParent(t, admin, held)
		if err := os.Mkdir(admin, 0700); err != nil {
			t.Fatal(err)
		}
		if got, ok := origin.read(); ok || got != "" {
			t.Fatalf("replaced linked directory still supplied a marker")
		}
		if _, ok := origin.ensure(); ok {
			t.Fatal("ensure accepted a marker after the linked directory was replaced")
		}
		if _, err := os.Lstat(filepath.Join(admin, snapshotOriginMarker)); !os.IsNotExist(err) {
			t.Fatalf("marker appeared in the replacement directory: %v", err)
		}
		body, err := os.ReadFile(filepath.Join(held, snapshotOriginMarker))
		if err != nil || strings.TrimSpace(string(body)) != value {
			t.Fatalf("held marker=%q err=%v; want %q", body, err, value)
		}
	})
	t.Run("changed-registration", func(t *testing.T) {
		origin, admin := inertSnapshotOrigin(t)
		defer origin.Close()
		if _, ok := origin.ensure(); !ok {
			t.Fatal("ensure failed on a valid origin")
		}
		other := filepath.Join(filepath.Dir(admin), "other")
		if err := os.MkdirAll(other, 0700); err != nil {
			t.Fatal(err)
		}
		writeRoleFixture(t, filepath.Join(other, ".git"), "gitdir: "+admin+"\n")
		writeRoleFixture(t, filepath.Join(admin, "gitdir"), filepath.Join(other, ".git")+"\n")
		if got, ok := origin.read(); ok {
			t.Fatalf("changed registration still read %q", got)
		}
		if err := os.Remove(filepath.Join(admin, snapshotOriginMarker)); err != nil {
			t.Fatal(err)
		}
		if _, ok := origin.ensure(); ok {
			t.Fatal("ensure created a marker under a changed registration")
		}
		if _, err := os.Lstat(filepath.Join(admin, snapshotOriginMarker)); !os.IsNotExist(err) {
			t.Fatalf("marker created under changed registration: %v", err)
		}
		if body, err := os.ReadFile(filepath.Join(admin, "gitdir")); err != nil || !strings.Contains(string(body), "other") {
			t.Fatalf("registration record was rewritten: %q %v", body, err)
		}
	})
	t.Run("primary-directory", func(t *testing.T) {
		source := filepath.Join(t.TempDir(), "primary")
		dotGit := filepath.Join(source, ".git")
		if err := os.MkdirAll(dotGit, 0700); err != nil {
			t.Fatal(err)
		}
		root, err := openSnapshotRoot(dotGit)
		if err != nil {
			t.Fatal(err)
		}
		origin := &snapshotOrigin{root: root, admin: dotGit, source: source, primary: true, windows: runtime.GOOS == "windows"}
		defer origin.Close()
		if _, ok := origin.ensure(); !ok {
			t.Fatal("ensure failed for a primary origin")
		}
		review545SwapHeldParent(t, dotGit, dotGit+".held")
		if err := os.Mkdir(dotGit, 0700); err != nil {
			t.Fatal(err)
		}
		if got, ok := origin.read(); ok {
			t.Fatalf("replaced primary directory still read %q", got)
		}
	})
}
