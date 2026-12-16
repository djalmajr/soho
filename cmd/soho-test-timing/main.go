// Command soho-test-timing reads `go test -json` output on stdin and,
// per package, prints the package elapsed time, the total number of
// tests, and the N slowest tests (-top N, default 30):
//
//	package example.com/pkg elapsed=2.000s tests=5
//	  1.200s TestSlow
//	  0.700s TestBad
//
// A test counts once per package when it reaches a terminal event
// (pass, fail, skip or bench), subtests included; a repeated terminal
// event for the same test (go test -count=2) keeps the last elapsed.
// Packages print in import-path order and slowest ties break by test
// name, so the output is deterministic for a given input. Malformed
// JSON on stdin is an error, never a silently partial ranking.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// testEvent is the subset of one `go test -json` line the ranking needs.
type testEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
}

type packageTiming struct {
	elapsed float64
	tests   map[string]float64
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	flags := flag.NewFlagSet("soho-test-timing", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	top := flags.Int("top", 30, "slowest tests to print per package")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: soho-test-timing [-top N] < go test -json output")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q: input is read from stdin", flags.Arg(0))
	}
	if *top < 0 {
		return fmt.Errorf("-top must be >= 0, got %d", *top)
	}

	packages, err := readTiming(stdin)
	if err != nil {
		return err
	}
	return printTiming(stdout, packages, *top)
}

func readTiming(stdin io.Reader) (map[string]*packageTiming, error) {
	packages := make(map[string]*packageTiming)
	scanner := bufio.NewScanner(stdin)
	// go test -json lines are short, but a test that prints a long line
	// without -json formatting being involved can still arrive here as a
	// JSON string; allow generous lines instead of the 64KiB default.
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var event testEvent
		if err := json.Unmarshal([]byte(text), &event); err != nil {
			return nil, fmt.Errorf("parse go test -json line %d: %w", line, err)
		}
		if event.Package == "" {
			continue
		}
		pkg := packages[event.Package]
		if pkg == nil {
			pkg = &packageTiming{tests: make(map[string]float64)}
			packages[event.Package] = pkg
		}
		switch event.Action {
		case "pass", "fail", "skip":
			if event.Test == "" {
				pkg.elapsed = event.Elapsed
			} else {
				pkg.tests[event.Test] = event.Elapsed
			}
		case "bench":
			if event.Test != "" {
				pkg.tests[event.Test] = event.Elapsed
			} else {
				pkg.elapsed = event.Elapsed
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read go test -json: %w", err)
	}
	return packages, nil
}

func printTiming(stdout io.Writer, packages map[string]*packageTiming, top int) error {
	names := make([]string, 0, len(packages))
	for name := range packages {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		pkg := packages[name]
		if _, err := fmt.Fprintf(stdout, "package %s elapsed=%.3fs tests=%d\n", name, pkg.elapsed, len(pkg.tests)); err != nil {
			return err
		}
		type slowest struct {
			name    string
			elapsed float64
		}
		ranked := make([]slowest, 0, len(pkg.tests))
		for test, elapsed := range pkg.tests {
			ranked = append(ranked, slowest{name: test, elapsed: elapsed})
		}
		sort.Slice(ranked, func(i, j int) bool {
			if ranked[i].elapsed != ranked[j].elapsed {
				return ranked[i].elapsed > ranked[j].elapsed
			}
			return ranked[i].name < ranked[j].name
		})
		if top < len(ranked) {
			ranked = ranked[:top]
		}
		for _, test := range ranked {
			if _, err := fmt.Fprintf(stdout, "  %.3fs %s\n", test.elapsed, test.name); err != nil {
				return err
			}
		}
	}
	return nil
}
