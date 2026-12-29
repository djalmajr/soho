// Package once implements `soho once`: it runs a command only when it has
// not already passed on this exact content. The content key is a SHA-256
// over a versioned, length-prefixed encoding of the working tree (a
// hash of the bytes on the disk, listed by Git), the call's folder and argument
// list, the operating system, the resolved program, PATH and the
// declared environment variables (hashed with a local salt; values are
// never stored or printed) and the declared files. A pass is recorded
// as one flat JSON file per key beside the queue state, and only after
// the key is recomputed and found unchanged. Any doubt about the key or
// the record means "not passed": the command runs.
package once

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
)

// DefaultMaxAgeDays is the record age limit when once_max_age_days is unset.
const DefaultMaxAgeDays = 14

// Schema is the record format version. Records of schema 1 (the
// temporary-index tree) never answer: a doubt runs and heals.
const Schema = 2

const recordLimit = 1 << 20
const saltMinBytes = 16
const saltBytes = 32

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Options carries one `soho once` invocation.
type Options struct {
	Env        platform.Env
	Cwd        string
	Stdout     io.Writer
	Stderr     io.Writer
	Argv       []string // the command after `--`
	Check      bool
	Again      string
	JSON       bool
	MaxAgeDays int
	EnvNames   string // project once.env, comma-separated names
	Files      string // project once.files, comma-separated relative paths
	AllowWrite bool
	Now        func() time.Time
}

// FileHash is one declared file (or one file inside a declared folder).
type FileHash struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Record is the flat JSON file stored per key.
type Record struct {
	Schema   int        `json:"schema"`
	Key      string     `json:"key"`
	Project  string     `json:"project"`
	Worktree string     `json:"worktree"`
	Tree     string     `json:"tree"`
	Commit   string     `json:"commit"`
	Dir      string     `json:"dir"`
	Argv     []string   `json:"argv"`
	OS       string     `json:"os"`
	Arch     string     `json:"arch"`
	Program  string     `json:"program"`
	EnvNames []string   `json:"env_names"`
	Files    []FileHash `json:"files"`
	Started  string     `json:"started"`
	Duration int64      `json:"duration_ms"`
	Exit     int        `json:"exit"`
	Host     string     `json:"host"`
	Again    string     `json:"again"`
}

// KeyInfo is the computed identity of one invocation.
type KeyInfo struct {
	Key        string
	Tree       string
	Commit     string
	Project    string
	Worktree   string
	Dir        string
	Argv       []string // nice-stripped argv
	OS         string
	Arch       string
	Program    string // key form: "rel:<path>" inside the repo, else the full path
	ProgramAbs string // resolved absolute path, for hashing
	EnvNames   []string
	Files      []FileHash
}

// Run executes one `soho once` invocation and returns its exit code.
func Run(opts Options) int {
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if len(opts.Argv) == 0 {
		fmt.Fprintln(opts.Stderr, "usage: soho once [--check] [--again <reason>] [--json] -- <command> [args…]")
		return 2
	}
	if opts.Check && opts.Again != "" {
		fmt.Fprintln(opts.Stderr, "soho once: --again does not go with --check")
		return 2
	}
	if opts.JSON && !opts.Check {
		fmt.Fprintln(opts.Stderr, "soho once: --json goes only with --check")
		return 2
	}
	if !opts.AllowWrite && !opts.Check {
		fmt.Fprintln(opts.Stderr, "soho once: SOHO_NOWRITE=1 is read-only; only --check runs")
		return 2
	}
	maxAge := time.Duration(opts.MaxAgeDays) * 24 * time.Hour
	if opts.MaxAgeDays <= 0 {
		maxAge = DefaultMaxAgeDays * 24 * time.Hour
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	cwd := opts.Cwd
	if cwd == "" {
		dir, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(opts.Stderr, "soho once: cannot read the working directory: %v\n", err)
			return 125
		}
		cwd = dir
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		fmt.Fprintf(opts.Stderr, "soho once: cannot resolve the working directory: %v\n", err)
		return 125
	}
	if resolved, err := filepath.EvalSymlinks(absCwd); err == nil {
		absCwd = resolved
	}
	repo, isRepo, err := discoverRepo(opts.Env, absCwd)
	if err != nil {
		// A failing Git probe is a doubt, not proof of "not a repository":
		// run the command and record nothing.
		if opts.Check {
			return checkAnswer(opts, "", "cannot verify this content: "+sanitize(err.Error()))
		}
		fmt.Fprintf(opts.Stderr, "soho once: cannot verify this content (%s); running the command\n", sanitize(err.Error()))
		return runPayload(opts.Argv, absCwd, opts.Env.List(), opts.Stdout, opts.Stderr)
	}
	if !isRepo {
		return notRepo(opts, absCwd, "not a Git repository")
	}
	if repo.bare {
		return notRepo(opts, absCwd, "bare repository")
	}
	stopSignals := armSignalGuard()
	info, err := computeKey(opts, repo, absCwd, !opts.Check && opts.AllowWrite)
	stopSignals()
	if err != nil {
		if opts.Check {
			return checkAnswer(opts, "", "cannot verify this content: "+sanitize(err.Error()))
		}
		fmt.Fprintf(opts.Stderr, "soho once: cannot verify this content (%s); running the command\n", sanitize(err.Error()))
		return runPayload(opts.Argv, absCwd, opts.Env.List(), opts.Stdout, opts.Stderr)
	}
	if opts.Check {
		return checkRecord(opts, info, maxAge, now())
	}
	dir, err := defaultRecordDir(opts.Env)
	if err != nil {
		fmt.Fprintf(opts.Stderr, "soho once: cannot verify this content (%s); running the command\n", sanitize(err.Error()))
		return runPayload(opts.Argv, absCwd, opts.Env.List(), opts.Stdout, opts.Stderr)
	}
	rec, _, doubtErr := readRecord(dir, info.Key, maxAge, now(), true)
	if doubtErr != nil {
		// A doubt about the record runs the command; a clean pass after
		// it is still recorded (recomputing the key), which heals a
		// corrupt record instead of leaving it doubted forever.
		fmt.Fprintf(opts.Stderr, "soho once: cannot verify this content (%s); running the command\n", sanitize(doubtErr.Error()))
	} else if rec != nil && opts.Again == "" {
		fmt.Fprintf(opts.Stderr, "%s\n", alreadyPassedLine(rec))
		return 0
	}
	// An old pass leaves before the run and not after it: a run that is ended
	// halfway must not leave it behind.
	if err := removeRecord(dir, info.Key); err != nil {
		fmt.Fprintf(opts.Stderr, "soho once: could not remove the old record for this content (%s)\n", sanitize(err.Error()))
	}
	started := now()
	code := runPayload(opts.Argv, absCwd, opts.Env.List(), opts.Stdout, opts.Stderr)
	elapsed := now().Sub(started)
	if code != 0 {
		// A later failure removes the pass (D1): the next call must run.
		if err := removeRecord(dir, info.Key); err != nil {
			fmt.Fprintf(opts.Stderr, "soho once: could not remove the old record for this content (%s)\n", sanitize(err.Error()))
		}
		return code
	}
	stopSignals = armSignalGuard()
	again, err2 := computeKey(opts, repo, absCwd, true)
	stopSignals()
	if err2 != nil {
		fmt.Fprintf(opts.Stderr, "soho once: could not re-verify the content after the run; not recorded\n")
		return 0
	}
	if again.Key != info.Key {
		fmt.Fprintf(opts.Stderr, "soho once: content changed during the run; not recorded\n")
		return 0
	}
	host, _ := os.Hostname()
	record := Record{
		Schema: Schema, Key: info.Key, Project: info.Project, Worktree: info.Worktree,
		Tree: info.Tree, Commit: info.Commit, Dir: info.Dir, Argv: info.Argv,
		OS: info.OS, Arch: info.Arch, Program: info.Program, EnvNames: info.EnvNames,
		Files: info.Files, Started: started.UTC().Format(time.RFC3339Nano),
		Duration: elapsed.Milliseconds(), Exit: 0, Host: host, Again: opts.Again,
	}
	if err := writeRecord(dir, record); err != nil {
		fmt.Fprintf(opts.Stderr, "soho once: could not record the pass (%s)\n", sanitize(err.Error()))
	}
	return 0
}

// notRepo runs the command without recording: outside a repository (or in
// a bare one) there is no content to key on.
func notRepo(opts Options, cwd, why string) int {
	if opts.Check {
		if opts.JSON {
			return checkJSON(opts, false, "no record for this content: "+why, "")
		}
		fmt.Fprintf(opts.Stdout, "soho once: no record for this content: %s\n", why)
		return 1
	}
	fmt.Fprintf(opts.Stderr, "soho once: %s; nothing is recorded\n", why)
	return runPayload(opts.Argv, cwd, opts.Env.List(), opts.Stdout, opts.Stderr)
}

func checkRecord(opts Options, info *KeyInfo, maxAge time.Duration, at time.Time) int {
	dir, err := defaultRecordDir(opts.Env)
	if err != nil {
		return checkAnswer(opts, info.Key, "cannot verify this content: "+sanitize(err.Error()))
	}
	rec, reason, doubtErr := readRecord(dir, info.Key, maxAge, at, false)
	if doubtErr != nil {
		return checkAnswer(opts, info.Key, "cannot verify this content: "+sanitize(doubtErr.Error()))
	}
	if rec == nil {
		return checkAnswer(opts, info.Key, reason)
	}
	if opts.JSON {
		return checkJSON(opts, true, "already passed", info.Key)
	}
	fmt.Fprintf(opts.Stdout, "%s\n", alreadyPassedLine(rec))
	return 0
}

func checkAnswer(opts Options, key, reason string) int {
	if opts.JSON {
		return checkJSON(opts, false, reason, key)
	}
	fmt.Fprintf(opts.Stdout, "soho once: %s\n", reason)
	return 1
}

func checkJSON(opts Options, passed bool, reason, key string) int {
	data, err := json.Marshal(struct {
		Schema int    `json:"schema"`
		Passed bool   `json:"passed"`
		Reason string `json:"reason"`
		Key    string `json:"key"`
	}{Schema: Schema, Passed: passed, Reason: reason, Key: key})
	if err != nil {
		return 1
	}
	fmt.Fprintln(opts.Stdout, string(data))
	if passed {
		return 0
	}
	return 1
}

func alreadyPassedLine(rec *Record) string {
	when := rec.Started
	if parsed, err := time.Parse(time.RFC3339Nano, rec.Started); err == nil {
		when = parsed.Local().Format("15:04")
	}
	worktree := filepath.Base(rec.Worktree)
	return fmt.Sprintf("soho once: already passed on this content at %s (%s, worktree %s); not run. Number of tests not known. Run again with --again <reason>.",
		when, formatDuration(rec.Duration), worktree)
}

func formatDuration(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
}

// sanitize keeps a reason on one line and bounded, for stderr/stdout.
func sanitize(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(strings.TrimSpace(s))
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

// --- repository discovery and tree ---

type repoInfo struct {
	top    string
	common string
	commit string
	bare   bool
}

type gitRunner struct {
	env   platform.Env
	cwd   string
	extra map[string]string
}

func (g *gitRunner) run(args ...string) (string, error) {
	clean := gitenv.Scrub(map[string]string(g.env))
	for k, v := range g.extra {
		clean[k] = v
	}
	// No Git call of `soho once` may write in the repository (D4):
	// optional locks are what refresh the index's stat cache.
	clean["GIT_OPTIONAL_LOCKS"] = "0"
	keys := make([]string, 0, len(clean))
	for k := range clean {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	envList := make([]string, 0, len(keys))
	for _, k := range keys {
		envList = append(envList, k+"="+clean[k])
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = g.cwd
	cmd.Env = envList
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			msg = strings.TrimSpace(string(exitErr.Stderr))
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return string(out), nil
}

func discoverRepo(env platform.Env, cwd string) (repoInfo, bool, error) {
	r := &gitRunner{env: env, cwd: cwd}
	top, err := r.run("rev-parse", "--show-toplevel")
	if err != nil {
		return repoInfo{}, false, nil
	}
	info := repoInfo{top: strings.TrimSpace(top)}
	if info.top == "" {
		return repoInfo{}, false, nil
	}
	if resolved, err := filepath.EvalSymlinks(info.top); err == nil {
		info.top = resolved
	}
	bare, err := r.run("rev-parse", "--is-bare-repository")
	if err != nil {
		return repoInfo{}, false, err
	}
	info.bare = strings.TrimSpace(bare) == "true"
	if info.bare {
		return info, true, nil
	}
	common, err := r.run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return repoInfo{}, false, err
	}
	info.common = strings.TrimSpace(common)
	if head, err := r.run("rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		info.commit = strings.TrimSpace(head)
	}
	return info, true, nil
}

func projectOf(info repoInfo) string {
	if filepath.Base(info.common) == ".git" {
		return filepath.Dir(info.common)
	}
	return info.top
}

func computeKey(opts Options, repo repoInfo, cwd string, createSalt bool) (*KeyInfo, error) {
	argv := stripNice(opts.Argv)
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty command after stripping nice")
	}
	program, programAbs, err := resolveProgram(argv[0], cwd, repo.top, opts.Env)
	if err != nil {
		return nil, err
	}
	tree, err := hashContent(opts.Env, repo)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Rel(repo.top, cwd)
	if err != nil {
		return nil, err
	}
	relDir := filepath.ToSlash(dir)
	if relDir == "." {
		relDir = "."
	}
	osVersion, err := osVersion()
	if err != nil {
		return nil, err
	}
	names, err := parseEnvNames(opts.EnvNames)
	if err != nil {
		return nil, err
	}
	envNames := []string{"PATH"}
	seen := map[string]bool{"PATH": true}
	for _, name := range names {
		if !seen[name] {
			seen[name] = true
			envNames = append(envNames, name)
		}
	}
	declared, err := parseDeclaredFiles(opts.Files)
	if err != nil {
		return nil, err
	}
	var files []FileHash
	for _, rel := range declared {
		hashes, err := hashDeclaredFile(repo.top, rel)
		if err != nil {
			return nil, err
		}
		files = append(files, hashes...)
	}
	if files == nil {
		files = []FileHash{}
	}
	dirPath, err := defaultRecordDir(opts.Env)
	if err != nil {
		return nil, err
	}
	salt, err := loadSalt(dirPath, createSalt)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	writeField := func(v string) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(len(v)))
		h.Write(b[:])
		h.Write([]byte(v))
	}
	writeField("once-key-v1")
	writeField(tree)
	writeField(relDir)
	writeField(strconv.Itoa(len(argv)))
	for _, arg := range argv {
		writeField(arg)
	}
	writeField(runtime.GOOS)
	writeField(osVersion)
	writeField(runtime.GOARCH)
	writeField(program)
	programHash, err := hashFile(programAbs)
	if err != nil {
		return nil, fmt.Errorf("program %s: %v", program, err)
	}
	writeField(programHash)
	// PATH and declared variables: hashed values only, never stored.
	writeField(strconv.Itoa(len(envNames)))
	for _, name := range envNames {
		value, present := opts.Env.Lookup(name)
		writeField(name)
		if !present {
			writeField("0")
			writeField("")
		} else {
			writeField("1")
			writeField(hex.EncodeToString(envHash(salt, name, value)))
		}
	}
	writeField(strconv.Itoa(len(files)))
	for _, f := range files {
		writeField(f.Path)
		writeField(f.SHA256)
	}
	info := &KeyInfo{
		Key: hex.EncodeToString(h.Sum(nil)), Tree: tree, Commit: repo.commit,
		Project: projectOf(repo), Worktree: repo.top, Dir: relDir, Argv: argv,
		OS: runtime.GOOS, Arch: runtime.GOARCH, Program: program, ProgramAbs: programAbs,
		EnvNames: envNames, Files: files,
	}
	return info, nil
}

func envHash(salt []byte, name, value string) []byte {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte{0})
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write([]byte(value))
	return h.Sum(nil)
}

// gitlink is one commit pointer (mode 160000) of a tree.
// hashContent hashes the files on the disk. Git only gives the list
// (`git ls-files -z --cached --others --exclude-standard`, with
// GIT_OPTIONAL_LOCKS=0 and fsmonitor off); every byte is read from
// the disk, so no clean filter runs and no index flag or line-ending
// conversion can hide a change. Submodules and nested repositories
// are hashed the same way, recursively, up to 8 levels; deeper is a
// doubt. A file that cannot be read, is special, or changes size
// while it is read is a doubt.
const contentMaxDepth = 8

// contentEntry is one hashed path of a repository.
type contentEntry struct {
	Path string
	Kind string // "file", "link", "gitlink", "nested"
	Exec string // "exec" or "plain" for files on Unix, "" otherwise
	Size int64
	Hash string
}

// hashContent returns the hex SHA-256 of the sorted, length-prefixed
// entries of the repository at repo.top.
func hashContent(env platform.Env, repo repoInfo) (string, error) {
	return hashRepoContent(env, repo.top, 0)
}

// hashRepoContent hashes one repository's files on disk.
func hashRepoContent(env platform.Env, root string, depth int) (string, error) {
	if depth > contentMaxDepth {
		return "", fmt.Errorf("nested repository at %s is deeper than %d levels", root, contentMaxDepth)
	}
	paths, gitlinks, err := listRepoPaths(env, root)
	if err != nil {
		return "", err
	}
	entries, err := hashEntries(env, root, paths, gitlinks, depth)
	if err != nil {
		return "", err
	}
	kept := entries[:0]
	for _, e := range entries {
		if e.Kind != "absent" {
			kept = append(kept, e)
		}
	}
	entries = kept
	h := sha256.New()
	writeField := func(v string) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(len(v)))
		h.Write(b[:])
		h.Write([]byte(v))
	}
	writeField(strconv.Itoa(len(entries)))
	for _, e := range entries {
		writeField(e.Path)
		writeField(e.Kind)
		writeField(e.Exec)
		writeField(strconv.FormatInt(e.Size, 10))
		writeField(e.Hash)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// listRepoPaths returns the sorted, deduplicated file list of a
// repository plus the paths of its commit pointers (mode 160000).
func listRepoPaths(env platform.Env, root string) ([]string, []string, error) {
	r := &gitRunner{env: env, cwd: root}
	out, err := r.run("-c", "core.fsmonitor=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		paths = append(paths, p)
	}
	sort.Strings(paths)
	listed, err := r.run("-c", "core.fsmonitor=false", "ls-files", "-s", "-z")
	if err != nil {
		return nil, nil, err
	}
	var gitlinks []string
	for _, entry := range strings.Split(listed, "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		if ok && strings.HasPrefix(meta, "160000 ") {
			gitlinks = append(gitlinks, path)
		}
	}
	sort.Strings(gitlinks)
	return paths, gitlinks, nil
}

func hashEntries(env platform.Env, root string, paths, gitlinks []string, depth int) ([]contentEntry, error) {
	gitlinkSet := map[string]bool{}
	for _, g := range gitlinks {
		gitlinkSet[g] = true
	}
	names := diskNames{dirs: map[string]map[string]bool{}, links: map[string]string{}}
	// At most four readers: per-file work runs in a small pool, in
	// sorted order, so the result does not depend on scheduling.
	type job struct {
		index int
		path  string
	}
	jobs := make(chan job)
	results := make([]contentEntry, len(paths))
	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup
	workers := 4
	if len(paths) < workers {
		workers = len(paths)
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				entry, err := hashPath(env, root, j.path, gitlinkSet[j.path], depth)
				if err == nil && entry.Kind != "absent" {
					entry.Path, err = names.spelling(root, j.path)
				}
				if err != nil {
					errOnce.Do(func() { firstErr = err })
					continue
				}
				results[j.index] = entry
			}
		}()
	}
	for i, p := range paths {
		jobs <- job{i, p}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return results, nil
}

// diskNames gives a path as the disk writes it. A file system that does not
// tell upper from lower case, or two forms of the same accent, opens a file by
// another spelling too, and Git goes on listing the one it knew. A folder of
// the path that is a link shows its target: Git hides it when it is ignored.
type diskNames struct {
	mu    sync.Mutex
	dirs  map[string]map[string]bool
	links map[string]string
}

func (d *diskNames) spelling(root, listed string) (string, error) {
	path, folder := strings.CutSuffix(listed, "/")
	parts := strings.Split(path, "/")
	dir := root
	for i, part := range parts {
		name, err := d.entry(dir, part)
		if err != nil {
			return "", fmt.Errorf("content %s: %v", listed, err)
		}
		dir = filepath.Join(dir, name)
		if i < len(parts)-1 {
			target, err := d.link(dir)
			if err != nil {
				return "", fmt.Errorf("content %s: %v", listed, err)
			}
			if target != "" {
				name += "\x00link\x00" + target
			}
		}
		parts[i] = name
	}
	if folder {
		parts = append(parts, "")
	}
	return strings.Join(parts, "/"), nil
}

// link gives the target of dir, or "" when dir is no link.
func (d *diskNames) link(dir string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	target, ok := d.links[dir]
	if !ok {
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err = os.Readlink(dir); err != nil {
				return "", err
			}
		}
		d.links[dir] = target
	}
	return target, nil
}

func (d *diskNames) entry(dir, name string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	names, ok := d.dirs[dir]
	if !ok {
		list, err := os.ReadDir(dir)
		if err != nil {
			return "", err
		}
		names = make(map[string]bool, len(list))
		for _, e := range list {
			names[e.Name()] = true
		}
		d.dirs[dir] = names
	}
	if names[name] {
		return name, nil
	}
	want, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	found := ""
	for n := range names {
		if info, err := os.Lstat(filepath.Join(dir, n)); err == nil && os.SameFile(want, info) {
			if found != "" {
				return "", fmt.Errorf("two names on the disk for %s", name)
			}
			found = n
		}
	}
	if found == "" {
		return "", fmt.Errorf("no name on the disk for %s", name)
	}
	return found, nil
}

func hashPath(env platform.Env, root, rel string, isGitlink bool, depth int) (contentEntry, error) {
	trimmed := strings.TrimSuffix(rel, "/")
	full := filepath.Join(root, filepath.FromSlash(trimmed))
	if isGitlink || strings.HasSuffix(rel, "/") {
		return hashNested(env, root, trimmed, rel, depth)
	}
	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		// A path of the list that is not on the disk gives nothing:
		// signal it with a sentinel Kind and drop it in the caller.
		return contentEntry{Kind: "absent"}, nil
	}
	if err != nil {
		return contentEntry{}, fmt.Errorf("content %s: %v", rel, err)
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(full)
		if err != nil {
			return contentEntry{}, fmt.Errorf("content %s: %v", rel, err)
		}
		sum := sha256.Sum256([]byte(target))
		return contentEntry{Path: rel, Kind: "link", Size: int64(len(target)), Hash: hex.EncodeToString(sum[:])}, nil
	case info.IsDir():
		return contentEntry{}, fmt.Errorf("content %s: a folder in the place of a file", rel)
	case !info.Mode().IsRegular():
		return contentEntry{}, fmt.Errorf("content %s: special file", rel)
	default:
		execBit := ""
		if runtime.GOOS != "windows" {
			if info.Mode().Perm()&0o111 != 0 {
				execBit = "exec"
			} else {
				execBit = "plain"
			}
		}
		hash, size, err := hashDiskFile(full)
		if err != nil {
			return contentEntry{}, fmt.Errorf("content %s: %v", rel, err)
		}
		return contentEntry{Path: rel, Kind: "file", Exec: execBit, Size: size, Hash: hash}, nil
	}
}

// hashDiskFile streams a file's bytes into SHA-256 and returns its
// size; a size change while reading is a doubt.
func hashDiskFile(path string) (string, int64, error) {
	before, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	if after.Size() != before.Size() {
		return "", 0, fmt.Errorf("file changed size while reading")
	}
	return hex.EncodeToString(h.Sum(nil)), before.Size(), nil
}

// hashNested hashes a submodule or nested repository under a path:
// a repository of its own is hashed with hashRepoContent, any other
// folder is read file by file.
func hashNested(env platform.Env, root, rel, listed string, depth int) (contentEntry, error) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	if depth+1 > contentMaxDepth {
		return contentEntry{}, fmt.Errorf("nested repository at %s is deeper than %d levels", rel, contentMaxDepth)
	}
	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		return contentEntry{Kind: "absent"}, nil
	}
	if err != nil {
		return contentEntry{}, fmt.Errorf("nested %s: %v", rel, err)
	}
	if !info.IsDir() {
		return contentEntry{}, fmt.Errorf("nested %s is not a directory", rel)
	}
	if _, err := os.Lstat(filepath.Join(full, ".git")); err == nil {
		hash, err := hashRepoContent(env, full, depth+1)
		if err != nil {
			return contentEntry{}, err
		}
		kind := "nested"
		if listed == rel {
			kind = "gitlink"
		}
		return contentEntry{Path: listed, Kind: kind, Hash: hash}, nil
	}
	// Not a repository of its own: read file by file.
	var files []string
	err = filepath.WalkDir(full, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		relPath, err := filepath.Rel(full, p)
		if err != nil {
			return err
		}
		files = append(files, relPath)
		return nil
	})
	if err != nil {
		return contentEntry{}, err
	}
	sort.Strings(files)
	h := sha256.New()
	writeField := func(v string) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(len(v)))
		h.Write(b[:])
		h.Write([]byte(v))
	}
	writeField(strconv.Itoa(len(files)))
	for _, relPath := range files {
		entry, err := hashPath(env, full, filepath.ToSlash(relPath), false, depth)
		if err != nil {
			return contentEntry{}, err
		}
		if entry.Kind == "absent" {
			continue
		}
		writeField(entry.Path)
		writeField(entry.Kind)
		writeField(entry.Exec)
		writeField(strconv.FormatInt(entry.Size, 10))
		writeField(entry.Hash)
	}
	return contentEntry{Path: listed, Kind: "nested", Hash: hex.EncodeToString(h.Sum(nil))}, nil
}

func stripNice(argv []string) []string {
	if len(argv) == 0 || filepath.Base(argv[0]) != "nice" {
		return argv
	}
	idx := 1
	if idx < len(argv) && argv[idx] == "-n" && idx+1 < len(argv) && isDigits(argv[idx+1]) {
		idx += 2
	} else if idx < len(argv) && strings.HasPrefix(argv[idx], "-n") && len(argv[idx]) > 2 && isDigits(argv[idx][2:]) {
		idx++
	}
	if idx >= len(argv) {
		return argv
	}
	return argv[idx:]
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func parseEnvNames(raw string) ([]string, error) {
	var names []string
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if !envNameRE.MatchString(name) {
			return nil, fmt.Errorf("invalid once.env name %q", name)
		}
		names = append(names, name)
	}
	return names, nil
}

func parseDeclaredFiles(raw string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("invalid once.files path %q", p)
		}
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("invalid once.files path %q", p)
		}
		for _, segment := range strings.Split(clean, "/") {
			if segment == ".." {
				return nil, fmt.Errorf("invalid once.files path %q", p)
			}
		}
		out = append(out, clean)
	}
	return out, nil
}

func hashDeclaredFile(top, rel string) ([]FileHash, error) {
	full := filepath.Join(top, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		return nil, fmt.Errorf("once.files %s: %v", rel, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("once.files %s: symbolic link", rel)
	}
	if info.IsDir() {
		var out []FileHash
		err := filepath.WalkDir(full, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("once.files %s: symbolic link", path)
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("once.files %s: not a regular file", path)
			}
			sum, err := hashFile(path)
			if err != nil {
				return err
			}
			relPath, err := filepath.Rel(full, path)
			if err != nil {
				return err
			}
			out = append(out, FileHash{Path: rel + "/" + filepath.ToSlash(relPath), SHA256: sum})
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
		return out, nil
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("once.files %s: not a regular file", rel)
	}
	sum, err := hashFile(full)
	if err != nil {
		return nil, err
	}
	return []FileHash{{Path: rel, SHA256: sum}}, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resolveProgram returns the key form of the program (D5): a resolved
// path inside the repository is keyed by its relative path, marked
// "rel:", so the same program passes in another worktree; a program
// outside the repository keeps its full path. The resolved absolute
// path is returned second, for hashing.
func resolveProgram(name, cwd, repoTop string, env platform.Env) (string, string, error) {
	candidate, err := findProgram(name, cwd, env, platform.Current())
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(candidate)
	if err != nil {
		return "", "", fmt.Errorf("program %s: %v", name, err)
	}
	if info.IsDir() {
		return "", "", fmt.Errorf("program %s: is a directory", name)
	}
	if !isExecutable(info) {
		return "", "", fmt.Errorf("program %s: not executable", name)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", fmt.Errorf("program %s: %v", name, err)
	}
	if repoTop != "" {
		if rel, err := filepath.Rel(repoTop, resolved); err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
			return "rel:" + filepath.ToSlash(rel), resolved, nil
		}
	}
	return resolved, resolved, nil
}

// findProgram returns the file that starts for name: a name with a
// separator is a path under cwd, any other is looked up on the PATH of env.
// On Windows ("win32") a name without its extension finds the file with an
// extension of PATHEXT, as the start of the program does.
func findProgram(name, cwd string, env platform.Env, system string) (string, error) {
	if filepath.IsAbs(name) || strings.ContainsAny(name, `/\`) {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		if system == "win32" {
			dir := platform.Env{"PATH": filepath.Dir(path), "PATHEXT": env.Get("PATHEXT")}
			if found, ok := platform.FindExecutable(filepath.Base(path), dir, system); ok {
				return found, nil
			}
		}
		return path, nil
	}
	if system == "win32" {
		if found, ok := platform.FindExecutable(name, env, system); ok {
			return found, nil
		}
		return "", fmt.Errorf("program %s: not found on PATH", name)
	}
	pathValue, present := env.Lookup("PATH")
	if !present {
		return "", fmt.Errorf("program %s: PATH is not set", name)
	}
	for _, dir := range filepath.SplitList(pathValue) {
		if dir == "" {
			dir = cwd
		}
		trial := filepath.Join(dir, name)
		if info, err := os.Stat(trial); err == nil && !info.IsDir() && isExecutable(info) {
			return trial, nil
		}
	}
	return "", fmt.Errorf("program %s: not found on PATH", name)
}

func isExecutable(info os.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

// --- record store ---

func defaultRecordDir(env platform.Env) (string, error) {
	if runtime.GOOS == "windows" {
		if local := env.Get("LOCALAPPDATA"); local != "" && filepath.IsAbs(local) {
			return filepath.Join(local, "soho", "once"), nil
		}
		if home := env.Get("USERPROFILE"); home != "" && filepath.IsAbs(home) {
			return filepath.Join(home, ".local", "state", "soho", "once"), nil
		}
		return "", fmt.Errorf("cannot resolve the once record directory: set an absolute LOCALAPPDATA or USERPROFILE")
	}
	if xdg := env.Get("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "soho", "once"), nil
	}
	if home := env.Get("HOME"); home != "" && filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state", "soho", "once"), nil
	}
	return "", fmt.Errorf("cannot resolve the once record directory: set an absolute XDG_STATE_HOME or HOME")
}

func checkDir(info os.FileInfo, what string) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: refusing symbolic link", what)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: not a directory", what)
	}
	if !ownedByCurrentUser(info) {
		return fmt.Errorf("%s: belongs to another user", what)
	}
	return nil
}

func validateRecordDir(dir string) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return checkDir(info, "once record directory")
}

func ensureRecordDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if err := checkDir(info, "once record directory"); err != nil {
		return err
	}
	// A link planted at an intermediate level (e.g. $XDG/soho) must not
	// steer writes: check each existing level from the state root down.
	if parent := filepath.Dir(dir); parent != "" {
		if info, err := os.Lstat(parent); err == nil {
			if err := checkDir(info, "once record parent"); err != nil {
				return err
			}
		}
	}
	enforcePrivateDir(dir)
	return nil
}

func saltPath(dir string) string { return filepath.Join(dir, "salt") }

func loadSalt(dir string, create bool) ([]byte, error) {
	path := saltPath(dir)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if !create {
			// A read-only call (e.g. --check) before any salt exists:
			// hash with an ephemeral salt so the key is computable;
			// no record can match it, which is the safe "not passed".
			salt := make([]byte, saltBytes)
			if _, err := rand.Read(salt); err != nil {
				return nil, err
			}
			return salt, nil
		}
		if err := ensureRecordDir(dir); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			// A concurrent call created it first: read the winner.
			return readSaltFile(path)
		}
		salt := make([]byte, saltBytes)
		if _, err := rand.Read(salt); err != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return nil, err
		}
		if _, err := f.Write(salt); err != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		return salt, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("once salt: refusing non-regular file")
	}
	if !ownedByCurrentUser(info) {
		return nil, fmt.Errorf("once salt: belongs to another user")
	}
	return readSaltFile(path)
}

func readSaltFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < saltMinBytes {
		return nil, fmt.Errorf("once salt: too short")
	}
	return data, nil
}

// readRecord reads one record. An expired record is removed only when
// removeExpired is set: --check writes nothing (D3), only a run removes.
func readRecord(dir, key string, maxAge time.Duration, at time.Time, removeExpired bool) (*Record, string, error) {
	if err := validateRecordDir(dir); err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, key+".json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, "no record for this content", nil
	}
	if err != nil {
		return nil, "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("once record %s: refusing non-regular file", key)
	}
	if !ownedByCurrentUser(info) {
		return nil, "", fmt.Errorf("once record %s: belongs to another user", key)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, recordLimit+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > recordLimit {
		return nil, "", fmt.Errorf("once record %s: too large", key)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, "", fmt.Errorf("once record %s: invalid JSON", key)
	}
	if rec.Schema != Schema || rec.Key != key || rec.Exit != 0 || rec.Started == "" {
		return nil, "", fmt.Errorf("once record %s: identity does not match", key)
	}
	started, err := time.Parse(time.RFC3339Nano, rec.Started)
	if err != nil {
		return nil, "", fmt.Errorf("once record %s: invalid start time", key)
	}
	if at.Sub(started) > maxAge {
		if removeExpired {
			_ = os.Remove(path)
		}
		return nil, fmt.Sprintf("record is older than %d days", int(maxAge.Hours()/24)), nil
	}
	return &rec, "", nil
}

// removeRecord deletes one record file; a missing file is not an error.
func removeRecord(dir, key string) error {
	err := os.Remove(filepath.Join(dir, key+".json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func writeRecord(dir string, rec Record) error {
	if err := ensureRecordDir(dir); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join(dir, rec.Key+".json")
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
