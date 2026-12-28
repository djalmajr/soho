package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	if reason, refused := mutationRunGoEnv(copyPath, childEnv, env); refused {
		return 2
	} else if reason != "" {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: keeping the shared Go build cache (it will grow): %s\n", reason)
	}
	mutationRunRustEnv(copyPath, childEnv)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = runDir
	cmd.Env = childEnv.List()
	cmd.Stdin = os.Stdin
	cmd.Stdout = platform.Stdout
	cmd.Stderr = platform.Stderr
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: cannot start '%s': %v\n", argv[0], err)
		return 125
	}
	err = cmd.Wait()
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

// mutationRunGoEnv applies the two-layer Go cache to childEnv when the
// copy is a Go project and go is on PATH. It returns "" when the layers
// were set (or the copy is not a Go project), and a reason when the
// environment was left unchanged because the two layers do not apply.
func mutationRunGoEnv(copyPath string, childEnv, env platform.Env) (string, bool) {
	if !isRegularFilePath(filepath.Join(copyPath, "go.mod")) && !isRegularFilePath(filepath.Join(copyPath, "go.work")) {
		return "", false
	}
	goBin, found := platform.FindExecutable("go", env, platform.Current())
	if !found {
		return "", false
	}
	probe := exec.Command(goBin, "env", "-json", "GOVERSION", "GOCACHE", "GOCACHEPROG")
	probe.Dir = copyPath
	probe.Env = env.List()
	out, err := probe.Output()
	if err != nil {
		return "go env failed", false
	}
	var info struct {
		GoVersion   string `json:"GOVERSION"`
		GoCache     string `json:"GOCACHE"`
		GoCacheProg string `json:"GOCACHEPROG"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return "go env returned unreadable output", false
	}
	if !goVersionAtLeast(info.GoVersion, 1, 24) {
		return fmt.Sprintf("Go %s is older than 1.24", strings.TrimPrefix(info.GoVersion, "go")), false
	}
	if info.GoCache == "off" {
		return "GOCACHE=off", false
	}
	if info.GoCache == "" {
		return "go env returned no GOCACHE", false
	}
	if info.GoCacheProg != "" {
		return "GOCACHEPROG is already set", false
	}
	shared := info.GoCache
	if !filepath.IsAbs(shared) {
		shared = filepath.Join(copyPath, shared)
	}
	if resolved, err := filepath.EvalSymlinks(shared); err == nil {
		shared = resolved
	}
	private := filepath.Join(copyPath, mutationRunPrivateCache)
	if sameOrInsideCopy(shared, private, copyPath) {
		// A shared layer inside the copy (or equal to the private
		// folder) would write through the read-only layer: refuse
		// rather than run with a lying cache.
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-run: refusing '%s': shared Go cache %s is inside the copy\n", copyPath, shared)
		return "", true
	}
	self, err := os.Executable()
	if err != nil {
		return "cannot locate the running soho binary", false
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	prog, ok := quotedJoin([]string{self, "gocacheprog", "--private", private, "--shared", shared})
	if !ok {
		return "the soho path cannot be quoted for GOCACHEPROG", false
	}
	if err := os.MkdirAll(private, 0o755); err != nil {
		return "cannot create the private Go cache folder: " + err.Error(), false
	}
	childEnv["GOCACHE"] = private
	childEnv["GOCACHEPROG"] = prog
	return "", false
}

// sameOrInsideCopy reports whether shared is the private folder or lies
// inside the copy.
func sameOrInsideCopy(shared, private, copyPath string) bool {
	if shared == private {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(private); err == nil && shared == resolved {
		return true
	}
	return inside(copyPath, shared)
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
