package wait

// SOH-838: release removes a worker's mutation copies, so a log that the
// report cites inside one of them is lost to the next reader. When a report
// settles, wait keeps the cited files of the worker's own copies beside the
// report. The report is text of a worker, so a cited path is only a name
// here: it is matched against the registry rows on paper, and each file is
// then opened through an os.Root of the registered copy, which no link leaves.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/startup"
)

// The limits of one report's evidence. A file over a limit is not cut: it is
// not kept, and the warning names it.
const (
	evidenceFileLimit  = 5 << 20
	evidenceCountLimit = 20
	evidenceTotalLimit = 20 << 20
	evidenceIndexLimit = 1 << 20
)

// Test seams for the two windows of a read: between the check of a file and
// its open, and between its last byte and the second check.
var (
	evidenceBeforeOpen  func(rel string)
	evidenceBeforeCheck func(rel string)
)

// evidenceFile is one kept file: the path as the report cites it, the kept
// path relative to the evidence folder (with slashes), the content and its
// SHA-256 in hexadecimal.
type evidenceFile struct {
	cited, kept, sum string
	data             []byte
}

// evidenceRefusal is one cited path that was not kept, and why.
type evidenceRefusal struct{ cited, reason string }

// evidenceCitation is a cited path inside a copy of the worker: the registry
// path of the copy and the path below it, with slashes.
type evidenceCitation struct{ cited, copyDir, rel string }

// settleCopyEvidence keeps the cited files of a settled report and returns
// how many files its evidence folder holds, with the warning that names what
// was not kept. SOHO_NOWRITE=1 keeps nothing and only warns. A failure never
// changes the result of the wait.
func settleCopyEvidence(sd, agent, report, text string, env platform.Env) (int, []ReportWarning) {
	rows, err := core.ReadCopiesLimited(sd, 1<<20)
	if err != nil {
		rows = nil
	}
	citations := ownCopyCitations(agent, text, rows, env)
	if core.Nowrite(env) {
		return 0, copyEvidenceWarning(agent, citations)
	}
	parent, err := os.OpenRoot(filepath.Dir(report))
	if err != nil {
		return 0, copyEvidenceWarning(agent, citations)
	}
	defer func() { _ = parent.Close() }()
	name := core.ReportEvidenceName(filepath.Base(report))
	if _, err := parent.Lstat(name); err == nil {
		kept, refused := settledEvidence(parent, name, agent, citations, rows, env)
		return kept, notKeptWarning(agent, refused)
	}
	files, refused := collectEvidence(citations, env)
	if len(files) == 0 {
		return 0, notKeptWarning(agent, refused)
	}
	if err := publishEvidence(parent, name, files); err != nil {
		if _, statErr := parent.Lstat(name); statErr == nil {
			// Another wait published the folder of this report first.
			kept, late := settledEvidence(parent, name, agent, citations, rows, env)
			return kept, notKeptWarning(agent, late)
		}
		for _, file := range files {
			refused = append(refused, evidenceRefusal{file.cited, "it could not be saved beside the report (" + err.Error() + ")"})
		}
		return 0, notKeptWarning(agent, refused)
	}
	fmt.Fprintf(platform.Stderr, "soho: wait: kept %d file(s) that the report of '%s' cites inside its mutation copy in %s\n", len(files), agent, filepath.Join(filepath.Dir(report), name))
	return len(files), notKeptWarning(agent, refused)
}

// settledEvidence reads the folder that an earlier settle published: nothing
// is copied again, and a citation without a line in the index is refused.
func settledEvidence(parent *os.Root, name, agent string, citations []evidenceCitation, rows []core.CopyRow, env platform.Env) (int, []evidenceRefusal) {
	refused := []evidenceRefusal{}
	index, err := readEvidenceIndex(parent, name)
	if err != nil {
		for _, c := range citations {
			refused = append(refused, evidenceRefusal{c.cited, name + " is already beside the report and is not a folder that wait wrote"})
		}
		return 0, refused
	}
	kept := map[[2]string]bool{}
	for _, file := range index {
		if c, ok := ownCopyCitation(agent, file.cited, rows, env); ok {
			kept[c.key()] = true
		}
	}
	for _, c := range citations {
		if !kept[c.key()] {
			refused = append(refused, evidenceRefusal{c.cited, "it was not kept when the report settled first"})
		}
	}
	return len(index), refused
}

// key names the cited file whatever the spelling of the citation.
func (c evidenceCitation) key() [2]string {
	return [2]string{c.copyDir, platform.CanonPath(c.rel, startup.CurrentPlatform())}
}

// ownCopyCitations lists, in report order and once for each file, the cited
// paths inside the worker's own copies. The root of a copy is not evidence.
func ownCopyCitations(agent, text string, rows []core.CopyRow, env platform.Env) []evidenceCitation {
	out := []evidenceCitation{}
	seen := map[[2]string]bool{}
	for _, cited := range citedAbsolutePaths(text) {
		c, ok := ownCopyCitation(agent, cited, rows, env)
		if !ok || c.rel == "." || seen[c.key()] {
			continue
		}
		seen[c.key()] = true
		out = append(out, c)
	}
	return out
}

// ownCopyCitation matches one cited path with the registry, on paper only:
// the file system is not asked about a path that a report names. The deepest
// registered copy wins, so a copy of another worker inside this worker's copy
// stays that worker's.
func ownCopyCitation(agent, cited string, rows []core.CopyRow, env platform.Env) (evidenceCitation, bool) {
	best, depth, owner := evidenceCitation{}, -1, ""
	for _, row := range rows {
		if !DeclaredPathAbs(row.Path) {
			continue
		}
		for _, dir := range copySpellings(row.Path, env) {
			rel, ok := pathBelow(cited, dir)
			// The shorter the rest, the deeper the copy.
			if ok && (depth < 0 || relDepth(rel) < depth) {
				best, depth, owner = evidenceCitation{cited, row.Path, rel}, relDepth(rel), row.Owner
			}
		}
	}
	return best, depth >= 0 && owner == agent
}

func relDepth(rel string) int {
	if rel == "." {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

// pathBelow gives the part of cited below dir, in the letter case of the
// citation and with slashes; "." is dir itself.
func pathBelow(cited, dir string) (string, bool) {
	if !citedPathInside(cited, dir) {
		return "", false
	}
	slash := func(p string) []string {
		if startup.CurrentPlatform() == "win32" {
			p = strings.ReplaceAll(p, `\`, "/")
		}
		return strings.Split(strings.TrimSuffix(path.Clean(p), "/"), "/")
	}
	rest := slash(cited)[len(slash(dir)):]
	if len(rest) == 0 {
		return ".", true
	}
	return strings.Join(rest, "/"), true
}

// copySpellings gives the other names of a registered copy that a report can
// use: the registry holds the resolved path, while a worker's TMPDIR can go
// through a link (/var and /private/var on macOS). They come from the
// registry and from soho's own TMPDIR, never from the report.
func copySpellings(dir string, env platform.Env) []string {
	out := []string{dir}
	if startup.CurrentPlatform() == "darwin" {
		for _, link := range []string{"/var", "/tmp", "/etc"} {
			if rel, ok := pathBelow(dir, "/private"+link); ok {
				out = append(out, path.Join(link, rel))
			} else if rel, ok := pathBelow(dir, link); ok {
				out = append(out, path.Join("/private"+link, rel))
			}
		}
	}
	if tmp := env.Get("TMPDIR"); tmp != "" && DeclaredPathAbs(tmp) {
		if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
			if rel, ok := pathBelow(dir, resolved); ok {
				out = append(out, filepath.Join(tmp, filepath.FromSlash(rel)))
			}
		}
	}
	return out
}

// openCopyRoot opens the folder of a registered copy. The registry holds a
// resolved path: when a link now stands anywhere in it, or the folder changes
// between the check and the open, the copy is not the registered one.
func openCopyRoot(dir string, env platform.Env) (*os.Root, string) {
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "the copy is gone"
	}
	if err != nil {
		return nil, "the copy cannot be opened"
	}
	goos, same := startup.CurrentPlatform(), false
	for _, spelling := range copySpellings(dir, env) {
		same = same || platform.CanonPath(spelling, goos) == platform.CanonPath(resolved, goos)
	}
	if !same {
		return nil, "a link stands in the path of the copy"
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.IsDir() {
		return nil, "the copy is not a folder"
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, "the copy cannot be opened"
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, "the copy changed while it was opened"
	}
	return root, ""
}

// collectEvidence reads the cited files, in report order, up to the limits.
func collectEvidence(citations []evidenceCitation, env platform.Env) ([]evidenceFile, []evidenceRefusal) {
	files, refused := []evidenceFile{}, []evidenceRefusal{}
	roots, causes := map[string]*os.Root{}, map[string]string{}
	defer func() {
		for _, root := range roots {
			if root != nil {
				_ = root.Close()
			}
		}
	}()
	// The index has its own name, which no kept file can take.
	taken := map[string]bool{core.ReportEvidenceIndex: true}
	total := int64(0)
	for _, c := range citations {
		root, opened := roots[c.copyDir]
		if !opened {
			root, causes[c.copyDir] = openCopyRoot(c.copyDir, env)
			roots[c.copyDir] = root
		}
		if root == nil {
			refused = append(refused, evidenceRefusal{c.cited, causes[c.copyDir]})
			continue
		}
		if len(files) >= evidenceCountLimit {
			// What cannot be kept anyway says so before the limit does.
			reason := fmt.Sprintf("the report already has %d kept files", evidenceCountLimit)
			if _, cause := checkEvidenceFile(root, c.rel); cause != "" {
				reason = cause
			}
			refused = append(refused, evidenceRefusal{c.cited, reason})
			continue
		}
		data, reason := readEvidenceFile(root, c.rel, evidenceTotalLimit-total)
		if reason != "" {
			refused = append(refused, evidenceRefusal{c.cited, reason})
			continue
		}
		total += int64(len(data))
		sum := sha256.Sum256(data)
		files = append(files, evidenceFile{cited: c.cited, kept: freeEvidenceName(taken, c), sum: hex.EncodeToString(sum[:]), data: data})
	}
	return files, refused
}

// freeEvidenceName gives the kept path of a file: its path inside the copy.
// When a file of another copy has that path, the name of the copy goes in
// front, and then a number. Letter case is folded, because the folder can be
// on a file system that does not tell it apart.
func freeEvidenceName(taken map[string]bool, c evidenceCitation) string {
	base := path.Base(strings.ReplaceAll(c.copyDir, `\`, "/"))
	name := c.rel
	for n := 2; !evidenceNameFree(taken, name); n++ {
		name = path.Join(base, c.rel)
		if n > 2 {
			name = path.Join(fmt.Sprintf("%s-%d", base, n-1), c.rel)
		}
	}
	taken[strings.ToLower(name)] = true
	return name
}

// evidenceNameFree refuses a path that is taken, that needs a folder where a
// file is, or that is a folder of another file.
func evidenceNameFree(taken map[string]bool, name string) bool {
	name = strings.ToLower(name)
	for other := range taken {
		if other == name || strings.HasPrefix(name, other+"/") || strings.HasPrefix(other, name+"/") {
			return false
		}
	}
	return true
}

// checkEvidenceFile looks at one entry without following it when it is a link.
func checkEvidenceFile(root *os.Root, rel string) (fs.FileInfo, string) {
	info, err := root.Lstat(filepath.FromSlash(rel))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "it is not there"
	case err != nil:
		return nil, "it cannot be reached inside the copy"
	case info.Mode()&fs.ModeSymlink != 0:
		return nil, "it is a link"
	case info.IsDir():
		return nil, "it is a folder"
	case !info.Mode().IsRegular():
		return nil, "it is not a regular file"
	case info.Size() > evidenceFileLimit:
		return nil, fmt.Sprintf("it has %d bytes and the limit is %d for each file", info.Size(), evidenceFileLimit)
	}
	return info, ""
}

// readEvidenceFile reads one file by descriptor. The descriptor must be the
// entry that was checked, and the entry, its size and its time must be the
// same after the last byte: a log that is still written is refused, and so is
// a link that takes the place of the file. A pipe in its place never blocks.
func readEvidenceFile(root *os.Root, rel string, room int64) ([]byte, string) {
	const changed = "it changed while it was read"
	info, reason := checkEvidenceFile(root, rel)
	if reason != "" {
		return nil, reason
	}
	if info.Size() > room {
		return nil, fmt.Sprintf("the files of the report would pass %d bytes in all", evidenceTotalLimit)
	}
	if evidenceBeforeOpen != nil {
		evidenceBeforeOpen(rel)
	}
	name := filepath.FromSlash(rel)
	file, err := root.OpenFile(name, platform.ReadOnlyNonBlocking, 0)
	if err != nil {
		return nil, "it cannot be read"
	}
	defer func() { _ = file.Close() }()
	unchanged := func(now fs.FileInfo, err error) bool {
		return err == nil && now.Mode().IsRegular() && os.SameFile(info, now) && now.Size() == info.Size() && now.ModTime().Equal(info.ModTime())
	}
	if !unchanged(file.Stat()) {
		return nil, changed
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil {
		return nil, "it cannot be read"
	}
	if evidenceBeforeCheck != nil {
		evidenceBeforeCheck(rel)
	}
	if int64(len(data)) != info.Size() || !unchanged(file.Stat()) || !unchanged(root.Lstat(name)) {
		return nil, changed
	}
	return data, ""
}

// publishEvidence writes the folder under a private name and renames it into
// place, so a reader sees all of it or nothing. A folder that is already there
// is never replaced: the rename fails on one that has files.
func publishEvidence(parent *os.Root, name string, files []evidenceFile) (err error) {
	stage := core.ReportEvidenceStageName(rand.Text())
	if err := parent.Mkdir(stage, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = parent.RemoveAll(stage)
		}
	}()
	index := strings.Builder{}
	for _, file := range files {
		target := filepath.Join(stage, filepath.FromSlash(file.kept))
		if err := parent.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := writeEvidenceFile(parent, target, file.data); err != nil {
			return err
		}
		index.WriteString(file.cited + "\t" + file.kept + "\t" + file.sum + "\n")
	}
	if err := writeEvidenceFile(parent, filepath.Join(stage, core.ReportEvidenceIndex), []byte(index.String())); err != nil {
		return err
	}
	return parent.Rename(stage, name)
}

func writeEvidenceFile(parent *os.Root, name string, data []byte) error {
	file, err := parent.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}

// readEvidenceIndex reads the index of a published folder, without content.
// A link, or a folder without an index of the right form, is an error.
func readEvidenceIndex(parent *os.Root, name string) ([]evidenceFile, error) {
	dir, err := mirrorDirectory(parent, name, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	raw, reason := readEvidenceFile(dir, core.ReportEvidenceIndex, evidenceIndexLimit)
	if reason != "" {
		return nil, errors.New(core.ReportEvidenceIndex + ": " + reason)
	}
	out := []evidenceFile{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || !filepath.IsLocal(filepath.FromSlash(fields[1])) || len(fields[2]) != 2*sha256.Size || len(out) == evidenceCountLimit {
			return nil, errors.New(core.ReportEvidenceIndex + ": malformed")
		}
		out = append(out, evidenceFile{cited: fields[0], kept: fields[1], sum: fields[2]})
	}
	return out, nil
}

// mirrorEvidence publishes the evidence folder of a scratch report beside the
// report's copy in the state dir. The first copy stays, like the report's.
func mirrorEvidence(from, to *os.Root, report string) error {
	name := core.ReportEvidenceName(filepath.Base(report))
	if _, err := from.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := to.Lstat(name); err == nil {
		return nil
	}
	files, err := readEvidenceIndex(from, name)
	if err != nil {
		return err
	}
	dir, err := mirrorDirectory(from, name, false)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	room := int64(evidenceTotalLimit)
	for i := range files {
		data, reason := readEvidenceFile(dir, files[i].kept, room)
		if reason != "" {
			return fmt.Errorf("%s: %s", files[i].kept, reason)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != files[i].sum {
			return fmt.Errorf("%s: it does not have the hash of the index", files[i].kept)
		}
		room -= int64(len(data))
		files[i].data = data
	}
	if err := publishEvidence(to, name, files); err != nil {
		if _, statErr := to.Lstat(name); statErr != nil {
			return err
		}
	}
	return nil
}

// notKeptWarning names each cited file that was not kept, with its reason, in
// one warning.
func notKeptWarning(agent string, refused []evidenceRefusal) []ReportWarning {
	if len(refused) == 0 {
		return []ReportWarning{}
	}
	message := fmt.Sprintf("report of '%s' cites '%s', inside a mutation copy registered to '%s' that is removed at release, and wait did not keep it: %s", agent, refused[0].cited, agent, refused[0].reason)
	for _, r := range refused[1:] {
		message += fmt.Sprintf("; nor '%s': %s", r.cited, r.reason)
	}
	return []ReportWarning{{WarningCopyEvidence, message + "; keep the cited evidence beside the report, never only inside the copy"}}
}
