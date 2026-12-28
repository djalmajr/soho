package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// mutationRunUsage is printed on a malformed invocation.
const mutationRunUsage = "usage: mutation-run <copy-dir> -- <command> [args...]"

// mutationRunPrivateCache is the private Go cache folder inside a copy:
// the only place mutation-run writes Go build output, and it goes away
// with the copy.
const mutationRunPrivateCache = ".soho-gocache"

// runMutationRun runs a command directly (no shell) inside a mutation copy
// with the copy's build output kept inside the copy: for Go, a two-layer
// GOCACHEPROG (private folder first, shared cache read-only); for Rust, a
// CARGO_TARGET_DIR inside the copy when unset. It keeps the command's exit
// code (128 plus the signal, 125 when it cannot start) and refuses copies
// mutation-copy did not make, with the same guard checks as
// mutation-guard.
func runMutationRun(args []string, env platform.Env) int {
	cwd, err := os.Getwd()
	if err != nil {
		return mutationRunUsageError()
	}
	if len(args) < 3 || args[1] != "--" {
		return mutationRunUsageError()
	}
	copyRaw, argv := args[0], args[2:]
	copyPath, ok := resolveCopyDir(copyRaw, cwd)
	if !ok {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: refusing '%s': not a directory\n", copyRaw)
		return 2
	}
	source, ok := mutationCopySourceFromMarker(copyPath)
	if !ok {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: refusing '%s': not a mutation copy (no .soho-origin marker)\n", copyRaw)
		return 2
	}
	if failed := printMutationGuardReport(copyPath, source, env); failed {
		return 1
	}
	runDir := mutationRunDir(cwd, copyPath)
	childEnv := env.Clone()
	if line, refused := mutationRunGoEnv(copyPath, runDir, childEnv, env); refused {
		return 2
	} else if line != "" {
		_, _ = fmt.Fprintln(platform.Stderr, line)
	}
	mutationRunRustEnv(copyPath, childEnv)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = runDir
	cmd.Env = childEnv.List()
	cmd.Stdin = os.Stdin
	cmd.Stdout = platform.Stdout
	cmd.Stderr = platform.Stderr
	foreground := mutationRunPrepare(cmd)
	// Before the start, so that no signal ends mutation-run alone and leaves
	// the child behind.
	signals := make(chan os.Signal, 4)
	if runtime.GOOS != "windows" {
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(signals)
	}
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: cannot start '%s': %v\n", argv[0], err)
		return 125
	}
	err = mutationRunWait(cmd, signals, foreground)
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 125
	}
	if runtime.GOOS != "windows" {
		if ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
	}
	if code := exitErr.ProcessState.ExitCode(); code >= 0 {
		return code
	}
	return 125
}

// mutationRunWait waits for the child and forwards INT, TERM and HUP to its
// group (or to the child alone in the foreground group) while it runs: a child
// that ignores a signal keeps running until it ends, and a second signal is
// forwarded too. In the foreground the terminal gives INT to the child by
// itself, so it is not sent twice. Nothing is sent after the child ended: its
// number may be of another process by then. On Windows no signal arrives here.
func mutationRunWait(cmd *exec.Cmd, signals <-chan os.Signal, foreground bool) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return err
		case s := <-signals:
			if !foreground || s != syscall.SIGINT {
				mutationRunForward(cmd.Process.Pid, s, foreground)
			}
		}
	}
}

func mutationRunUsageError() int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", mutationRunUsage)
	return 2
}

func resolveCopyDir(raw, cwd string) (string, bool) {
	abs, err := filepath.Abs(resolveRelative(cwd, raw))
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return abs, true
}

// mutationCopySourceFromMarker returns the marker's source for a copy:
// the marker beside the copy, or beside an ancestor up to three levels
// up (the sibling --link layout places it at the automatic root).
func mutationCopySourceFromMarker(copyPath string) (string, bool) {
	dir := copyPath
	for depth := 0; depth <= 3; depth++ {
		if marker, ok := core.ReadCopyOriginMarkerFull(originMarkerPath(dir)); ok && marker.Source != "" {
			return marker.Source, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
	return "", false
}

// printMutationGuardReport runs the guard's checks. On a refusal it
// prints the same failing lines as mutation-guard (stdout, exit 1 via the
// caller) and returns true; on success it prints nothing, so the command
// run through mutation-run prints only its own output.
func printMutationGuardReport(copyPath, sourcePath string, env platform.Env) bool {
	if resolved, err := filepath.EvalSymlinks(sourcePath); err == nil {
		sourcePath = resolved
	}
	report := mutationGuardChecks(copyPath, sourcePath, env, nil)
	if !report.failed() {
		return false
	}
	for _, line := range report.failingLines() {
		_, _ = fmt.Fprintln(platform.Stdout, line)
	}
	return true
}

// mutationRunDir keeps the caller's relative folder when it is already
// inside the copy, and uses the copy root otherwise.
func mutationRunDir(cwd, copyPath string) string {
	cwdAbs, err := filepath.Abs(cwd)
	if err != nil {
		return copyPath
	}
	if resolved, err := filepath.EvalSymlinks(cwdAbs); err == nil {
		cwdAbs = resolved
	}
	if !inside(copyPath, cwdAbs) {
		return copyPath
	}
	rel, err := filepath.Rel(copyPath, cwdAbs)
	if err != nil || rel == "." {
		return copyPath
	}
	return filepath.Join(copyPath, rel)
}

func isRegularFilePath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// findGoModule reports whether the copy holds a Go module (go.mod or
// go.work) at the root or up to four folders deep, skipping node_modules,
// vendor, target and dot folders, and stopping after 5000 folders. It is
// the one detector of the lines that mutation-run and mutation-guard print;
// the cache layers do not depend on it.
func findGoModule(copyPath string) bool {
	visited := 0
	found := false
	_ = filepath.WalkDir(copyPath, func(path string, d os.DirEntry, err error) error {
		if err != nil || found {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		visited++
		if visited > 5000 {
			found = false
			return filepath.SkipAll
		}
		rel, relErr := filepath.Rel(copyPath, path)
		if relErr != nil {
			return nil
		}
		depth := 0
		if rel != "." {
			depth = len(strings.Split(filepath.ToSlash(rel), "/"))
		}
		if depth > 4 {
			return filepath.SkipDir
		}
		if depth > 0 {
			name := d.Name()
			if name == "node_modules" || name == "vendor" || name == "target" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
		}
		if isRegularFilePath(filepath.Join(path, "go.mod")) || isRegularFilePath(filepath.Join(path, "go.work")) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// goCacheInsideCopy reports whether a GOCACHE value in force resolves
// inside the copy.
func goCacheInsideCopy(value, copyPath string) bool {
	if value == "" || value == "off" {
		return false
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(copyPath, value)
	}
	if resolved, err := canonicalPath(value); err == nil {
		return inside(copyPath, resolved)
	}
	return inside(copyPath, filepath.Clean(value))
}

// mutationRunGoEnv sets the two cache layers in childEnv whenever go is on
// PATH, wherever the module is: a script of the copy can call go too. The go
// env probe runs in the folder of the command (runDir). It returns the line
// for stderr when the environment stays as it was and the copy has a Go
// module, and "" in the other cases. The private folder is made by the cache
// program or by Go, never here.
func mutationRunGoEnv(copyPath, runDir string, childEnv, env platform.Env) (string, bool) {
	say := func(line string) string {
		if !findGoModule(copyPath) {
			return ""
		}
		return "mutation-run: " + line
	}
	keepsShared := func(reason string) string {
		return say("keeping the shared Go build cache (it will grow): " + reason)
	}
	goBin, found := platform.FindExecutable("go", env, platform.Current())
	if !found {
		return "", false
	}
	probe := exec.Command(goBin, "env", "-json", "GOVERSION", "GOCACHE", "GOCACHEPROG")
	probe.Dir = runDir
	probe.Env = env.List()
	out, err := probe.Output()
	if err != nil {
		return keepsShared("go env failed"), false
	}
	var info struct {
		GoVersion   string `json:"GOVERSION"`
		GoCache     string `json:"GOCACHE"`
		GoCacheProg string `json:"GOCACHEPROG"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return keepsShared("go env returned unreadable output"), false
	}
	if !goVersionAtLeast(info.GoVersion, 1, 24) {
		return keepsShared(fmt.Sprintf("Go %s is older than 1.24", strings.TrimPrefix(info.GoVersion, "go"))), false
	}
	if info.GoCache == "off" {
		return keepsShared("GOCACHE=off"), false
	}
	if info.GoCache == "" {
		return keepsShared("go env returned no GOCACHE"), false
	}
	if goCacheInsideCopy(info.GoCache, copyPath) {
		// Already inside the copy (for example a nested mutation-run):
		// nothing to change and nothing to say.
		return "", false
	}
	if info.GoCacheProg != "" {
		return say("keeping your GOCACHEPROG; the build output goes where it writes"), false
	}
	shared := info.GoCache
	if !filepath.IsAbs(shared) {
		shared = filepath.Join(copyPath, shared)
	}
	if resolved, err := filepath.EvalSymlinks(shared); err == nil {
		shared = resolved
	}
	private := filepath.Join(copyPath, mutationRunPrivateCache)
	if refusal := privateCacheRefusal(private, copyPath); refusal != "" {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: refusing '%s': %s\n", copyPath, refusal)
		return "", true
	}
	self, err := os.Executable()
	if err != nil {
		return keepsShared("cannot locate the running soho binary"), false
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	prog, ok := quotedJoin([]string{self, "gocacheprog", "--private", private, "--shared", shared})
	if !ok {
		return keepsShared("the soho path cannot be quoted for GOCACHEPROG"), false
	}
	childEnv["GOCACHE"] = private
	childEnv["GOCACHEPROG"] = prog
	return "", false
}

// privateCacheRefusal returns "" when the private cache folder may be
// used, and a reason when it must not: an existing folder that is a
// link, is not a directory, or resolves outside the copy.
func privateCacheRefusal(private, copyPath string) string {
	info, err := os.Lstat(private)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		return "private Go cache folder cannot be inspected: " + err.Error()
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "private Go cache folder is a link"
	}
	if !info.IsDir() {
		return "private Go cache folder is not a directory"
	}
	if resolved, err := filepath.EvalSymlinks(private); err == nil && !inside(copyPath, resolved) {
		return "private Go cache folder resolves outside the copy"
	}
	return ""
}

// mutationRunRustEnv gives a Rust copy its own target folder when the
// variable is not set; a set value is left for the guard to refuse.
func mutationRunRustEnv(copyPath string, childEnv platform.Env) {
	if !isRegularFilePath(filepath.Join(copyPath, "Cargo.toml")) {
		return
	}
	if value, ok := childEnv.Lookup("CARGO_TARGET_DIR"); ok && value != "" {
		return
	}
	childEnv["CARGO_TARGET_DIR"] = filepath.Join(copyPath, "target")
}

// quotedJoin mirrors cmd/internal/quoted.Join: quote only when needed,
// single quotes preferred, double when the argument has a single quote.
// It reports false when an argument contains both quote kinds.
func quotedJoin(args []string) (string, bool) {
	var buf strings.Builder
	for i, arg := range args {
		if i > 0 {
			buf.WriteByte(' ')
		}
		needsQuote, hasSingle, hasDouble := false, strings.Contains(arg, "'"), strings.Contains(arg, `"`)
		for _, r := range arg {
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
				needsQuote = true
			}
		}
		switch {
		case !needsQuote && !hasSingle && !hasDouble:
			buf.WriteString(arg)
		case !hasSingle:
			buf.WriteByte('\'')
			buf.WriteString(arg)
			buf.WriteByte('\'')
		case !hasDouble:
			buf.WriteByte('"')
			buf.WriteString(arg)
			buf.WriteByte('"')
		default:
			return "", false
		}
	}
	return buf.String(), true
}

// goVersionAtLeast parses "go1.24" / "devel go1.25-..." style strings.
func goVersionAtLeast(version string, major, minor int) bool {
	version = strings.TrimSpace(version)
	if idx := strings.Index(version, "go"); idx >= 0 {
		version = version[idx+2:]
	}
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj != major {
		return maj > major
	}
	minorTok := parts[1]
	for i, r := range minorTok {
		if r < '0' || r > '9' {
			minorTok = minorTok[:i]
			break
		}
	}
	m, err := strconv.Atoi(minorTok)
	if err != nil {
		return false
	}
	return m >= minor
}
