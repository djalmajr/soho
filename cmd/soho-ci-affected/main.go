// Command soho-ci-affected prints the import paths of the Go packages a
// diff between two commits can affect, one per line.
//
// The workflow uses it to scope a pull request check: the packages that
// contain changed .go files (or an embedded file under them), plus every
// package in the module that imports one of them transitively, whether the
// import is production, in-package test or external test, plus any
// whole-tree package (see wholeTreePackages) whenever the diff has a
// Go-relevant change. A change
// to go.mod, go.sum or .github/workflows/** makes every package affected,
// and a diff with no Go-relevant change prints nothing (the caller then
// runs no tests and passes). Uses git and go list -json ./... as child
// processes and nothing else; no new module dependencies.
//
// A first argument of "push-decision" instead reads the push decision
// JSON (see push_decision.go) on stdin and prints "run" or
// "skip <HEAD^2>"; that path never changes the affected-packages output
// above and always exits 0 on malformed input (SOH-739).
//
// A first argument of "rest-packages" prints every package of the
// module except the internal/cli tree, one import path per line,
// sorted: the `rest` shard of the check.yml matrix runs exactly that
// list while the `cli` shard runs ./internal/cli/... (SOH-282).
//
// A first argument of "test-shard" with <package> and <i>/<n> prints a
// -run pattern for the i-th (1 to n) strided part of the package's
// sorted test names, as listed by go test -list: the scoped-slow job
// of check.yml runs each slow package in parts instead of one job
// (SOH-1044).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/gitenv"
)

// goPackage is the subset of go list -json fields the rule needs.
type goPackage struct {
	ImportPath   string   `json:"ImportPath"`
	Dir          string   `json:"Dir"`
	EmbedFiles   []string `json:"EmbedFiles"`
	Imports      []string `json:"Imports"`
	TestImports  []string `json:"TestImports"`
	XTestImports []string `json:"XTestImports"`
}

// wholeTreePackages lists, relative to the module root, packages whose
// tests inspect the whole source tree and import none of the packages they
// inspect, so reverse-import expansion alone would miss them: archtest walks
// every source file, and skills checks the file:line citations its
// references make into internal/.
var wholeTreePackages = []string{"internal/archtest", "skills"}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "push-decision" {
		if len(args) != 1 {
			// Fail safe, like malformed input: run the matrix.
			_, err := fmt.Fprintln(stdout, "run")
			return err
		}
		return runPushDecision(stdin, stdout)
	}
	if len(args) > 0 && args[0] == "rest-packages" {
		if len(args) != 1 {
			return fmt.Errorf("rest-packages takes no arguments")
		}
		return runRestPackages(stdout)
	}
	if len(args) > 0 && args[0] == "test-shard" {
		return runTestShard(args[1:], stdout, os.Stderr)
	}
	flags := flag.NewFlagSet("soho-ci-affected", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	base := flags.String("base", "", "base commit (or ref) to diff from")
	head := flags.String("head", "", "head commit (or ref) to diff to")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *base == "" || *head == "" {
		return fmt.Errorf("--base and --head are required")
	}

	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}

	changed, err := changedFiles(root, *base, *head)
	if err != nil {
		return err
	}

	packages, err := listPackages(root)
	if err != nil {
		return err
	}
	if len(packages) == 0 {
		return fmt.Errorf("go list found no packages")
	}

	if allPackagesTrigger(changed) {
		return printPackages(stdout, packages)
	}

	// The packages that contain changed Go files (or a changed file embedded
	// under them), then every module package importing one of them transitively.
	direct := directPackages(changed, packages, root)
	if len(direct) == 0 {
		return nil
	}
	affected := reverseExpansion(direct, packages)
	addWholeTreePackages(affected, packages, root)

	var out []string
	for _, p := range packages {
		if affected[p.ImportPath] {
			out = append(out, p.ImportPath)
		}
	}
	sort.Strings(out)
	for _, p := range out {
		if _, err := fmt.Fprintln(stdout, p); err != nil {
			return err
		}
	}
	return nil
}

// addWholeTreePackages marks every listed package whose module-relative
// directory is on wholeTreePackages as affected; an entry that go list does
// not report (a later rename) is skipped.
func addWholeTreePackages(affected map[string]bool, packages []goPackage, root string) {
	for _, p := range packages {
		rel, err := relativeDir(root, p.Dir)
		if err != nil {
			continue
		}
		for _, entry := range wholeTreePackages {
			if rel == entry {
				affected[p.ImportPath] = true
			}
		}
	}
}

// allPackagesTrigger reports whether the diff touches go.mod, go.sum or
// .github/workflows/**, in which case every package is affected.
func allPackagesTrigger(changed []string) bool {
	for _, f := range changed {
		if f == "go.mod" || f == "go.sum" || strings.HasPrefix(f, ".github/workflows/") {
			return true
		}
	}
	return false
}

// changedFiles runs git diff --name-only --no-renames -z <base> <head> and
// returns the changed paths relative to the repository root, one per entry.
// The -z format keeps paths with spaces (or newlines) intact. --no-renames
// keeps the source path of a renamed .go file, so the package it came from
// is selected too.
func changedFiles(root, base, head string) ([]string, error) {
	cmd := exec.Command("git", "diff", "--name-only", "--no-renames", "-z", base, head)
	cmd.Dir = root
	cmd.Env = gitenv.ScrubList(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff %s %s: %s: %w", base, head, strings.TrimSpace(stderr.String()), err)
	}
	names := bytes.Split(stdout.Bytes(), []byte{0})
	files := make([]string, 0, len(names))
	for _, n := range names {
		if len(n) == 0 {
			continue
		}
		files = append(files, string(n))
	}
	return files, nil
}

// listPackages runs go list -json ./... in root and decodes the JSON stream.
func listPackages(root string) ([]goPackage, error) {
	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list: %s: %w", strings.TrimSpace(stderr.String()), err)
	}
	decoder := json.NewDecoder(&stdout)
	var packages []goPackage
	for {
		var p goPackage
		err := decoder.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse go list output: %w", err)
		}
		if p.ImportPath == "" || p.Dir == "" {
			continue
		}
		packages = append(packages, p)
	}
	return packages, nil
}

// runRestPackages prints the import paths of every package outside
// internal/cli, one per line, sorted (SOH-282): the check.yml `rest`
// shard passes them to go test, so the list is computed here in Go
// instead of in pwsh, where a grep -v pipeline would not be portable.
func runRestPackages(stdout io.Writer) error {
	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	packages, err := listPackages(root)
	if err != nil {
		return err
	}
	if len(packages) == 0 {
		return fmt.Errorf("go list found no packages")
	}
	for _, imp := range restPackagePaths(packages, root) {
		if _, err := fmt.Fprintln(stdout, imp); err != nil {
			return err
		}
	}
	return nil
}

// runTestShard prints a -run pattern for one strided part of a
// package's test names (SOH-1044): it runs go test -list . <package>,
// keeps the sorted test, fuzz and example names (benchmarks are left
// out), and takes every n-th name starting at i (1 to n). An empty
// shard, a wrong i/n form, a failed list or a package with no test is
// an error and never prints a pattern, because an empty pattern runs
// everything. The count goes to stderr.
func runTestShard(args []string, stdout, stderr io.Writer) error {
	if len(args) != 2 {
		return fmt.Errorf("test-shard takes <package> <i>/<n>")
	}
	pkg, spec := args[0], args[1]
	i, n, err := parseShardSpec(spec)
	if err != nil {
		return fmt.Errorf("test-shard: %w", err)
	}
	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	names, err := listTestNames(root, pkg)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("test-shard %s: no tests", pkg)
	}
	shard := selectShard(names, i, n)
	if len(shard) == 0 {
		return fmt.Errorf("test-shard %s %s: shard %d/%d has no tests", pkg, spec, i, n)
	}
	quoted := make([]string, len(shard))
	for j, name := range shard {
		quoted[j] = regexp.QuoteMeta(name)
	}
	if _, err := fmt.Fprintln(stdout, "^("+strings.Join(quoted, "|")+")$"); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stderr, "shard %d/%d of %s: %d of %d tests\n", i, n, pkg, len(shard), len(names))
	return err
}

// parseShardSpec parses an "i/n" shard form: two decimal parts with
// n >= 1 and 1 <= i <= n.
func parseShardSpec(spec string) (int, int, error) {
	parts := strings.Split(spec, "/")
	if len(parts) != 2 || !isDecimal(parts[0]) || !isDecimal(parts[1]) {
		return 0, 0, fmt.Errorf("bad shard form %q, want <i>/<n>", spec)
	}
	i, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("bad shard form %q, want <i>/<n>", spec)
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("bad shard form %q, want <i>/<n>", spec)
	}
	if n < 1 || i < 1 || i > n {
		return 0, 0, fmt.Errorf("bad shard %q: want 1 <= i <= n and n >= 1", spec)
	}
	return i, n, nil
}

func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// listTestNames runs go test -list . <package> in root and returns
// the package's sorted test, fuzz and example names. Benchmarks and
// the trailing status line go test prints are left out.
func listTestNames(root, pkg string) ([]string, error) {
	cmd := exec.Command("go", "test", "-list", ".", pkg)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go test -list %s: %s: %w", pkg, strings.TrimSpace(stderr.String()), err)
	}
	return shardTestNames(stdout.String()), nil
}

// shardTestNames extracts the Test, Fuzz and Example names from
// go test -list output, sorted, with duplicates removed.
func shardTestNames(output string) []string {
	var names []string
	for _, line := range strings.Split(output, "\n") {
		name := strings.TrimSpace(line)
		if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Fuzz") || strings.HasPrefix(name, "Example") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	out := names[:0]
	var prev string
	for _, name := range names {
		if name != prev {
			out = append(out, name)
			prev = name
		}
	}
	return out
}

// selectShard takes every n-th name starting at i (1 to n) from a
// sorted list. The caller passes sorted names; sorting a copy again
// keeps the stride anchored to the sorted order regardless.
func selectShard(names []string, i, n int) []string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	var out []string
	for idx := i - 1; idx < len(sorted); idx += n {
		out = append(out, sorted[idx])
	}
	return out
}

// restPackagePaths returns the sorted import paths of the packages
// whose module-relative directory is not internal/cli or under it.
// The prefix check keeps a sibling such as internal/clix in the rest.
func restPackagePaths(packages []goPackage, root string) []string {
	var out []string
	for _, p := range packages {
		rel, err := relativeDir(root, p.Dir)
		if err != nil {
			continue
		}
		if rel == "internal/cli" || strings.HasPrefix(rel, "internal/cli/") {
			continue
		}
		out = append(out, p.ImportPath)
	}
	sort.Strings(out)
	return out
}

// printPackages prints every package's import path, sorted, one per line.
func printPackages(stdout io.Writer, packages []goPackage) error {
	var out []string
	for _, p := range packages {
		out = append(out, p.ImportPath)
	}
	sort.Strings(out)
	for _, p := range out {
		if _, err := fmt.Fprintln(stdout, p); err != nil {
			return err
		}
	}
	return nil
}

// relativeDir returns the package's directory relative to the repository
// root, with forward slashes; the root itself is the empty string.
func relativeDir(root, pkgDir string) (string, error) {
	rel, err := filepath.Rel(root, pkgDir)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		rel = ""
	}
	return rel, nil
}

// directPackages finds the packages that contain a changed .go file or a
// changed file embedded under them, as import paths.
func directPackages(changed []string, packages []goPackage, root string) []string {
	// Map each package's relative directory to its import path.
	byDir := make(map[string]string, len(packages))
	for _, p := range packages {
		rel, err := relativeDir(root, p.Dir)
		if err != nil {
			continue
		}
		byDir[rel] = p.ImportPath
	}

	direct := map[string]bool{}
	for _, f := range changed {
		if strings.HasSuffix(f, ".go") {
			dir := path.Dir(f)
			if dir == "." {
				dir = ""
			}
			if imp, ok := byDir[dir]; ok {
				direct[imp] = true
			}
			continue
		}
		for _, p := range packages {
			rel, err := relativeDir(root, p.Dir)
			if err != nil {
				continue
			}
			for _, embedFile := range p.EmbedFiles {
				// An embedded file's path is relative to the package dir.
				if path.Join(rel, embedFile) == f {
					direct[p.ImportPath] = true
				}
			}
		}
	}

	out := make([]string, 0, len(direct))
	for imp := range direct {
		out = append(out, imp)
	}
	sort.Strings(out)
	return out
}

// reverseExpansion adds every module package that imports a direct package
// transitively.
func reverseExpansion(direct []string, packages []goPackage) map[string]bool {
	moduleImports := make(map[string]map[string]bool, len(packages))
	importPaths := make(map[string]bool, len(packages))
	for _, p := range packages {
		importPaths[p.ImportPath] = true
	}
	for _, p := range packages {
		set := make(map[string]bool, len(p.Imports)+len(p.TestImports)+len(p.XTestImports))
		for _, imports := range [][]string{p.Imports, p.TestImports, p.XTestImports} {
			for _, imp := range imports {
				if importPaths[imp] {
					set[imp] = true
				}
			}
		}
		moduleImports[p.ImportPath] = set
	}

	reverse := make(map[string][]string, len(packages))
	for _, p := range packages {
		for imp := range moduleImports[p.ImportPath] {
			reverse[imp] = append(reverse[imp], p.ImportPath)
		}
	}

	affected := make(map[string]bool, len(packages))
	queue := make([]string, 0, len(direct))
	for _, imp := range direct {
		if !affected[imp] {
			affected[imp] = true
			queue = append(queue, imp)
		}
	}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		for _, importer := range reverse[dir] {
			if !affected[importer] {
				affected[importer] = true
				queue = append(queue, importer)
			}
		}
	}
	return affected
}
