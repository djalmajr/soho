package wait

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh838Fixture is a settled worker whose registered copies stand in a folder
// of their own, under the resolved path that the registry holds.
type soh838Fixture struct {
	*metricsFixture
	copies   string
	evidence string
	rows     []core.CopyRow
}

func newSoh838Fixture(t *testing.T) *soh838Fixture {
	t.Helper()
	m := newMetricsFixture(t, "off", metricsImplementerRoster, "# Report\n", metricsBriefBackend, "")
	copies, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &soh838Fixture{metricsFixture: m, copies: copies, evidence: strings.TrimSuffix(m.report, ".md") + ".evidence"}
}

// addCopy registers a copy of owner and creates its folder.
func (f *soh838Fixture) addCopy(t *testing.T, name, owner string) string {
	t.Helper()
	dir := filepath.Join(f.copies, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.rows = append(f.rows, core.CopyRow{Path: dir, Owner: owner, Pane: "p1", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"})
	if err := core.WriteCopies(f.sd, f.rows); err != nil {
		t.Fatal(err)
	}
	return dir
}

func soh838Write(t *testing.T, content string, parts ...string) string {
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

// cite writes the report with one backticked citation for each path.
func (f *soh838Fixture) cite(t *testing.T, paths ...string) {
	t.Helper()
	body := "# Report\n\n"
	for _, p := range paths {
		body += "- [done] see `" + p + "`\n"
	}
	f.body(t, body)
}

func (f *soh838Fixture) body(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(f.report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// settle runs one wait, which must exit 0 and leave no build folder.
func (f *soh838Fixture) settle(t *testing.T) (string, string) {
	t.Helper()
	out, errText, code := f.run(t)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q; want a done line and exit 0", code, out, errText)
	}
	f.noStage(t)
	return out, errText
}

func (f *soh838Fixture) noStage(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(f.report))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("a temporary entry was left beside the report: %s", entry.Name())
		}
	}
}

// index reads index.tsv as lines of three fields.
func (f *soh838Fixture) index(t *testing.T) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.evidence, "index.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	out := [][]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		out = append(out, strings.Split(line, "\t"))
	}
	return out
}

// want checks the whole folder: the kept files with their content and hash,
// in index order, and nothing else.
func (f *soh838Fixture) want(t *testing.T, files ...[3]string) {
	t.Helper()
	index := f.index(t)
	if len(index) != len(files) {
		t.Fatalf("index = %q, want %d lines", index, len(files))
	}
	for i, file := range files {
		cited, kept, content := file[0], file[1], file[2]
		sum := sha256.Sum256([]byte(content))
		if got := strings.Join(index[i], "|"); got != cited+"|"+kept+"|"+hex.EncodeToString(sum[:]) {
			t.Fatalf("index line %d = %q, want cited %q, kept %q and the hash of its content", i+1, got, cited, kept)
		}
		got, err := os.ReadFile(filepath.Join(f.evidence, filepath.FromSlash(kept)))
		if err != nil || string(got) != content {
			t.Fatalf("kept file %s has %d bytes, err=%v; want the %d cited bytes", kept, len(got), err, len(content))
		}
	}
	found := 0
	_ = filepath.WalkDir(f.evidence, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			found++
		}
		return nil
	})
	if found != len(files)+1 {
		t.Fatalf("the folder holds %d files, want %d and the index", found, len(files))
	}
}

func (f *soh838Fixture) wantNothing(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(f.evidence); !os.IsNotExist(err) {
		t.Fatalf("%s exists (err=%v); want nothing kept", f.evidence, err)
	}
	f.noStage(t)
}

const soh838Warning = "inside a mutation copy registered"

func wantSoh838Refused(t *testing.T, stderr string, refused ...string) {
	t.Helper()
	if n := strings.Count(stderr, soh838Warning); n != 1 {
		t.Fatalf("copy warnings = %d, want 1: %q", n, stderr)
	}
	for _, want := range refused {
		if !strings.Contains(stderr, want) {
			t.Fatalf("the warning lacks %q: %q", want, stderr)
		}
	}
}

// E1: the root of the copy, with or without a final slash, is not evidence.
func TestSoh838CopyRootIsNotEvidence(t *testing.T) {
	for name, tail := range map[string]string{"plain": "", "slash": "/", "dot": "."} {
		t.Run(name, func(t *testing.T) {
			f := newSoh838Fixture(t)
			dir := f.addCopy(t, "one", "worker")
			f.cite(t, dir+tail)
			out, stderr := f.settle(t)
			if strings.Contains(stderr, soh838Warning) || strings.Contains(stderr, "kept") || strings.Contains(out, "evidence_kept") {
				t.Fatalf("the root of the copy counted as evidence: stdout=%q stderr=%q", out, stderr)
			}
			f.wantNothing(t)
			// The same under SOHO_NOWRITE=1, which warns for a file.
			if got := soh430Warnings(t, "worker", "- `"+dir+tail+"`\n", f.sd); len(got) != 0 {
				t.Fatalf("SOHO_NOWRITE=1 warned for the root: %v", got)
			}
		})
	}
}

// E2 and the forms of a citation: each one names the same file once.
func TestSoh838CitationForms(t *testing.T) {
	for _, tc := range []struct{ name, form string }{
		{"backticks", "- see `%s`\n"},
		{"line", "- see `%s:12`\n"},
		{"range", "- see `%s:12-20`\n"},
		{"final-dot", "- see %s.\n"},
		{"markdown-link", "- see [the log](%s)\n"},
		{"twice", "- see `%[1]s`\n- and `%[1]s:3`\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSoh838Fixture(t)
			log := soh838Write(t, "gate output\n", f.addCopy(t, "one", "worker"), "logs", "run.log")
			body := "# Report\n\n" + fmt.Sprintf(tc.form, log)
			f.body(t, body)
			out, stderr := f.settle(t)
			f.want(t, [3]string{log, "logs/run.log", "gate output\n"})
			if !strings.Contains(out, `"evidence_kept":1`) {
				t.Fatalf("stdout=%q, want evidence_kept 1", out)
			}
			if strings.Contains(stderr, soh838Warning) || strings.Count(stderr, f.evidence) != 1 {
				t.Fatalf("stderr=%q, want one line with the folder and no warning", stderr)
			}
			if got, _ := os.ReadFile(f.report); string(got) != body {
				t.Fatalf("the report changed: %q", got)
			}
			if runtime.GOOS != "windows" {
				for path, mode := range map[string]os.FileMode{f.evidence: 0o700, filepath.Join(f.evidence, "logs"): 0o700, filepath.Join(f.evidence, "logs", "run.log"): 0o600, filepath.Join(f.evidence, "index.tsv"): 0o600} {
					if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
						t.Fatalf("%s mode=%v err=%v, want %v", path, info.Mode().Perm(), err, mode)
					}
				}
			}
		})
	}
}

// E3: each limit at its exact size, one byte or one file past it.
func TestSoh838Limits(t *testing.T) {
	const mib = 1 << 20
	t.Run("file", func(t *testing.T) {
		f := newSoh838Fixture(t)
		dir := f.addCopy(t, "one", "worker")
		content := strings.Repeat("x", 5*mib)
		exact := soh838Write(t, content, dir, "exact.log")
		over := soh838Write(t, content+"y", dir, "over.log")
		f.cite(t, over, exact)
		_, stderr := f.settle(t)
		f.want(t, [3]string{exact, "exact.log", content})
		wantSoh838Refused(t, stderr, over, "5242881 bytes", "5242880 for each file")
		if strings.Contains(stderr, "'"+exact+"'") {
			t.Fatalf("the file at the limit was refused: %q", stderr)
		}
	})
	t.Run("count", func(t *testing.T) {
		f := newSoh838Fixture(t)
		dir := f.addCopy(t, "one", "worker")
		cited, want := []string{}, [][3]string{}
		for i := range 21 {
			name := fmt.Sprintf("n%02d.log", i)
			cited = append(cited, soh838Write(t, name, dir, name))
			want = append(want, [3]string{cited[i], name, name})
		}
		f.cite(t, cited...)
		out, stderr := f.settle(t)
		f.want(t, want[:20]...)
		wantSoh838Refused(t, stderr, cited[20], "20 kept files")
		if !strings.Contains(out, `"evidence_kept":20`) {
			t.Fatalf("stdout=%q, want evidence_kept 20", out)
		}
		// A full index is a good one for the next wait and for clean.
		if out, _ := f.settle(t); !strings.Contains(out, `"evidence_kept":20`) || !WroteEvidence(f.evidence) {
			t.Fatalf("second wait: stdout=%q, wrote=%v", out, WroteEvidence(f.evidence))
		}
	})
	t.Run("total", func(t *testing.T) {
		f := newSoh838Fixture(t)
		dir := f.addCopy(t, "one", "worker")
		content := strings.Repeat("x", 5*mib)
		cited, want := []string{}, [][3]string{}
		for i := range 4 {
			name := fmt.Sprintf("n%d.log", i)
			cited = append(cited, soh838Write(t, content, dir, name))
			want = append(want, [3]string{cited[i], name, content})
		}
		last := soh838Write(t, "x", dir, "last.log")
		f.cite(t, append(cited, last)...)
		_, stderr := f.settle(t)
		f.want(t, want...)
		wantSoh838Refused(t, stderr, last, "20971520 bytes in all")
	})
}

// E3: one warning names every cited file that was not kept, each with its own
// reason.
func TestSoh838OneWarningNamesEachRefusedFile(t *testing.T) {
	f := newSoh838Fixture(t)
	dir := f.addCopy(t, "one", "worker")
	soh838Write(t, "x", dir, "target", "x")
	missing, folder := filepath.Join(dir, "missing.log"), filepath.Join(dir, "target")
	f.cite(t, missing, folder)
	_, stderr := f.settle(t)
	f.wantNothing(t)
	wantSoh838Refused(t, stderr, "'"+missing+"'", "it is not there", "'"+folder+"': it is a folder")
}

// E3: each kind that is never kept is named with its reason, and a good file
// of the same report is still kept.
func TestSoh838RefusedKinds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links and pipes need a POSIX file system")
	}
	for _, tc := range []struct {
		name, reason string
		make         func(t *testing.T, dir, outside string) string
	}{
		{"folder", "it is a folder", func(t *testing.T, dir, _ string) string {
			soh838Write(t, "x", dir, "target", "x")
			return filepath.Join(dir, "target")
		}},
		{"link-inside", "it is a link", func(t *testing.T, dir, _ string) string {
			soh838Write(t, "inner", dir, "inner.log")
			return soh838Link(t, "inner.log", filepath.Join(dir, "link.log"))
		}},
		{"link-outside", "it is a link", func(t *testing.T, dir, outside string) string {
			return soh838Link(t, filepath.Join(outside, "secret.log"), filepath.Join(dir, "link.log"))
		}},
		{"folder-link-outside", "a link stands in its path inside the copy", func(t *testing.T, dir, outside string) string {
			soh838Link(t, outside, filepath.Join(dir, "logs"))
			return filepath.Join(dir, "logs", "secret.log")
		}},
		{"pipe", "it is not a regular file", func(t *testing.T, dir, _ string) string {
			return soh838Pipe(t, filepath.Join(dir, "pipe.log"))
		}},
		{"missing", "it is not there", func(_ *testing.T, dir, _ string) string {
			return filepath.Join(dir, "missing.log")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSoh838Fixture(t)
			dir := f.addCopy(t, "one", "worker")
			outside := t.TempDir()
			soh838Write(t, "outside secret", outside, "secret.log")
			good := soh838Write(t, "good\n", dir, "good.log")
			bad := tc.make(t, dir, outside)
			f.cite(t, bad, good)
			_, stderr := f.settle(t)
			f.want(t, [3]string{good, "good.log", "good\n"})
			wantSoh838Refused(t, stderr, "'"+bad+"'", tc.reason, "beside the report")
		})
	}
}

func soh838Link(t *testing.T, target, name string) string {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
	return name
}

// The file is replaced or still written between the check and the last byte:
// nothing of it is kept, and what a new link points at is never read.
func TestSoh838FileThatChangesWhileRead(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		open  bool // act before the open; otherwise after the last byte
		posix bool
		act   func(t *testing.T, log, outside string)
	}{
		{"link-before-open", true, true, func(t *testing.T, log, outside string) {
			_ = os.Remove(log)
			soh838Link(t, outside, log)
		}},
		{"link-inside-the-copy-before-open", true, true, func(t *testing.T, log, _ string) {
			soh838Write(t, "0123456789\n", filepath.Dir(log), "other.log")
			_ = os.Remove(log)
			soh838Link(t, "other.log", log)
		}},
		{"folder-link-before-open", true, true, func(t *testing.T, log, outside string) {
			soh838Write(t, "0123456789\n", filepath.Dir(outside), "run.log")
			if err := os.Rename(filepath.Dir(log), filepath.Dir(log)+".old"); err != nil {
				t.Error(err)
			}
			soh838Link(t, filepath.Dir(outside), filepath.Dir(log))
		}},
		{"pipe-before-open", true, true, func(t *testing.T, log, _ string) {
			_ = os.Remove(log)
			soh838Pipe(t, log)
		}},
		{"append-before-open", true, false, func(t *testing.T, log, _ string) { soh838Append(t, log) }},
		{"append-after-read", false, false, func(t *testing.T, log, _ string) { soh838Append(t, log) }},
		{"same-size-rewrite-after-read", false, false, func(t *testing.T, log, _ string) {
			soh838Write(t, "9876543210\n", log)
		}},
		{"replaced-after-read", false, true, func(t *testing.T, log, _ string) {
			next := soh838Write(t, "0123456789\n", log+".next")
			if err := os.Chtimes(next, old, old); err != nil {
				t.Error(err)
			}
			if err := os.Rename(next, log); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.posix && runtime.GOOS == "windows" {
				t.Skip("an open file is not replaced on Windows")
			}
			f := newSoh838Fixture(t)
			log := soh838Write(t, "0123456789\n", f.addCopy(t, "one", "worker"), "logs", "run.log")
			if err := os.Chtimes(log, old, old); err != nil {
				t.Fatal(err)
			}
			outside := soh838Write(t, "0123456789\n", t.TempDir(), "secret.log")
			f.cite(t, log)
			calls, reads := 0, 0
			hook := func(string) {
				if calls++; calls == 1 {
					tc.act(t, log, outside)
				}
			}
			if tc.open {
				evidenceBeforeOpen = hook
				evidenceBeforeCheck = func(string) { reads++ }
			} else {
				evidenceBeforeCheck = hook
			}
			t.Cleanup(func() { evidenceBeforeOpen, evidenceBeforeCheck = nil, nil })
			_, stderr := f.settle(t)
			if calls != 1 {
				t.Fatalf("the change ran %d times, want 1", calls)
			}
			// The folder is held open, so there the bytes are still those of
			// the checked file; the last look at the path refuses them.
			if reads != 0 && tc.name != "folder-link-before-open" {
				t.Fatal("wait read what took the place of the checked file")
			}
			f.wantNothing(t)
			wantSoh838Refused(t, stderr, log)
		})
	}
}

func soh838Append(t *testing.T, log string) {
	t.Helper()
	file, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("more\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// Only a copy whose row belongs to this worker is read.
func TestSoh838OnlyOwnCopies(t *testing.T) {
	f := newSoh838Fixture(t)
	mine := f.addCopy(t, "one", "worker")
	log := soh838Write(t, "mine", mine, "run.log")
	theirs := soh838Write(t, "theirs", f.addCopy(t, "two", "peer"), "run.log")
	ownerless := soh838Write(t, "nobody", f.addCopy(t, "three", "-"), "run.log")
	nested := soh838Write(t, "nested", f.addCopy(t, filepath.Join("one", "inner"), "peer"), "run.log")
	sibling := soh838Write(t, "sibling", f.copies, "one-evil", "run.log")
	f.cite(t, theirs, ownerless, nested, sibling, mine+"/../two/run.log", log)
	_, stderr := f.settle(t)
	f.want(t, [3]string{log, "run.log", "mine"})
	if strings.Contains(stderr, soh838Warning) {
		t.Fatalf("a path outside the worker's copies warned: %q", stderr)
	}
}

// A copy that is gone, or whose folder is now a link, gives nothing.
func TestSoh838CopyGoneOrReplaced(t *testing.T) {
	t.Run("gone", func(t *testing.T) {
		f := newSoh838Fixture(t)
		dir := f.addCopy(t, "one", "worker")
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		f.cite(t, filepath.Join(dir, "run.log"))
		_, stderr := f.settle(t)
		f.wantNothing(t)
		wantSoh838Refused(t, stderr, "the copy is gone")
	})
	t.Run("link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("a link needs a right that the runner does not have")
		}
		f := newSoh838Fixture(t)
		dir := f.addCopy(t, "one", "worker")
		outside, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		soh838Write(t, "secret", outside, "run.log")
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		soh838Link(t, outside, dir)
		f.cite(t, filepath.Join(dir, "run.log"))
		_, stderr := f.settle(t)
		f.wantNothing(t)
		wantSoh838Refused(t, stderr, "a link stands in the path of the copy")
	})
}

// The registry holds the resolved path and the report uses the path through
// the link: /var and /private/var on macOS, a linked TMPDIR elsewhere.
func TestSoh838CopyCitedThroughTheTmpdirLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a link needs a right that the runner does not have")
	}
	t.Run("tmpdir-link", func(t *testing.T) {
		f := newSoh838Fixture(t)
		link := soh838Link(t, f.copies, filepath.Join(t.TempDir(), "tmp"))
		f.env["TMPDIR"] = link
		soh838Write(t, "log", f.addCopy(t, "one", "worker"), "run.log")
		cited := filepath.Join(link, "one", "run.log")
		f.cite(t, cited, filepath.Join(f.copies, "one", "run.log"), filepath.Join(link, "one"))
		_, stderr := f.settle(t)
		f.want(t, [3]string{cited, "run.log", "log"})
		if strings.Contains(stderr, soh838Warning) {
			t.Fatalf("a second spelling warned: %q", stderr)
		}
	})
	t.Run("private-var", func(t *testing.T) {
		f := newSoh838Fixture(t)
		public, ok := strings.CutPrefix(f.copies, "/private")
		if !ok {
			t.Skip("only macOS has /private/var")
		}
		delete(f.env, "TMPDIR")
		soh838Write(t, "log", f.addCopy(t, "one", "worker"), "run.log")
		cited := filepath.Join(public, "one", "run.log")
		f.cite(t, cited)
		f.settle(t)
		f.want(t, [3]string{cited, "run.log", "log"})
	})
}

// Two copies with one file name, and a file with the name of the index: each
// one is kept under a name of its own.
func TestSoh838SameNameInTwoCopies(t *testing.T) {
	f := newSoh838Fixture(t)
	a, b := f.addCopy(t, "a", "worker"), f.addCopy(t, "b", "worker")
	first := soh838Write(t, "from a", a, "logs", "run.log")
	second := soh838Write(t, "from b", b, "logs", "run.log")
	index := soh838Write(t, "not the index", a, "index.tsv")
	file := soh838Write(t, "a file", b, "logs.d")
	below := soh838Write(t, "below", a, "logs.d", "x.log")
	f.cite(t, first, second, index, file, below)
	_, stderr := f.settle(t)
	f.want(t,
		[3]string{first, "logs/run.log", "from a"},
		[3]string{second, "b/logs/run.log", "from b"},
		[3]string{index, "a/index.tsv", "not the index"},
		[3]string{file, "logs.d", "a file"},
		[3]string{below, "a/logs.d/x.log", "below"})
	if strings.Contains(stderr, soh838Warning) {
		t.Fatalf("stderr=%q", stderr)
	}
}

// Windows citations: separators and letter case differ, and the kept path
// has the letters of the citation.
func TestSoh838WindowsCitations(t *testing.T) {
	setWaitPlatform(t, "win32")
	rows := []core.CopyRow{{Path: `D:\Copies\one`, Owner: "worker"}, {Path: `D:\Copies\one\Inner`, Owner: "peer"}}
	for cited, want := range map[string]string{
		`D:\Copies\one\Logs\Run.log`:  "Logs/Run.log",
		`d:/copies/ONE/Logs/Run.log`:  "Logs/Run.log",
		`D:\Copies\one`:               ".",
		`d:/copies/one/`:              ".",
		`D:\Copies\one\inner\run.log`: "",
		`D:\Copies\one-evil\run.log`:  "",
		`D:\Copies\two\run.log`:       "",
	} {
		c, ok := ownCopyCitation("worker", cited, rows, nil)
		if ok != (want != "") || ok && c.rel != want {
			t.Errorf("citation %q = %+v, %v; want the path %q", cited, c, ok, want)
		}
	}
}

// E4: a later wait copies nothing again, even when the log changed, still
// counts the files, and reads the folder after the copy left.
func TestSoh838SecondWaitKeepsTheFolder(t *testing.T) {
	f := newSoh838Fixture(t)
	dir := f.addCopy(t, "one", "worker")
	log := soh838Write(t, "first", dir, "run.log")
	f.cite(t, log)
	f.settle(t)
	before, err := os.Stat(f.evidence)
	if err != nil {
		t.Fatal(err)
	}
	soh838Write(t, "second", dir, "run.log")
	check := func(when string) {
		t.Helper()
		out, stderr := f.settle(t)
		f.want(t, [3]string{log, "run.log", "first"})
		after, err := os.Stat(f.evidence)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("%s: the folder was replaced (err=%v)", when, err)
		}
		if !strings.Contains(out, `"evidence_kept":1`) || strings.Contains(stderr, soh838Warning) || strings.Contains(stderr, "kept 1 file") {
			t.Fatalf("%s: stdout=%q stderr=%q", when, out, stderr)
		}
	}
	check("the copy still there")
	// F2: a file that the report cites only now is not kept, and is named.
	late := soh838Write(t, "late", dir, "late.log")
	f.cite(t, log, late)
	if err := os.Remove(filepath.Join(f.sd, "wait", "worker.copy-evidence-warned")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_, stderr := f.settle(t)
	f.want(t, [3]string{log, "run.log", "first"})
	wantSoh838Refused(t, stderr, "'"+late+"'", "it was not kept when the report settled first")
	if strings.Contains(stderr, "'"+log+"'") {
		t.Fatalf("the kept file was named too: %q", stderr)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := core.WriteCopies(f.sd, nil); err != nil {
		t.Fatal(err)
	}
	check("the copy released")
}

// E4: the settles meet after both read the file and before one publishes, so
// each one saw no folder.
func TestSoh838TwoWaitsAtOnce(t *testing.T) {
	f := newSoh838Fixture(t)
	content := strings.Repeat("line of a log\n", 20000)
	log := soh838Write(t, content, f.addCopy(t, "one", "worker"), "run.log")
	f.cite(t, log)
	body, err := os.ReadFile(f.report)
	if err != nil {
		t.Fatal(err)
	}
	const waits = 2
	var meet sync.WaitGroup
	meet.Add(waits)
	evidenceBeforeCheck = func(rel string) {
		if rel == "run.log" {
			meet.Done()
			meet.Wait()
		}
	}
	t.Cleanup(func() { evidenceBeforeCheck = nil })
	captureStderr(t).Grow(4096)
	platform.Stderr = &soh838Buffer{}
	var done sync.WaitGroup
	kept, warned := make([]int, waits), make([][]ReportWarning, waits)
	for i := range waits {
		done.Go(func() {
			kept[i], warned[i] = settleCopyEvidence(f.sd, "worker", f.report, string(body), f.ctx, f.env, "")
		})
	}
	done.Wait()
	for i := range waits {
		if kept[i] != 1 || len(warned[i]) != 0 {
			t.Fatalf("settle %d kept %d with %v, want 1 and no warning", i, kept[i], warned[i])
		}
	}
	f.want(t, [3]string{log, "run.log", content})
	f.noStage(t)
}

type soh838Buffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *soh838Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

// Something else already has the name of the folder: it is not touched, and
// a link there is not followed.
func TestSoh838ForeignFolderStays(t *testing.T) {
	for _, kind := range []string{"folder", "file", "link"} {
		t.Run(kind, func(t *testing.T) {
			f := newSoh838Fixture(t)
			log := soh838Write(t, "log", f.addCopy(t, "one", "worker"), "run.log")
			outside := t.TempDir()
			switch kind {
			case "folder":
				soh838Write(t, "note", f.evidence, "note.txt")
			case "file":
				soh838Write(t, "note", f.evidence)
			case "link":
				if runtime.GOOS == "windows" {
					t.Skip("a link needs a right that the runner does not have")
				}
				soh838Link(t, outside, f.evidence)
			}
			f.cite(t, log)
			out, stderr := f.settle(t)
			wantSoh838Refused(t, stderr, log, "not a folder that wait wrote")
			if strings.Contains(out, "evidence_kept") {
				t.Fatalf("stdout=%q", out)
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatalf("the target of the link has %v, err=%v", entries, err)
			}
			if _, err := os.Lstat(filepath.Join(f.evidence, "run.log")); err == nil {
				t.Fatal("wait wrote in a folder that is not its own")
			}
		})
	}
}

// A folder that cannot be written keeps nothing, leaves nothing and does not
// change the result of the wait.
func TestSoh838FailedWriteLeavesNothing(t *testing.T) {
	f := newSoh838Fixture(t)
	dir := f.addCopy(t, "one", "worker")
	log := soh838Write(t, "log", dir, "run.log")
	parent, err := os.OpenRoot(filepath.Dir(f.report))
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	// A folder of another writer has the name, so the last step fails after
	// every file is in the build folder.
	foreign := soh838Write(t, "note", f.evidence, "note.txt")
	files := []evidenceFile{{cited: log, kept: "run.log", sum: strings.Repeat("0", 64), data: []byte("x")}}
	if _, _, err := publishEvidence(parent, filepath.Base(f.evidence), files); err == nil {
		t.Fatal("the publication passed, want an error")
	}
	f.noStage(t)
	if got, err := os.ReadFile(foreign); err != nil || string(got) != "note" {
		t.Fatalf("the other folder changed: %q, err=%v", got, err)
	}
	if err := os.RemoveAll(f.evidence); err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		return
	}
	f.cite(t, log)
	reports := filepath.Dir(f.report)
	if err := os.Chmod(reports, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(reports, 0o700) })
	_, stderr := f.settle(t)
	f.wantNothing(t)
	wantSoh838Refused(t, stderr, log, "it could not be saved beside the report")
}

// E5: SOHO_NOWRITE=1 keeps nothing and gives the warning of before.
func TestSoh838NowriteKeepsNothing(t *testing.T) {
	f := newSoh838Fixture(t)
	log := soh838Write(t, "log", f.addCopy(t, "one", "worker"), "run.log")
	f.cite(t, log)
	f.env["SOHO_NOWRITE"] = "1"
	out, stderr := f.settle(t)
	f.wantNothing(t)
	wantSoh838Refused(t, stderr, "cites '"+log+"', "+soh838Warning+" to 'worker' that is removed at release: keep the cited evidence beside the report")
	if strings.Contains(out, "evidence_kept") {
		t.Fatalf("stdout=%q", out)
	}
	delete(f.env, "SOHO_NOWRITE")
	f.settle(t)
	f.want(t, [3]string{log, "run.log", "log"})
}

// E5: --observe keeps nothing; the wait after it keeps the file beside the
// scratch report and with the report's copy in the state dir.
func TestSoh838ObserveKeepsNothingAndTheMirrorTakesTheFolder(t *testing.T) {
	o := newObserveFixture(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := soh838Write(t, "log", dir, "logs", "run.log")
	if err := core.WriteCopies(o.sd, []core.CopyRow{{Path: dir, Owner: "worker", Pane: "-", Created: "c", Source: "-", Origin: "mutation-copy"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.report, []byte(observeReportBody+"\n- see `"+log+"`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	beside := strings.TrimSuffix(o.report, ".md") + ".evidence"
	mirrored := filepath.Join(o.sd, "reports", o.stem+".evidence")
	code, _, out, stderr := o.cmd(t, "worker", "--observe", "--timeout", "5000")
	if code != 0 || o.exists(beside) || o.exists(mirrored) || strings.Contains(out, "evidence_kept") || strings.Contains(stderr, soh838Warning) {
		t.Fatalf("observe exit=%d beside=%v mirrored=%v stdout=%q stderr=%q", code, o.exists(beside), o.exists(mirrored), out, stderr)
	}
	code, _, out, stderr = o.cmd(t, "worker", "--timeout", "5000")
	if code != 0 || !strings.Contains(out, `"evidence_kept":1`) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	for _, folder := range []string{beside, mirrored} {
		if got := o.read(t, filepath.Join(folder, "logs", "run.log")); got != "log" {
			t.Fatalf("%s has %q", folder, got)
		}
		if got := o.read(t, filepath.Join(folder, "index.tsv")); !strings.HasPrefix(got, log+"\tlogs/run.log\t") {
			t.Fatalf("%s index = %q", folder, got)
		}
	}
}

// The mirror takes only what the index names with its hash, never a link.
func TestSoh838MirrorRefusesAChangedFolder(t *testing.T) {
	for _, kind := range []string{"content", "link", "escape"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "link" && runtime.GOOS == "windows" {
				t.Skip("a link needs a right that the runner does not have")
			}
			ctx, env, state, _, stem := privateMirror(t)
			writeFiles(t, map[string]string{stem + ".md": "report\n", stem + ".brief.md": "brief\n"})
			secret := soh838Write(t, "log", t.TempDir(), "secret")
			sum := sha256.Sum256([]byte("log"))
			kept, folder := "run.log", stem+".evidence"
			file := soh838Write(t, "log", folder, "run.log")
			switch kind {
			case "content":
				soh838Write(t, "other", file)
			case "link":
				_ = os.Remove(file)
				soh838Link(t, secret, file)
			case "escape":
				kept = "../" + filepath.Base(stem) + ".md"
			}
			soh838Write(t, "/copy/run.log\t"+kept+"\t"+hex.EncodeToString(sum[:])+"\n", folder, "index.tsv")
			stderr := captureStderr(t)
			mirrorReport(state, "worker", stem+".md", ctx, env, "")
			base := filepath.Base(stem)
			if _, err := os.Lstat(filepath.Join(state, "reports", base+".evidence")); !os.IsNotExist(err) {
				t.Fatalf("the folder was mirrored (err=%v)", err)
			}
			if got, err := os.ReadFile(filepath.Join(state, "reports", base+".md")); err != nil || string(got) != "report\n" {
				t.Fatalf("report mirror = %q, err=%v", got, err)
			}
			reason := map[string]string{"content": "hash of the index", "link": "it is a link", "escape": "malformed"}[kind]
			if !strings.Contains(stderr.String(), base+".evidence") || !strings.Contains(stderr.String(), reason) {
				t.Fatalf("stderr=%q, want a warning with the folder and %q", stderr.String(), reason)
			}
		})
	}
}

// E6: the renamed-report lookup of wait never takes the folder for a report.
func TestSoh838LookupIgnoresTheFolder(t *testing.T) {
	sd := t.TempDir()
	reports := filepath.Join(sd, "reports")
	expected := filepath.Join(reports, "worker-20261224T100000.md")
	soh838Write(t, expected+"\n", sd, "last-report-worker")
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(sd, "last-report-worker"), past, past); err != nil {
		t.Fatal(err)
	}
	soh838Write(t, "# Report\n", reports, "worker-20261224T110000.evidence", "worker-20261224T120000.md")
	if got := ResolveRenamedReport(sd, "worker", expected, platform.Env{}); got != expected {
		t.Fatalf("lookup = %q, want the expected report", got)
	}
	other := soh838Write(t, "# Report\n", reports, "worker-20261224T110000.md")
	if got := ResolveRenamedReport(sd, "worker", expected, platform.Env{}); got != other {
		t.Fatalf("control: lookup = %q, want %q", got, other)
	}
}

// F3: two forms of one name are one file on some file systems. Every file is
// kept, the unrelated one included.
func TestSoh838NameTakenOnTheFileSystem(t *testing.T) {
	f := newSoh838Fixture(t)
	dir := f.addCopy(t, "one", "worker")
	composed := soh838Write(t, "coffee", dir, "caf\u00e9.log")
	decomposed := soh838Write(t, "coffee", dir, "cafe\u0301.log")
	good := soh838Write(t, "good", dir, "good.log")
	f.cite(t, composed, decomposed, good)
	_, stderr := f.settle(t)
	second := "cafe\u0301.log"
	if _, err := os.Stat(filepath.Join(f.evidence, "one")); err == nil {
		second = "one/" + second
	} else if runtime.GOOS == "darwin" {
		t.Fatalf("the second form has no name of its own: %v", err)
	}
	f.want(t, [3]string{composed, "caf\u00e9.log", "coffee"}, [3]string{decomposed, second, "coffee"}, [3]string{good, "good.log", "good"})
	if strings.Contains(stderr, soh838Warning) {
		t.Fatalf("stderr=%q", stderr)
	}
}

// F3: a file that finds no name at all is refused alone.
func TestSoh838FileWithoutAName(t *testing.T) {
	dir := t.TempDir()
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	bad, good := evidenceFile{cited: "/c/bad", kept: "bad\x00name", data: []byte("b")}, evidenceFile{cited: "/c/good", kept: "good.log", data: []byte("g")}
	kept, refused, err := publishEvidence(parent, "r.evidence", []evidenceFile{bad, good})
	if err != nil || len(kept) != 1 || kept[0].cited != "/c/good" || len(refused) != 1 || refused[0].cited != "/c/bad" || !strings.Contains(refused[0].reason, "no free name") {
		t.Fatalf("kept=%v refused=%v err=%v", kept, refused, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "r.evidence", "good.log")); err != nil || string(got) != "g" {
		t.Fatalf("good.log = %q, err=%v", got, err)
	}
	if kept, refused, err := publishEvidence(parent, "none.evidence", []evidenceFile{bad}); err != nil || len(kept) != 0 || len(refused) != 1 {
		t.Fatalf("kept=%v refused=%v err=%v", kept, refused, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("entries=%v err=%v, want only the first folder", entries, err)
	}
}

// F4: a link in any component refuses the file, also when it stays inside the
// copy; the same file by its own path follows the owner of its copy.
func TestSoh838LinkInAnyComponent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a link needs a right that the runner does not have")
	}
	for _, kind := range []string{"nested-copy-of-a-peer", "folder-of-the-same-copy", "deep"} {
		t.Run(kind, func(t *testing.T) {
			f := newSoh838Fixture(t)
			dir := f.addCopy(t, "one", "worker")
			good := soh838Write(t, "good", dir, "logs", "run.log")
			cited := filepath.Join(dir, "alias", "run.log")
			switch kind {
			case "nested-copy-of-a-peer":
				soh838Write(t, "theirs", f.addCopy(t, filepath.Join("one", "inner"), "peer"), "run.log")
				soh838Link(t, "inner", filepath.Join(dir, "alias"))
			case "folder-of-the-same-copy":
				soh838Link(t, "logs", filepath.Join(dir, "alias"))
			case "deep":
				soh838Write(t, "x", dir, "a", "b", "run.log")
				soh838Link(t, "a", filepath.Join(dir, "alias"))
				cited = filepath.Join(dir, "alias", "b", "run.log")
			}
			f.cite(t, cited, good)
			_, stderr := f.settle(t)
			f.want(t, [3]string{good, "logs/run.log", "good"})
			wantSoh838Refused(t, stderr, "'"+cited+"'", "a link stands in its path inside the copy")
		})
	}
}

// F6: a file whose name usually holds a secret is refused with that reason;
// the example names are kept.
func TestSoh838SecretNames(t *testing.T) {
	secrets := []string{
		".env", ".env.local", "server.pem", "server.key", "store.p12", "store.pfx",
		"id_rsa", "id_ed25519", "id_ecdsa", ".netrc", ".npmrc", ".pypirc",
		"credentials", "credentials.json", "CREDENTIALS.LOG", "credentials.go.json", "auth.json", "auth.go/.env", "sub/.env", "sub/ID_ED25519", "CERT.PEM", ".ENV.Production",
	}
	for _, name := range secrets {
		t.Run(name, func(t *testing.T) {
			f := newSoh838Fixture(t)
			dir := f.addCopy(t, "one", "worker")
			good := soh838Write(t, "good", dir, "good.log")
			secret := soh838Write(t, "token", dir, filepath.FromSlash(name))
			opened := []string{}
			evidenceBeforeOpen = func(rel string) { opened = append(opened, rel) }
			t.Cleanup(func() { evidenceBeforeOpen = nil })
			f.cite(t, secret, good)
			_, stderr := f.settle(t)
			f.want(t, [3]string{good, "good.log", "good"})
			wantSoh838Refused(t, stderr, "'"+secret+"'", "a file with this name usually holds a secret")
			if strings.Join(opened, " ") != "good.log" {
				t.Fatalf("wait opened %q, want only good.log", opened)
			}
		})
	}
	t.Run("kept", func(t *testing.T) {
		f := newSoh838Fixture(t)
		dir := f.addCopy(t, "one", "worker")
		cited, want := []string{}, [][3]string{}
		for _, name := range []string{".env.example", ".env.sample", ".env.template", ".ENV.EXAMPLE.d/run.log", "keys.log", "environment", "credentials-test.log", "id_rsa.pub", "oauth.json", "credentials.go", "src/Credentials.TSX"} {
			cited = append(cited, soh838Write(t, name, dir, filepath.FromSlash(name)))
			want = append(want, [3]string{cited[len(cited)-1], name, name})
		}
		f.cite(t, cited...)
		_, stderr := f.settle(t)
		f.want(t, want...)
		if strings.Contains(stderr, soh838Warning) {
			t.Fatalf("stderr=%q", stderr)
		}
	})
	t.Run("source-files", func(t *testing.T) {
		for _, name := range []string{"credentials.go", "credentials.ts", "credentials.tsx", "credentials.js", "credentials.mjs", "credentials.py", "credentials.rs", "credentials.java", "credentials.kt", "credentials.swift", "credentials.sql", "credentials.md", "CREDENTIALS.GO"} {
			if secretFileName(name) {
				t.Errorf("%s is refused", name)
			}
		}
		// The endings help only the name credentials.
		for _, name := range []string{"credentials.txt", "credentials.yaml", "credentials.go.bak", ".env.go", ".env.md"} {
			if !secretFileName(name) {
				t.Errorf("%s is kept", name)
			}
		}
	})
	t.Run("windows-stream", func(t *testing.T) {
		setWaitPlatform(t, "win32")
		if !secretFileName(".env::$DATA") {
			t.Fatal("another way to write .env passed")
		}
	})
}

// F7: copies_dir is a link and the report cites the copy through it.
func TestSoh838CopyCitedThroughTheCopiesDirLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a link needs a right that the runner does not have")
	}
	f := newSoh838Fixture(t)
	link := soh838Link(t, f.copies, filepath.Join(t.TempDir(), "copies"))
	f.ctx.Entries["copies_dir"] = core.ConfigEntry{Value: link}
	f.env["TMPDIR"] = t.TempDir()
	soh838Write(t, "log", f.addCopy(t, "one", "worker"), "run.log")
	cited := filepath.Join(link, "one", "run.log")
	f.cite(t, cited, filepath.Join(link, "one"))
	_, stderr := f.settle(t)
	f.want(t, [3]string{cited, "run.log", "log"})
	if strings.Contains(stderr, soh838Warning) {
		t.Fatalf("stderr=%q", stderr)
	}
}

// F1 of the second review: the warning, still one line, gives a secret its own
// advice and every other file the general one.
func TestSoh838SecretHasItsOwnAdvice(t *testing.T) {
	const general = "; keep the cited evidence beside the report, never only inside the copy"
	const secret = "a file with this name usually holds a secret; do not copy it if it holds a secret; if it does not, keep it beside the report under another name"
	for _, tc := range []struct {
		name  string
		cited []string
		want  func(dir string) string
	}{
		{"only-a-secret", []string{".env"}, func(dir string) string {
			return "'" + filepath.Join(dir, ".env") + "', inside a mutation copy registered to 'worker' that is removed at release, and wait did not keep it: " + secret
		}},
		{"only-another-file", []string{"gone.log"}, func(dir string) string {
			return "'" + filepath.Join(dir, "gone.log") + "', inside a mutation copy registered to 'worker' that is removed at release, and wait did not keep it: it is not there" + general
		}},
		{"both", []string{".env", "gone.log", "server.key"}, func(dir string) string {
			return "it is not there" + general + "; nor '" + filepath.Join(dir, ".env") + "': " + secret + "; nor '" + filepath.Join(dir, "server.key") + "': " + secret
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSoh838Fixture(t)
			dir := f.addCopy(t, "one", "worker")
			soh838Write(t, "token", dir, ".env")
			soh838Write(t, "token", dir, "server.key")
			cited := []string{}
			for _, name := range tc.cited {
				cited = append(cited, filepath.Join(dir, name))
			}
			f.cite(t, cited...)
			_, stderr := f.settle(t)
			line := ""
			for _, l := range strings.Split(stderr, "\n") {
				if strings.Contains(l, soh838Warning) {
					line = l
				}
			}
			wantSoh838Refused(t, line, tc.want(dir))
			if !strings.HasSuffix(line, tc.want(dir)) {
				t.Fatalf("the warning goes on after the advice: %q", line)
			}
		})
	}
	// A secret cited only after the first settle has another reason and the
	// same advice.
	t.Run("late", func(t *testing.T) {
		got := notKeptWarning("worker", []evidenceRefusal{{"/c/one/.env", "it was not kept when the report settled first"}})
		if len(got) != 1 || strings.Contains(got[0].Message, general) || !strings.Contains(got[0].Message, "do not copy it if it holds a secret") {
			t.Fatalf("warning = %v", got)
		}
	})
}

// Three copies in folders of one name: the third file needs a numbered name.
func TestSoh838ThreeCopiesWithOneFolderName(t *testing.T) {
	f := newSoh838Fixture(t)
	want := [][3]string{}
	cited := []string{}
	for i, kept := range []string{"logs/run.log", "same/logs/run.log", "same-2/logs/run.log"} {
		content := fmt.Sprintf("copy %d", i)
		log := soh838Write(t, content, f.addCopy(t, filepath.Join(fmt.Sprintf("p%d", i), "same"), "worker"), "logs", "run.log")
		cited = append(cited, log)
		want = append(want, [3]string{log, kept, content})
	}
	f.cite(t, cited...)
	_, stderr := f.settle(t)
	f.want(t, want...)
	if strings.Contains(stderr, soh838Warning) {
		t.Fatalf("stderr=%q", stderr)
	}
}

// A file that the mirror cannot create in the state dir is named; the others
// are mirrored.
func TestSoh838MirrorNamesAFileItCannotCreate(t *testing.T) {
	ctx, env, state, _, stem := privateMirror(t)
	writeFiles(t, map[string]string{stem + ".md": "report\n", stem + ".brief.md": "brief\n"})
	index := ""
	for _, name := range []string{"bad.log", "good.log"} {
		soh838Write(t, name, stem+".evidence", name)
		sum := sha256.Sum256([]byte(name))
		index += "/copy/" + name + "\t" + name + "\t" + hex.EncodeToString(sum[:]) + "\n"
	}
	soh838Write(t, index, stem+".evidence", "index.tsv")
	old := createEvidence
	createEvidence = func(root *os.Root, name string, flag int, mode os.FileMode) (*os.File, error) {
		if filepath.Base(name) == "bad.log" {
			return nil, fs.ErrPermission
		}
		return old(root, name, flag, mode)
	}
	t.Cleanup(func() { createEvidence = old })
	stderr := captureStderr(t)
	mirrorReport(state, "worker", stem+".md", ctx, env, "")
	folder := filepath.Join(state, "reports", filepath.Base(stem)+".evidence")
	if got, err := os.ReadFile(filepath.Join(folder, "good.log")); err != nil || string(got) != "good.log" {
		t.Fatalf("good.log = %q, err=%v", got, err)
	}
	if !strings.Contains(stderr.String(), "/copy/bad.log") || strings.Contains(stderr.String(), "/copy/good.log") {
		t.Fatalf("stderr=%q, want a warning that names only bad.log", stderr.String())
	}
}
