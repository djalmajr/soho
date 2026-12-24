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
	"slices"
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

// QueuedCopies prepares the copies of a worker whose registration is still in
// the queue of its sandbox, with the checks that release makes, and returns
// the checked rows, of any owner, that are not in copies.tsv yet. The cli package sets it:
// the checks are there, and it imports this package. With write it moves the
// worker's queue lines into the registry first. Nil reads the registry only.
var QueuedCopies func(agent, sd string, write bool, env platform.Env, cwd string) []core.CopyRow

// createEvidence is the exclusive create of a kept file. Tests make it fail
// for one name.
var createEvidence = (*os.Root).OpenFile

// Test seams for the two windows of a read: between the check of a file and
// its open, and between its last byte and the second check.
var (
	evidenceBeforeOpen  func(rel string)
	evidenceBeforeCheck func(rel string)
)

// evidenceFile is one kept file: the path as the report cites it, the kept
// path relative to the evidence folder (with slashes), the name of its copy,
// the content and its SHA-256 in hexadecimal.
type evidenceFile struct {
	cited, kept, copyName, sum string
	data                       []byte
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
func settleCopyEvidence(sd, agent, report, text string, ctx *core.Config, env platform.Env, cwd string) (int, []ReportWarning) {
	queued := []core.CopyRow{}
	if QueuedCopies != nil {
		queued = QueuedCopies(agent, sd, !core.Nowrite(env), env, cwd)
	}
	rows, err := core.ReadCopiesLimited(sd, 1<<20)
	if err != nil {
		rows = nil
	}
	// The registry comes first: for one path, its owner is the one that counts.
	rows = append(rows, queued...)
	links := copyLinks(ctx, env, cwd)
	citations := ownCopyCitations(agent, text, rows, links)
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
		kept, refused := settledEvidence(parent, name, agent, citations, rows, links)
		return kept, notKeptWarning(agent, refused)
	}
	files, refused := collectEvidence(citations, links)
	if len(files) == 0 {
		return 0, notKeptWarning(agent, refused)
	}
	published, unnamed, err := publishEvidence(parent, name, files)
	if err != nil {
		if _, statErr := parent.Lstat(name); statErr == nil {
			// Another wait published the folder of this report first.
			kept, late := settledEvidence(parent, name, agent, citations, rows, links)
			return kept, notKeptWarning(agent, late)
		}
		for _, file := range files {
			refused = append(refused, evidenceRefusal{file.cited, "it could not be saved beside the report (" + err.Error() + ")"})
		}
		return 0, notKeptWarning(agent, refused)
	}
	refused = append(refused, unnamed...)
	if len(published) == 0 {
		return 0, notKeptWarning(agent, refused)
	}
	fmt.Fprintf(platform.Stderr, "soho: wait: kept %d file(s) that the report of '%s' cites inside its mutation copy in %s\n", len(published), agent, filepath.Join(filepath.Dir(report), name))
	return len(published), notKeptWarning(agent, refused)
}

// settledEvidence reads the folder that an earlier settle published: nothing
// is copied again, and a citation without a line in the index is refused.
func settledEvidence(parent *os.Root, name, agent string, citations []evidenceCitation, rows []core.CopyRow, links []string) (int, []evidenceRefusal) {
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
		if c, ok := ownCopyCitation(agent, file.cited, rows, links); ok {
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
func ownCopyCitations(agent, text string, rows []core.CopyRow, links []string) []evidenceCitation {
	out := []evidenceCitation{}
	seen := map[[2]string]bool{}
	for _, cited := range citedAbsolutePaths(text) {
		c, ok := ownCopyCitation(agent, cited, rows, links)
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
func ownCopyCitation(agent, cited string, rows []core.CopyRow, links []string) (evidenceCitation, bool) {
	best, depth, owner := evidenceCitation{}, -1, ""
	for _, row := range rows {
		if !DeclaredPathAbs(row.Path) {
			continue
		}
		for _, dir := range copySpellings(row.Path, links) {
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
// use: the registry holds the resolved path, while the folder of the copies
// can go through a link (/var and /private/var on macOS). They come from the
// registry and from links (copyLinks), never from the report.
func copySpellings(dir string, links []string) []string {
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
	for _, link := range links {
		if resolved, err := filepath.EvalSymlinks(link); err == nil {
			if rel, ok := pathBelow(dir, resolved); ok {
				out = append(out, filepath.Join(link, filepath.FromSlash(rel)))
			}
		}
	}
	return out
}

// copyLinks lists the folders where soho makes copies, as the settings name
// them: TMPDIR and copies_dir. Each one can be a link.
func copyLinks(ctx *core.Config, env platform.Env, cwd string) []string {
	out := []string{}
	if tmp := env.Get("TMPDIR"); DeclaredPathAbs(tmp) {
		out = append(out, tmp)
	}
	if parent, configured, err := core.CopiesParent(ctx, env, cwd); err == nil && configured {
		out = append(out, parent)
	}
	return out
}

// openCopyRoot opens the folder of a registered copy. The registry holds a
// resolved path: when a link now stands anywhere in it, or the folder changes
// between the check and the open, the copy is not the registered one.
func openCopyRoot(dir string, links []string) (*os.Root, string) {
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "the copy is gone"
	}
	if err != nil {
		return nil, "the copy cannot be opened"
	}
	goos, same := startup.CurrentPlatform(), false
	for _, spelling := range copySpellings(dir, links) {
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
func collectEvidence(citations []evidenceCitation, links []string) ([]evidenceFile, []evidenceRefusal) {
	files, refused := []evidenceFile{}, []evidenceRefusal{}
	roots, causes := map[string]*os.Root{}, map[string]string{}
	defer func() {
		for _, root := range roots {
			if root != nil {
				_ = root.Close()
			}
		}
	}()
	total := int64(0)
	for _, c := range citations {
		root, opened := roots[c.copyDir]
		if !opened {
			root, causes[c.copyDir] = openCopyRoot(c.copyDir, links)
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
		files = append(files, evidenceFile{cited: c.cited, kept: c.rel, copyName: path.Base(strings.ReplaceAll(c.copyDir, `\`, "/")), sum: hex.EncodeToString(sum[:]), data: data})
	}
	return files, refused
}

// evidenceNames gives the names that a kept file can take, best first: its
// path inside the copy, then the same below the name of the copy, then with a
// number. There are more names than files, so one is free.
func evidenceNames(file evidenceFile) []string {
	out := []string{file.kept}
	base := file.copyName
	if base == "" {
		base = "copy"
	}
	for n := 1; n <= evidenceCountLimit+1; n++ {
		folder := base
		if n > 1 {
			folder = fmt.Sprintf("%s-%d", base, n)
		}
		out = append(out, path.Join(folder, file.kept))
	}
	return out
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

// secretFileNames are the names of files that usually hold a secret. A kept
// file outlives its copy, so these are refused by name; no file is opened to
// look for a secret.
var secretFileNames = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "id_rsa", "id_ed25519", "id_ecdsa",
	".netrc", ".npmrc", ".pypirc", "credentials", "credentials.*", "auth.json",
}

// These match a name above and hold no secret.
var exampleFileNames = []string{".env.example", ".env.sample", ".env.template"}

// "credentials." with one of these endings is source code or a document.
var sourceFileEndings = []string{".go", ".ts", ".tsx", ".js", ".mjs", ".py", ".rs", ".java", ".kt", ".swift", ".sql", ".md"}

func secretFileName(name string) bool {
	name = strings.ToLower(name)
	if startup.CurrentPlatform() == "win32" {
		// "name::$DATA" is another way to write name there.
		name, _, _ = strings.Cut(name, ":")
	}
	if strings.HasPrefix(name, "credentials.") && slices.Contains(sourceFileEndings, path.Ext(name)) {
		return false
	}
	matches := func(patterns []string) bool {
		for _, pattern := range patterns {
			if ok, _ := path.Match(pattern, name); ok {
				return true
			}
		}
		return false
	}
	return matches(secretFileNames) && !matches(exampleFileNames)
}

// openEvidenceDir opens the folder that holds rel, one component at a time by
// descriptor, and gives the last component. A link in any of them is refused:
// it can lead into the copy of another worker inside this one.
func openEvidenceDir(root *os.Root, rel string) (*os.Root, string, string) {
	parts := strings.Split(rel, "/")
	dir, err := root.OpenRoot(".")
	if err != nil {
		return nil, "", "the copy cannot be opened"
	}
	for _, part := range parts[:len(parts)-1] {
		info, err := dir.Lstat(part)
		next := (*os.Root)(nil)
		if err == nil && info.Mode()&fs.ModeSymlink == 0 {
			next, err = mirrorDirectory(dir, part, false)
		}
		_ = dir.Close()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, "", "it is not there"
		case err != nil:
			return nil, "", "it cannot be reached inside the copy"
		case next == nil:
			return nil, "", "a link stands in its path inside the copy"
		}
		dir = next
	}
	return dir, parts[len(parts)-1], ""
}

// checkEvidenceFile looks at one entry without following a link.
func checkEvidenceFile(root *os.Root, rel string) (fs.FileInfo, string) {
	dir, name, reason := openEvidenceDir(root, rel)
	if reason != "" {
		return nil, reason
	}
	defer func() { _ = dir.Close() }()
	return checkEvidenceEntry(dir, name)
}

func checkEvidenceEntry(dir *os.Root, name string) (fs.FileInfo, string) {
	info, err := dir.Lstat(name)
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
	case secretFileName(name):
		return nil, "a file with this name usually holds a secret"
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
	dir, name, reason := openEvidenceDir(root, rel)
	if reason != "" {
		return nil, reason
	}
	defer func() { _ = dir.Close() }()
	info, reason := checkEvidenceEntry(dir, name)
	if reason != "" {
		return nil, reason
	}
	if info.Size() > room {
		return nil, fmt.Sprintf("the files of the report would pass %d bytes in all", evidenceTotalLimit)
	}
	if evidenceBeforeOpen != nil {
		evidenceBeforeOpen(rel)
	}
	file, err := dir.OpenFile(name, platform.ReadOnlyNonBlocking, 0)
	if err != nil {
		return nil, "it cannot be read"
	}
	defer func() { _ = file.Close() }()
	unchanged := func(now fs.FileInfo) bool {
		return now != nil && now.Mode().IsRegular() && os.SameFile(info, now) && now.Size() == info.Size() && now.ModTime().Equal(info.ModTime())
	}
	if opened, err := file.Stat(); err != nil || !unchanged(opened) {
		return nil, changed
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil {
		return nil, "it cannot be read"
	}
	if evidenceBeforeCheck != nil {
		evidenceBeforeCheck(rel)
	}
	after, err := file.Stat()
	if err != nil || int64(len(data)) != info.Size() || !unchanged(after) {
		return nil, changed
	}
	// The same path, from the root again, must still be the same file.
	if entry, _ := checkEvidenceFile(root, rel); !unchanged(entry) {
		return nil, changed
	}
	return data, ""
}

// publishEvidence writes the folder under a private name and renames it into
// place, so a reader sees all of it or nothing. A folder that is already there
// is never replaced: the rename fails on one that has files. It returns the
// files with the name each one took. The file system decides whether a name is
// free (it can fold case, or two forms of one letter), and a file that finds no
// name is refused alone. Without any file there is no folder.
func publishEvidence(parent *os.Root, name string, files []evidenceFile) (kept []evidenceFile, refused []evidenceRefusal, err error) {
	stage := core.ReportEvidenceStageName(rand.Text())
	if err := parent.Mkdir(stage, 0o700); err != nil {
		return nil, nil, err
	}
	published := false
	defer func() {
		if !published {
			_ = parent.RemoveAll(stage)
		}
	}()
	// The index has its own name, which no kept file can take.
	taken := map[string]bool{core.ReportEvidenceIndex: true}
	index := strings.Builder{}
	for _, file := range files {
		out, taking, err := createEvidenceFile(parent, stage, file, taken)
		if err != nil {
			refused = append(refused, evidenceRefusal{file.cited, "it found no free name beside the report (" + err.Error() + ")"})
			continue
		}
		_, writeErr := out.Write(file.data)
		if err := errors.Join(writeErr, out.Close()); err != nil {
			return nil, nil, err
		}
		file.kept = taking
		taken[strings.ToLower(taking)] = true
		kept = append(kept, file)
		index.WriteString(file.cited + "\t" + file.kept + "\t" + file.sum + "\n")
	}
	if len(kept) == 0 {
		return nil, refused, nil
	}
	out, err := parent.OpenFile(filepath.Join(stage, core.ReportEvidenceIndex), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	_, writeErr := out.WriteString(index.String())
	if err := errors.Join(writeErr, out.Close()); err != nil {
		return nil, nil, err
	}
	if err := parent.Rename(stage, name); err != nil {
		return nil, nil, err
	}
	published = true
	return kept, refused, nil
}

// createEvidenceFile creates a kept file under the first name that is free in
// taken and on the file system, and returns that name.
func createEvidenceFile(parent *os.Root, stage string, file evidenceFile, taken map[string]bool) (*os.File, string, error) {
	cause := errors.New("every name is taken")
	for _, name := range evidenceNames(file) {
		if !evidenceNameFree(taken, name) {
			continue
		}
		target := filepath.Join(stage, filepath.FromSlash(name))
		err := parent.MkdirAll(filepath.Dir(target), 0o700)
		if err == nil {
			var out *os.File
			if out, err = createEvidence(parent, target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
				return out, name, nil
			}
		}
		cause = err
	}
	return nil, "", cause
}

// WroteEvidence reports whether dir is an evidence folder that wait wrote: a
// real folder with an index.tsv of the right form.
func WroteEvidence(dir string) bool {
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return false
	}
	defer func() { _ = parent.Close() }()
	_, err = readEvidenceIndex(parent, filepath.Base(dir))
	return err == nil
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
		if len(fields) != 3 {
			return nil, errors.New(core.ReportEvidenceIndex + ": malformed")
		}
		if _, err := hex.DecodeString(fields[2]); err != nil || !filepath.IsLocal(filepath.FromSlash(fields[1])) || len(fields[2]) != 2*sha256.Size || len(out) == evidenceCountLimit {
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
	_, refused, err := publishEvidence(to, name, files)
	if err != nil {
		if _, statErr := to.Lstat(name); statErr != nil {
			return err
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s: %s", refused[0].cited, refused[0].reason)
	}
	return nil
}

// notKeptWarning names each cited file that was not kept, with its reason, in
// one warning. A file whose name usually holds a secret comes last, each with
// its own advice: the general one would ask for the copy that wait refused.
func notKeptWarning(agent string, refused []evidenceRefusal) []ReportWarning {
	if len(refused) == 0 {
		return []ReportWarning{}
	}
	others, secrets := []evidenceRefusal{}, []evidenceRefusal{}
	for _, r := range refused {
		if secretFileName(path.Base(filepath.ToSlash(r.cited))) {
			secrets = append(secrets, r)
		} else {
			others = append(others, r)
		}
	}
	message := ""
	name := func(r evidenceRefusal) {
		if message == "" {
			message = fmt.Sprintf("report of '%s' cites '%s', inside a mutation copy registered to '%s' that is removed at release, and wait did not keep it: %s", agent, r.cited, agent, r.reason)
			return
		}
		message += fmt.Sprintf("; nor '%s': %s", r.cited, r.reason)
	}
	for _, r := range others {
		name(r)
	}
	if len(others) > 0 {
		message += "; keep the cited evidence beside the report, never only inside the copy"
	}
	for _, r := range secrets {
		name(r)
		message += "; do not copy it if it holds a secret; if it does not, keep it beside the report under another name"
	}
	return []ReportWarning{{WarningCopyEvidence, message}}
}
