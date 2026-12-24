// Command soho-fuzz searches every fuzz target of the module for a short time.
// VALIDATION.md ("Test layers") says how to run it, and
// .github/workflows/fuzz.yml runs it in CI.
//
// It reads the targets from the code: a package is taken when a test file of
// it declares one, and `go test -list` names them. Each search is one `go
// test -fuzz` of one target, so two searches never share a cache folder or a
// folder of failing inputs. A failure prints the input file that Go wrote
// under testdata/fuzz of the package; commit it to keep it as a seed.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// guarded are the packages, relative to the module, that must keep at least
// one target: without this list a package that loses its last one would leave
// the search in silence. A new package needs no entry to be searched.
var guarded = []string{
	"internal/briefverify",
	"internal/dispatch",
	"internal/gittree",
	"internal/reportscan",
}

// target is one fuzz function; dir is the folder of its package.
type target struct{ pkg, dir, name string }

func main() {
	list := flag.Bool("list", false, "print the targets and stop")
	each := flag.Duration("time", 20*time.Second, "time to search each target")
	jobs := flag.Int("jobs", runtime.NumCPU(), "targets searched at the same time")
	only := flag.String("target", "", "search only the targets whose name matches this regular expression")
	flag.Parse()
	if err := run(".", guarded, *list, *each, *jobs, *only, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		os.Exit(1)
	}
}

func run(root string, guarded []string, list bool, each time.Duration, jobs int, only string, out io.Writer) error {
	if each <= 0 || jobs < 1 {
		return errors.New("-time and -jobs must be positive")
	}
	match, err := regexp.Compile(only)
	if err != nil {
		return err
	}
	targets, err := findTargets(root, guarded)
	if err != nil {
		return err
	}
	targets = slices.DeleteFunc(targets, func(t target) bool { return !match.MatchString(t.name) })
	if len(targets) == 0 {
		return errors.New("no fuzz target to search")
	}
	if list {
		for _, t := range targets {
			fmt.Fprintln(out, t.pkg, t.name)
		}
		return nil
	}
	return search(targets, each, jobs, out)
}

var fuzzFunc = regexp.MustCompile(`(?m)^func Fuzz`)

// findTargets lists the targets of the module at root. It fails when a guarded
// package, or one whose test files declare a target, lists none.
func findTargets(root string, guarded []string) ([]target, error) {
	cmd := exec.Command("go", "list", "-json=ImportPath,Dir,Module,TestGoFiles,XTestGoFiles", "./...")
	cmd.Dir, cmd.Stderr = root, os.Stderr
	listed, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var targets []target
	missing := slices.Clone(guarded)
	for decoder := json.NewDecoder(bytes.NewReader(listed)); decoder.More(); {
		var pkg struct {
			ImportPath, Dir           string
			Module                    struct{ Path string }
			TestGoFiles, XTestGoFiles []string
		}
		if err := decoder.Decode(&pkg); err != nil {
			return nil, err
		}
		relative := strings.TrimPrefix(pkg.ImportPath, pkg.Module.Path+"/")
		take := slices.Contains(guarded, relative)
		missing = slices.DeleteFunc(missing, func(name string) bool { return name == relative })
		for _, file := range append(pkg.TestGoFiles, pkg.XTestGoFiles...) {
			source, err := os.ReadFile(filepath.Join(pkg.Dir, file))
			if err != nil {
				return nil, err
			}
			take = take || fuzzFunc.Match(source)
		}
		if !take {
			continue
		}
		cmd := exec.Command("go", "test", "-list", "^Fuzz", pkg.ImportPath)
		cmd.Dir, cmd.Stderr = root, os.Stderr
		names, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go test -list %s: %w\n%s", pkg.ImportPath, err, names)
		}
		before := len(targets)
		for _, name := range strings.Fields(string(names)) {
			if strings.HasPrefix(name, "Fuzz") {
				targets = append(targets, target{pkg.ImportPath, pkg.Dir, name})
			}
		}
		if len(targets) == before {
			return nil, fmt.Errorf("package %s has no fuzz target", pkg.ImportPath)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("package %s has no fuzz target: it is not in the module", strings.Join(missing, ", "))
	}
	return targets, nil
}

// search runs jobs targets at a time, each with one worker process, and prints
// the whole output of a target that fails.
func search(targets []target, each time.Duration, jobs int, out io.Writer) error {
	var (
		wait   sync.WaitGroup
		mutex  sync.Mutex
		failed []string
	)
	slots := make(chan struct{}, jobs)
	for _, t := range targets {
		wait.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wait.Done() }()
			started := time.Now()
			cmd := exec.Command("go", "test", "-run", "^$", "-fuzz", "^"+t.name+"$", "-fuzztime", each.String(), "-parallel", "1", ".")
			cmd.Dir = t.dir
			output, err := cmd.CombinedOutput()
			mutex.Lock()
			defer mutex.Unlock()
			if err == nil {
				fmt.Fprintf(out, "ok   %s %s (%s)\n", t.pkg, t.name, time.Since(started).Round(time.Second))
				return
			}
			failed = append(failed, t.name)
			fmt.Fprintf(out, "FAIL %s %s: %v\n%s\n", t.pkg, t.name, err, output)
			for _, path := range failingInputs(string(output)) {
				file := filepath.Join(t.dir, filepath.FromSlash(path))
				input, err := os.ReadFile(file)
				if err != nil {
					fmt.Fprintf(out, "cannot read the failing input: %v\n", err)
					continue
				}
				fmt.Fprintf(out, "Add this file as a seed: %s\n%s\n", file, input)
			}
		}()
	}
	wait.Wait()
	if len(failed) > 0 {
		slices.Sort(failed)
		return fmt.Errorf("%d of %d targets failed: %s", len(failed), len(targets), strings.Join(failed, ", "))
	}
	fmt.Fprintf(out, "%d targets searched for %s each\n", len(targets), each)
	return nil
}

var writtenInput = regexp.MustCompile(`(?m)Failing input written to (\S+)$`)

// failingInputs returns the input files that go test says it wrote, relative
// to the folder of the package.
func failingInputs(output string) []string {
	var paths []string
	for _, m := range writtenInput.FindAllStringSubmatch(strings.ReplaceAll(output, "\r\n", "\n"), -1) {
		paths = append(paths, m[1])
	}
	return paths
}
