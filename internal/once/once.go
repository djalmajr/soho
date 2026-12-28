// Package once implements `soho once`: it runs a command only when it has
// not already passed on this exact content. The content key is a SHA-256
// over a versioned, length-prefixed encoding of the working tree (from a
// temporary Git index and object folder), the call's folder and argument
// list, the operating system, the resolved program, PATH and the
// declared environment variables (hashed with a local salt; values are
// never stored or printed) and the declared files. A pass is recorded
// as one flat JSON file per key beside the queue state, and only after
// the key is recomputed and found unchanged. Any doubt about the key or
// the record means "not passed": the command runs.
package once

import (
	"bytes"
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
	"time"

	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
)

// DefaultMaxAgeDays is the record age limit when once_max_age_days is unset.
const DefaultMaxAgeDays = 14

// Schema is the record format version.
const Schema = 1

const recordLimit = 1 << 20
const saltMinBytes = 16
const saltBytes = 32

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var hexRE = regexp.MustCompile(`^[a-f0-9]{40}$|^[a-f0-9]{64}$`)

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
	info, err := computeKey(opts, repo, absCwd, !opts.Check && opts.AllowWrite)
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
	again, err2 := computeKey(opts, repo, absCwd, true)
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
	top     string
	common  string
	objects string
	commit  string
	bare    bool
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
	// Objects live under the common directory (linked worktrees keep
	// their own .git/worktrees/<name> git dir, but share objects).
	info.objects = filepath.Join(info.common, "objects")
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
	if err := checkAttributes(opts.Env, repo); err != nil {
		return nil, err
	}
	tree, modeHash, gitlinks, err := computeTree(opts.Env, repo)
	if err != nil {
		return nil, err
	}
	if err := checkNested(opts.Env, repo, gitlinks); err != nil {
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
	writeField(modeHash)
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
type gitlink struct {
	Path   string // slash path relative to the repository top
	Commit string
}

// computeTree freezes the working tree in a temporary index and object
// folder and returns its write-tree identity, a fingerprint of the
// executable bits on disk (so a mode change counts even when
// core.fileMode=false hides it from Git), and the commit pointers of
// the frozen tree. The repository gains no object, ref or index change.
func computeTree(env platform.Env, repo repoInfo) (string, string, []gitlink, error) {
	tmp, err := os.MkdirTemp("", "soho-once-")
	if err != nil {
		return "", "", nil, err
	}
	defer os.RemoveAll(tmp)
	objects := filepath.Join(tmp, "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		return "", "", nil, err
	}
	r := &gitRunner{
		env: env, cwd: repo.top,
		extra: map[string]string{
			"GIT_INDEX_FILE":                   filepath.Join(tmp, "index"),
			"GIT_OBJECT_DIRECTORY":             objects,
			"GIT_ALTERNATE_OBJECT_DIRECTORIES": repo.objects,
		},
	}
	if repo.commit != "" {
		if _, err := r.run("read-tree", "HEAD"); err != nil {
			return "", "", nil, err
		}
	} else {
		if _, err := r.run("read-tree", "--empty"); err != nil {
			return "", "", nil, err
		}
	}
	// assume-unchanged / skip-worktree entries hide disk changes from
	// `add -A`: clear those flags in the temporary index only, so the
	// frozen tree follows the disk (D2.1).
	if listed, err := r.run("ls-files", "-v", "-z"); err == nil {
		var flagged []string
		for _, entry := range strings.Split(listed, "\x00") {
			if len(entry) < 3 {
				continue
			}
			flag := entry[0]
			if flag == 'S' || (flag >= 'a' && flag <= 'z') {
				flagged = append(flagged, entry[2:])
			}
		}
		if len(flagged) > 0 {
			args := append([]string{"update-index", "--no-assume-unchanged", "--no-skip-worktree", "--"}, flagged...)
			if _, err := r.run(args...); err != nil {
				return "", "", nil, err
			}
		}
	} else {
		return "", "", nil, err
	}
	if _, err := r.run("add", "-A"); err != nil {
		return "", "", nil, err
	}
	listed, err := r.run("ls-files", "-s", "-z")
	if err != nil {
		return "", "", nil, err
	}
	var gitlinks []gitlink
	var modeLines []string
	for _, entry := range strings.Split(listed, "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "160000" {
			gitlinks = append(gitlinks, gitlink{Path: path, Commit: fields[1]})
			continue
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(filepath.Join(repo.top, filepath.FromSlash(path)))
			if err != nil {
				return "", "", nil, fmt.Errorf("tracked file %s: %v", path, err)
			}
			bit := "plain"
			if info.Mode().Perm()&0o111 != 0 {
				bit = "exec"
			}
			modeLines = append(modeLines, path+":"+bit)
		}
	}
	modeHash := ""
	if len(modeLines) > 0 {
		sum := sha256.Sum256([]byte(strings.Join(modeLines, "\n")))
		modeHash = hex.EncodeToString(sum[:])
	}
	tree, err := r.run("write-tree")
	if err != nil {
		return "", "", nil, err
	}
	tree = strings.TrimSpace(tree)
	if !hexRE.MatchString(tree) {
		return "", "", nil, fmt.Errorf("invalid tree identity %q", tree)
	}
	return tree, modeHash, gitlinks, nil
}

// checkAttributes doubts the content when a file that changed on disk
// carries a text conversion or a clean filter (D2.3): the frozen tree
// then does not show the change, so the content is unknown rather
// than keyed. Only changed files are read (via `git check-attr`);
// an untouched repository with attributes still keys normally.
func checkAttributes(env platform.Env, repo repoInfo) error {
	r := &gitRunner{env: env, cwd: repo.top}
	status, err := r.run("status", "--porcelain", "-z", "--untracked-files=normal", "--ignored=no")
	if err != nil {
		return err
	}
	var changed []string
	for _, entry := range strings.Split(status, "\x00") {
		if len(entry) <= 3 {
			continue
		}
		changed = append(changed, entry[3:])
	}
	if len(changed) == 0 {
		return nil
	}
	cmd := exec.Command("git", "check-attr", "--stdin", "-z", "text", "filter")
	cmd.Dir = repo.top
	clean := gitenv.Scrub(map[string]string(env))
	clean["GIT_OPTIONAL_LOCKS"] = "0"
	cmd.Env = envListOf(clean)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	var input bytes.Buffer
	for _, p := range changed {
		input.WriteString(p)
		input.WriteByte(0)
	}
	_, _ = in.Write(input.Bytes())
	_ = in.Close()
	data, readErr := io.ReadAll(out)
	waitErr := cmd.Wait()
	if readErr != nil || waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		return fmt.Errorf("git check-attr: %s", msg)
	}
	// -z output is one path, attr, value triple per (file, attribute).
	tokens := strings.Split(string(data), "\x00")
	for i := 0; i+2 < len(tokens); i += 3 {
		path, attr, value := tokens[i], tokens[i+1], tokens[i+2]
		if (attr == "text" || attr == "filter") && value != "unset" && value != "unspecified" {
			return fmt.Errorf("changed file %s uses text conversion or a clean filter", path)
		}
	}
	return nil
}

func envListOf(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// nestedChecker checks submodules and nested repositories recursively.
// A parent tree names only a commit pointer, so each nested repository
// must be clean, on the pointer's commit, and itself checked, up to
// 8 levels deep.
type nestedChecker struct {
	env     platform.Env
	visited map[string]bool
}

const nestedMaxDepth = 8

func checkNested(env platform.Env, repo repoInfo, gitlinks []gitlink) error {
	c := &nestedChecker{env: env, visited: map[string]bool{}}
	for _, link := range gitlinks {
		if err := c.checkRepo(filepath.Join(repo.top, filepath.FromSlash(link.Path)), 1, link.Commit); err != nil {
			return err
		}
	}
	// Nested repositories under untracked folders are not gitlinks:
	// walk for .git directories and check each one.
	return filepath.WalkDir(repo.top, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() || path == repo.top {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
			return nil
		}
		if err := c.checkRepo(path, 1, ""); err != nil {
			return err
		}
		return filepath.SkipDir
	})
}

func (c *nestedChecker) checkRepo(path string, depth int, pointer string) error {
	if depth > nestedMaxDepth {
		return fmt.Errorf("nested repository at %s is deeper than %d levels", path, nestedMaxDepth)
	}
	key := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		key = resolved
	}
	if c.visited[key] {
		return nil
	}
	c.visited[key] = true
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("nested repository %s: %v", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("nested repository %s is not a directory", path)
	}
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		// Not a repository of its own (an uninitialized submodule):
		// unknown only if it has files.
		hasFiles := false
		_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				hasFiles = true
			}
			return nil
		})
		if hasFiles {
			return fmt.Errorf("uninitialized submodule at %s has files", path)
		}
		return nil
	}
	r := &gitRunner{env: c.env, cwd: path}
	head, err := r.run("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("nested repository %s: %v", path, err)
	}
	if pointer != "" && strings.TrimSpace(head) != pointer {
		return fmt.Errorf("nested repository %s is on another commit than its pointer", path)
	}
	out, err := r.run("status", "--porcelain", "-z", "--untracked-files=normal", "--ignored=no")
	if err != nil {
		return fmt.Errorf("nested repository %s: %v", path, err)
	}
	// Untracked folders that are themselves repositories are not
	// dirt: they are checked recursively below.
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) <= 3 || !strings.HasPrefix(entry, "?? ") {
			if entry != "" {
				return fmt.Errorf("nested repository %s is dirty", path)
			}
			continue
		}
		full := filepath.Join(path, filepath.FromSlash(entry[3:]))
		info, err := os.Lstat(full)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("nested repository %s is dirty", path)
		}
		if _, err := os.Lstat(filepath.Join(full, ".git")); err != nil {
			return fmt.Errorf("nested repository %s is dirty", path)
		}
	}
	// Recurse into its commit pointers.
	listed, err := r.run("ls-files", "-s", "-z")
	if err != nil {
		return fmt.Errorf("nested repository %s: %v", path, err)
	}
	for _, entry := range strings.Split(listed, "\x00") {
		if entry == "" {
			continue
		}
		meta, subPath, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		fields := strings.Fields(meta)
		commit := ""
		if len(fields) >= 2 {
			commit = fields[1]
		}
		if err := c.checkRepo(filepath.Join(path, filepath.FromSlash(subPath)), depth+1, commit); err != nil {
			return err
		}
	}
	// And into nested repositories under untracked folders.
	return filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() || p == path {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(p, ".git")); err != nil {
			return nil
		}
		if err := c.checkRepo(p, depth+1, ""); err != nil {
			return err
		}
		return filepath.SkipDir
	})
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
	var candidate string
	if filepath.IsAbs(name) || strings.ContainsAny(name, `/\`) {
		candidate = name
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(cwd, candidate)
		}
	} else {
		pathValue, present := env.Lookup("PATH")
		if !present {
			return "", "", fmt.Errorf("program %s: PATH is not set", name)
		}
		found := false
		for _, dir := range filepath.SplitList(pathValue) {
			if dir == "" {
				dir = cwd
			}
			trial := filepath.Join(dir, name)
			if executableFile(trial, name) {
				candidate = trial
				found = true
				break
			}
		}
		if !found {
			return "", "", fmt.Errorf("program %s: not found on PATH", name)
		}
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

func executableFile(path, name string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		if strings.Contains(name, ".") {
			return true
		}
		exts := strings.Split(os.Getenv("PATHEXT"), ";")
		if exts == nil || len(exts) == 0 {
			exts = []string{".EXE", ".CMD", ".BAT"}
		}
		for _, ext := range exts {
			if _, err := os.Stat(path + ext); err == nil {
				return true
			}
		}
		return false
	}
	return isExecutable(info)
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
