// Command soho-fuzz searches every fuzz target of the module for a short time.
// VALIDATION.md ("Test layers") says how to run it, and
// .github/workflows/fuzz.yml runs it in CI.
//
// It reads the targets from the code: a package is taken when a test file of
// it declares one, and `go test -list` names them. The test binary of each
// package is built once, and each search runs it for one target, so two
// searches never share a cache folder or a folder of failing inputs. A failure
// prints the input file that Go wrote under testdata/fuzz of the package;
// commit it to keep it as a seed. A search that did not really happen is a
// failure too (searchProblem).
//
// An interrupt or a termination signal stops every search and fails. A
// termination signal to `go run` does not reach this command: send it to the
// built binary.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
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

// options is what one run does.
type options struct {
	guarded []string
	list    bool           // print the targets and stop
	each    time.Duration  // time to search each target
	grace   time.Duration  // time a search can go on after that
	jobs    int            // targets searched at the same time
	only    *regexp.Regexp // names of the targets to take
}

// endGrace is how long a search can go on after its time: Go starts the test
// binary, replays the seeds and stops the worker in it. A target that never
// starts to search is stopped at that point.
const endGrace = 30 * time.Second

func main() {
	list := flag.Bool("list", false, "print the targets and stop")
	each := flag.Duration("time", 20*time.Second, "time to search each target")
	jobs := flag.Int("jobs", runtime.NumCPU(), "targets searched at the same time")
	only := flag.String("target", "", "search only the targets whose name matches this regular expression")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	names, err := regexp.Compile(*only)
	if err == nil {
		err = run(ctx, ".", options{guarded: guarded, list: *list, each: *each, grace: endGrace, jobs: *jobs, only: names}, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		os.Exit(1)
	}
}

// command is a child of this command that ends with ctx, its own children
// included.
func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	ownGroup(cmd)
	// A process that left the group can still hold the output open.
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func run(ctx context.Context, root string, opts options, out io.Writer) error {
	if opts.each <= 0 || opts.jobs < 1 {
		return errors.New("-time and -jobs must be positive")
	}
	targets, err := findTargets(ctx, root, opts.guarded)
	if err != nil {
		return err
	}
	targets = slices.DeleteFunc(targets, func(t target) bool { return !opts.only.MatchString(t.name) })
	if len(targets) == 0 {
		return errors.New("no fuzz target to search")
	}
	if opts.list {
		for _, t := range targets {
			fmt.Fprintln(out, t.pkg, t.name)
		}
		return nil
	}
	return search(ctx, targets, opts, out)
}

var fuzzFunc = regexp.MustCompile(`(?m)^func Fuzz`)

// findTargets lists the targets of the module at root. It fails when a guarded
// package, or one whose test files declare a target, lists none.
func findTargets(ctx context.Context, root string, guarded []string) ([]target, error) {
	cmd := command(ctx, root, "go", "list", "-json=ImportPath,Dir,Module,TestGoFiles,XTestGoFiles", "./...")
	cmd.Stderr = os.Stderr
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
		cmd := command(ctx, root, "go", "test", "-list", "^Fuzz", pkg.ImportPath)
		cmd.Stderr = os.Stderr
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

// stallLimit is the longest time without a new input that a search can end
// with. Go reports every three seconds, so a healthy search that ends right
// after a report never gets near it, and a slow one only reaches it when a
// single input takes that long. Go itself says PASS when an input hangs the
// worker until the end. An input that hangs in the last seconds of a search is
// not seen by this check.
const stallLimit = 5 * time.Second

// search runs opts.jobs targets at a time, each with one worker process, and prints
// the whole output of a target that fails.
func search(ctx context.Context, targets []target, opts options, out io.Writer) error {
	folder, err := os.MkdirTemp("", "soho-fuzz-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	cache, err := command(ctx, "", "go", "env", "GOCACHE").Output()
	if err != nil {
		return fmt.Errorf("go env GOCACHE: %w", err)
	}
	// build returns the test binary of a package, built once.
	builds := map[string]func() (string, error){}
	for _, t := range targets {
		if builds[t.pkg] == nil {
			binary := filepath.Join(folder, strconv.Itoa(len(builds))+".test.exe")
			builds[t.pkg] = sync.OnceValues(func() (string, error) {
				output, err := command(ctx, t.dir, "go", "test", "-c", "-fuzz", "^Fuzz", "-o", binary, ".").CombinedOutput()
				if err != nil {
					return "", fmt.Errorf("build: %w\n%s", err, output)
				}
				return binary, nil
			})
		}
	}
	one := func(t target) (output []byte, err error) {
		binary, err := builds[t.pkg]()
		if err != nil {
			return nil, err
		}
		limited, cancel := context.WithTimeout(ctx, opts.each+opts.grace)
		defer cancel()
		// Go counts the inputs of a minimization only when it ends, and by
		// default it can take 60 seconds: a healthy search would look stopped.
		output, err = command(limited, t.dir, binary, "-test.run", "^$", "-test.fuzz", "^"+t.name+"$",
			"-test.fuzztime", opts.each.String(), "-test.fuzzminimizetime", "1s", "-test.parallel", "1",
			"-test.fuzzcachedir", filepath.Join(strings.TrimSpace(string(cache)), "fuzz", filepath.FromSlash(t.pkg))).CombinedOutput()
		switch {
		case ctx.Err() != nil:
			return output, errors.New("stopped by a signal")
		case limited.Err() != nil:
			return output, fmt.Errorf("did not end %s after its time", opts.grace)
		case err != nil && !endedByDeadline(string(output), t.name, opts.each):
			return output, err
		}
		return output, searchProblem(string(output))
	}
	var (
		wait   sync.WaitGroup
		mutex  sync.Mutex
		failed []string
	)
	slots := make(chan struct{}, opts.jobs)
	for _, t := range targets {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wait.Add(1)
		go func() {
			defer func() { <-slots; wait.Done() }()
			started := time.Now()
			output, err := one(t)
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
	if ctx.Err() != nil {
		return errors.New("stopped by a signal")
	}
	if len(failed) > 0 {
		slices.Sort(failed)
		return fmt.Errorf("%d of %d targets failed: %s", len(failed), len(targets), strings.Join(failed, ", "))
	}
	fmt.Fprintf(out, "%d targets searched for %s each\n", len(targets), opts.each)
	return nil
}

var (
	coverageLine = regexp.MustCompile(`(?m)^fuzz: elapsed: \S+, gathering baseline coverage: \d+/(\d+) completed`)
	execsLine    = regexp.MustCompile(`(?m)^fuzz: elapsed: (\S+), execs: (\d+) `)
)

// searchProblem says why a search that Go passed searched too little, from the
// progress lines of its output: there is no count of inputs (a skipped
// target), no new input after the ones that measure the initial coverage, or
// none in the last stallLimit.
func searchProblem(output string) error {
	reports := execsLine.FindAllStringSubmatch(output, -1)
	if len(reports) == 0 {
		return errors.New("nothing was searched: Go reported no inputs")
	}
	initial := 0
	if m := coverageLine.FindStringSubmatch(output); m != nil {
		initial, _ = strconv.Atoi(m[1])
	}
	count := initial
	var grew, end time.Duration
	for _, m := range reports {
		elapsed, err := time.ParseDuration(m[1])
		if err != nil {
			return fmt.Errorf("cannot read the progress of the search: %w", err)
		}
		n, err := strconv.Atoi(m[2])
		if err != nil {
			return fmt.Errorf("cannot read the progress of the search: %w", err)
		}
		end = elapsed
		if n > count {
			count, grew = n, elapsed
		}
	}
	if count == initial {
		return fmt.Errorf("no new input was tried after the first %d: an input can hang the target", initial)
	}
	if end-grew > stallLimit {
		return fmt.Errorf("the search stopped at %d inputs, %s before its end: an input can hang the target", count, end-grew)
	}
	return nil
}

// endedByDeadline reports whether the only failure in the output is the end of
// the search time. Go can take its own deadline for a failure of the target
// (https://github.com/golang/go/issues/75804): it then writes no input, and
// names no reason but the deadline.
func endedByDeadline(output, name string, each time.Duration) bool {
	output = strings.ReplaceAll(output, "\r\n", "\n")
	_, failure, found := strings.Cut(output, "--- FAIL: ")
	if !found {
		return false
	}
	taken, found := strings.CutPrefix(failure, name+" (")
	if !found {
		return false
	}
	taken, rest, _ := strings.Cut(taken, ")\n")
	elapsed, err := time.ParseDuration(taken)
	return err == nil && elapsed >= each && rest == "    context deadline exceeded\nFAIL\n"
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
