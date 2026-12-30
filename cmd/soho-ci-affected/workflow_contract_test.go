package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestWorkflowContract pins the triggers and the full/scoped job conditions
// of the two CI workflows: pull requests are scoped to the change (full
// suites only on the release PR to main out of draft, and on push to main),
// while push to main keeps the full matrix. The assertions are string-level:
// the workflow files are the contract under test, not a YAML parse.
func TestWorkflowContract(t *testing.T) {
	root := filepath.Join("..", "..")

	check := readWorkflow(t, root, "check.yml")
	image := readWorkflow(t, root, "container-image.yml")

	const full = `github.event_name == 'push' || (github.base_ref == 'main' && github.event.pull_request.draft == false)`

	for _, file := range []struct {
		name string
		text string
	}{
		{"check.yml", check},
		{"container-image.yml", image},
	} {
		if !strings.Contains(file.text, "types: [opened, synchronize, reopened, ready_for_review]") {
			t.Errorf("%s: pull_request trigger must listen to [opened, synchronize, reopened, ready_for_review]", file.name)
		}
		if !strings.Contains(file.text, "branches: [main]") {
			t.Errorf("%s: push trigger must keep the main branch filter", file.name)
		}
	}

	// check.yml: the full matrix job runs only when full (on push it always
	// runs; passed entries skip their steps instead, SOH-739 round 1), and
	// the scoped job runs only when not full and not on ready_for_review.
	if !strings.Contains(check, "needs: push-decision") {
		t.Errorf("check.yml: full matrix job must need the push-decision job")
	}
	if !strings.Contains(check, "github.event.pull_request.draft == false") {
		t.Errorf("check.yml: full matrix job must keep the draft == false filter")
	}
	if !strings.Contains(check, "if: ${{ github.event.action != 'ready_for_review' && !("+full+") }}\n") {
		t.Errorf("check.yml: scoped-job condition must exclude ready_for_review and negate the full condition inside ${{ }}")
	}
	// The scoped job tests the merge of the pull request into its base
	// (github.sha), not the head commit: a head that predates a tool added to
	// the base would not contain it (PR #547 failed on cmd/soho-ci-affected).
	if strings.Contains(check, "pull_request.head.sha") {
		t.Errorf("check.yml: the scoped job must check out github.sha (the merge ref), not the pull request head")
	}
	if countOf(check, "CHECK_SHA: ${{ github.sha }}\n") != 3 {
		t.Errorf("check.yml: all three jobs must check out github.sha, got %d", countOf(check, "CHECK_SHA: ${{ github.sha }}\n"))
	}
	// In pwsh a native-command argument like -timeout=$timeout is passed
	// literally ("$timeout" reached go test and every full-matrix leg failed
	// on release PR #816): a variable inside such an argument must be quoted.
	for _, line := range strings.Split(check, "\n") {
		if strings.Contains(line, "go test") && strings.Contains(line, "-timeout=$") && !strings.Contains(line, `"-timeout=$`) {
			t.Errorf("check.yml: quote the -timeout argument that carries a pwsh variable: %s", strings.TrimSpace(line))
		}
	}
	if countOf(check, `"-timeout=$timeout"`) != 3 {
		t.Errorf("check.yml: the native and race steps must pass \"-timeout=$timeout\" three times, got %d", countOf(check, `"-timeout=$timeout"`))
	}
	// A YAML scalar that starts with '!' is a tag, not an expression: GitHub
	// refuses the workflow. Negations must sit inside ${{ }}.
	for name, body := range map[string]string{"check.yml": check, "container-image.yml": image} {
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "if: !") {
				t.Errorf("%s: %q starts with '!', which YAML reads as a tag", name, strings.TrimSpace(line))
			}
		}
	}
	if !strings.Contains(check, "name: Go (scoped)") {
		t.Errorf("check.yml: the scoped job must be named Go (scoped)")
	}
	if !strings.Contains(check, "go run ./cmd/soho-ci-affected --base ") {
		t.Errorf("check.yml: the scoped job must run the soho-ci-affected command")
	}

	// container-image.yml: the image job runs only when full.
	if countOf(image, "if: "+full+"\n") != 1 {
		t.Errorf("container-image.yml: image-job condition must appear exactly once, got %d", countOf(image, "if: "+full+"\n"))
	}
}

// TestSoh739WorkflowContract pins E6/F1: on push the matrix job always
// runs, but every work step of an entry HEAD^2 already passed is gated
// off per entry (with a notice naming HEAD^2), while an entry HEAD^2 did
// not run (macos-15/race, excluded on pull requests) is never gated by
// the skip. The scoped job excludes ready_for_review, and the matrix job
// and the image workflow keep it.
func TestSoh739WorkflowContract(t *testing.T) {
	root := filepath.Join("..", "..")
	check := readWorkflow(t, root, "check.yml")
	image := readWorkflow(t, root, "container-image.yml")

	for _, want := range []string{
		"push-decision:",
		"if: github.event_name == 'push'",
		"needs: push-decision",
		"passed: ${{ steps.decide.outputs.passed }}",
		"needs.push-decision.outputs.passed",
		"always()",
		"checks: read",
		"HEAD^{tree}",
		"HEAD^2^{tree}",
		"check-runs",
		// SOH-739 F1: the check runs are read on HEAD^2 (parents[1]), and the
		// pushed commit is fetched with its parents (a depth-1 clone hides them).
		"/commits/${parents[1]}/check-runs",
		// The guard and the URL are pinned together: HEAD^2 is read only when
		// the pushed commit has two parents (a merge), never with one.
		// The whole check-runs line is pinned (guard, URL, page size, jq
		// projection and fail-safe fallback), so no variant of it slips by.
		`if (( ${#parents[@]} >= 2 )); then checks_json=$(gh api "repos/${{ github.repository }}/commits/${parents[1]}/check-runs?per_page=100" --jq '{check_runs: [.check_runs[] | {name: .name, status: .status, conclusion: .conclusion}]}' 2>/dev/null || true); fi`,
		"git fetch --depth 2 origin \"${{ github.sha }}\"",
		"go run ./cmd/soho-ci-affected push-decision",
		"::notice::",
		"HEAD^2",
		"Already passed on HEAD^2",
	} {
		if !strings.Contains(check, want) {
			t.Errorf("check.yml: missing %q", want)
		}
	}
	// The matrix job itself is not skipped on push any more: no blanket
	// skip gate may appear anywhere (gating macos-15/race steps on the
	// skip too is the E1 mutation).
	if strings.Contains(check, "startsWith(needs.push-decision.outputs.decision") {
		t.Errorf("check.yml: no step or job may be gated on the blanket skip decision")
	}
	for _, banned := range []string{
		"/commits/${{ github.sha }}/check-runs",
		"/commits/${{ github.event.before }}/check-runs",
		"git fetch --depth 1 origin \"${{ github.sha }}\"",
	} {
		if strings.Contains(check, banned) {
			t.Errorf("check.yml: the push decision must not use %q (SOH-739 F1)", banned)
		}
	}
	// Every work step of the matrix job (checkout, toolchain, cache,
	// disk, formatting/vet, native, race, disk-after = 8) is gated off
	// for an entry in the passed list, keyed per entry so an entry not
	// in the list (macos-15/race) always runs.
	const gated = "!contains(needs.push-decision.outputs.passed, format('{0}/{1}/{2}', matrix.os, matrix.suite, matrix.shard))"
	if got := countOf(check, gated); got != 8 {
		t.Errorf("check.yml: per-entry passed gating must appear on all 8 matrix work steps, got %d", got)
	}
	if got := countOf(check, "contains(needs.push-decision.outputs.passed"); got != 9 {
		t.Errorf("check.yml: passed contains must appear on 8 work steps plus the already-passed notice step, got %d", got)
	}
	// The decision step must not fail the workflow on bad input: the Go
	// command exits 0 with `run`, and the step falls back to `run` too.
	if !strings.Contains(check, "|| echo run") {
		t.Errorf("check.yml: decision step must fall back to run on failure")
	}
	// Scoped excludes ready_for_review; the full matrix keeps the trigger
	// (types list) and the draft == false filter that fires on it.
	if !strings.Contains(check, "github.event.action != 'ready_for_review'") {
		t.Errorf("check.yml: scoped job must exclude ready_for_review")
	}
	if !strings.Contains(check, "types: [opened, synchronize, reopened, ready_for_review]") {
		t.Errorf("check.yml: trigger must keep ready_for_review for the matrix job")
	}
	// The image workflow keeps its triggers and job unchanged: the Go
	// matrix decision does not apply to its Image checks with no new code.
	if strings.Contains(image, "push-decision") {
		t.Errorf("container-image.yml: must not gate on the Go push decision")
	}
	const full = `github.event_name == 'push' || (github.base_ref == 'main' && github.event.pull_request.draft == false)`
	if countOf(image, "if: "+full+"\n") != 1 {
		t.Errorf("container-image.yml: image-job condition must appear exactly once, got %d", countOf(image, "if: "+full+"\n"))
	}
}

// TestSoh282WorkflowShardContract pins SOH-282 part b: the check matrix
// gains a shard axis (cli runs ./internal/cli/... in parallel with rest,
// which runs every other package through soho-ci-affected rest-packages),
// gofmt/vet run once in the rest native shard, the native and race
// timeouts are fixed (the native one is 90 minutes on Windows since SOH-989, and
// 45 on macOS),
// and the macOS race exclusion on pull requests drops both shards. The passed gating names entries os/suite/shard.
func TestSoh282WorkflowShardContract(t *testing.T) {
	root := filepath.Join("..", "..")
	check := readWorkflow(t, root, "check.yml")

	for _, want := range []string{
		"shard: [cli, rest]",
		"name: Go (${{ matrix.os }}, ${{ matrix.suite }}, ${{ matrix.shard }})",
		"- os: ${{ github.event_name == 'pull_request' && 'macos-15' || 'none' }}\n            suite: race\n            shard: cli",
		"- os: ${{ github.event_name == 'pull_request' && 'macos-15' || 'none' }}\n            suite: race\n            shard: rest",
		"timeout-minutes: ${{ matrix.os == 'windows-2025' && 180 || 120 }}",
		"if: ${{ matrix.shard == 'rest' && matrix.suite == 'native' && !contains(needs.push-decision.outputs.passed, format('{0}/{1}/{2}', matrix.os, matrix.suite, matrix.shard)) }}",
	} {
		if !strings.Contains(check, want) {
			t.Errorf("check.yml: missing %q", want)
		}
	}
	if strings.Contains(check, "format('{0}/{1}', matrix.os, matrix.suite)") {
		t.Errorf("check.yml: passed gating must name os/suite/shard, not os/suite")
	}
	if got := countOf(check, "contains(needs.push-decision.outputs.passed, format('{0}/{1}/{2}', matrix.os, matrix.suite, matrix.shard))"); got != 9 {
		t.Errorf("check.yml: os/suite/shard passed gating must appear on 8 work steps plus the already-passed notice step, got %d", got)
	}
	if got := countOf(check, "./internal/cli/..."); got != 2 {
		t.Errorf("check.yml: the cli shard package pattern must appear in the native and race steps, got %d", got)
	}
	if got := countOf(check, "go run ./cmd/soho-ci-affected rest-packages"); got != 2 {
		t.Errorf("check.yml: the rest shard must list packages through soho-ci-affected rest-packages in the native and race steps, got %d", got)
	}
	if got := countOf(check, "matrix.shard == 'rest' && matrix.suite == 'native'"); got != 1 {
		t.Errorf("check.yml: gofmt/vet must run exactly once (rest native shard), got %d", got)
	}

	// The step bodies themselves: which shard runs which packages, the
	// timeouts, and the race flag. Counting the package patterns alone lets a
	// swapped shard condition, a changed timeout or a dropped -race pass.
	shardSelect := `          if ('${{ matrix.shard }}' -eq 'cli') {
            $packages = @('./internal/cli/...')
          } else {
            $packages = @(go run ./cmd/soho-ci-affected rest-packages)`
	native := "          $timeout = if ($IsWindows) { '90m' } elseif ($IsMacOS) { '45m' } else { '30m' }\n" + shardSelect
	race := "          $timeout = if ($IsWindows) { '120m' } elseif ($IsMacOS) { '90m' } else { '60m' }\n" + shardSelect
	for _, want := range []string{
		native,
		race,
		"          go test \"-timeout=$timeout\" @packages\n",
		"          if ($IsWindows) { go test -race -v \"-timeout=$timeout\" @packages } else { go test -race \"-timeout=$timeout\" @packages }\n",
	} {
		if got := countOf(check, want); got != 1 {
			t.Errorf("check.yml: want exactly one step body line %q, got %d", want, got)
		}
	}
}

// TestSoh978ScopedJobVetsOtherPlatforms pins the cross vet of the scoped job:
// a card PR runs on Linux only, so without this step a test file that does not
// build on Windows or macOS is found by the release matrix, after the merge.
func TestSoh978ScopedJobVetsOtherPlatforms(t *testing.T) {
	check := readWorkflow(t, filepath.Join("..", ".."), "check.yml")
	_, scoped, ok := strings.Cut(check, "name: Go (scoped)")
	if !ok {
		t.Fatal("check.yml: no scoped job")
	}
	_, step, ok := strings.Cut(scoped, "- name: Vet for Windows and macOS\n")
	if !ok {
		t.Fatal("check.yml: the scoped job has no step that vets for Windows and macOS")
	}
	step, rest, ok := strings.Cut(step, "      - name: ")
	if !ok || !strings.HasPrefix(rest, "Scoped tests\n") {
		t.Fatal("check.yml: the cross vet must run right before the scoped tests")
	}
	// The whole step is the contract: a changed shell, architecture, condition
	// or a swallowed error would leave the job green without the vet.
	const want = `        shell: pwsh
        env:
          CGO_ENABLED: 0
          GOARCH: amd64
        run: |
          foreach ($goos in @('windows', 'darwin')) {
            $env:GOOS = $goos
            go vet ./...
            if ($LASTEXITCODE -ne 0) { throw "go vet failed for $goos" }
            Write-Host "go vet passed for $goos"
          }
`
	if step != want {
		t.Errorf("check.yml: the cross vet step changed; got:\n%s\nwant:\n%s", step, want)
	}
}

// TestSoh1044ScopedSlowWorkflowContract pins the parallel parts of the
// slow packages (SOH-1044): scoped-slow carries the same condition as
// scoped, its matrix is complete (every part of internal/cli in 4 and
// internal/spawn in 3, once each), and scoped leaves out exactly the
// two packages scoped-slow tests, keeping their subpackages.
func TestSoh1044ScopedSlowWorkflowContract(t *testing.T) {
	check := readWorkflow(t, filepath.Join("..", ".."), "check.yml")

	const scopedCondition = "if: ${{ github.event.action != 'ready_for_review' && !(github.event_name == 'push' || (github.base_ref == 'main' && github.event.pull_request.draft == false)) }}\n"
	if got := countOf(check, scopedCondition); got != 2 {
		t.Errorf("check.yml: scoped and scoped-slow must share the scoped condition, got %d", got)
	}
	if !strings.Contains(check, "  scoped:\n") || !strings.Contains(check, "  scoped-slow:\n") {
		t.Errorf("check.yml: both the scoped and scoped-slow jobs must exist")
	}
	if !strings.Contains(check, "    name: Go (scoped, ${{ matrix.label }} ${{ matrix.part }}/${{ matrix.total }})\n") {
		t.Errorf("check.yml: scoped-slow must be named Go (scoped, <label> <part>/<total>)")
	}
	// The matrix parts, one block each and no others.
	for _, pkg := range []struct {
		packagePath string
		label       string
		total       int
	}{
		{"./internal/cli", "cli", 4},
		{"./internal/spawn", "spawn", 3},
	} {
		for part := 1; part <= pkg.total; part++ {
			want := "          - package: " + pkg.packagePath + "\n            label: " + pkg.label + "\n            part: " + strconv.Itoa(part) + "\n            total: " + strconv.Itoa(pkg.total) + "\n"
			if got := countOf(check, want); got != 1 {
				t.Errorf("check.yml: matrix part %s %d/%d must appear exactly once, got %d", pkg.label, part, pkg.total, got)
			}
		}
	}
	if got := countOf(check, "          - package: "); got != 7 {
		t.Errorf("check.yml: scoped-slow matrix must have 7 parts, got %d", got)
	}
	// scoped leaves out exactly the two packages scoped-slow tests.
	scopedStart := strings.Index(check, "  scoped:\n")
	slowStart := strings.Index(check, "  scoped-slow:\n")
	if scopedStart < 0 || slowStart < 0 || slowStart <= scopedStart {
		t.Fatal("check.yml: scoped must come before scoped-slow")
	}
	scoped, slow := check[scopedStart:slowStart], check[slowStart:]
	if !strings.Contains(scoped, "$packages | Where-Object { $_ -notin @('github.com/djalmajr/soho/internal/cli', 'github.com/djalmajr/soho/internal/spawn') }") {
		t.Errorf("check.yml: scoped must leave out exactly internal/cli and internal/spawn")
	}
	if strings.Contains(scoped, "test-shard") {
		t.Errorf("check.yml: scoped must not run test-shard")
	}
	if strings.Contains(slow, "gofmt") || strings.Contains(slow, "go vet") {
		t.Errorf("check.yml: scoped-slow runs no formatting and no vet")
	}
	for _, want := range []string{
		"      fail-fast: false\n",
		"    timeout-minutes: 60\n",
		"    runs-on: ubuntu-24.04\n",
		"      GOMAXPROCS: 2\n",
		"test-shard '${{ matrix.package }}' '${{ matrix.part }}/${{ matrix.total }}'",
		`go test -timeout=30m "-run=$pattern" '${{ matrix.package }}'`,
		"if ($affected -notcontains $importPath) {",
		"is not affected",
		"exit 0",
	} {
		if !strings.Contains(slow, want) {
			t.Errorf("check.yml: scoped-slow missing %q", want)
		}
	}
}

// TestSoh834FuzzWorkflowContract pins the search of the fuzz targets: when it
// runs, its bound, and that the targets come from the code. A package with a
// target must also be one whose change starts the workflow.
func TestSoh834FuzzWorkflowContract(t *testing.T) {
	root := filepath.Join("..", "..")
	fuzz := readWorkflow(t, root, "fuzz.yml")
	for want, times := range map[string]int{
		"  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n    paths:\n": 1,
		"  push:\n    branches: [main]\n    paths:\n":                                                 1,
		"  workflow_dispatch:\n":                             1,
		"      - 'internal/**'\n":                            2,
		"      - 'cmd/soho-fuzz/**'\n":                       2,
		"    runs-on: ubuntu-24.04\n":                        1,
		"    timeout-minutes: 10\n":                          1,
		"git fetch --depth 1 origin \"${{ github.sha }}\"\n": 1,
		"          go run ./cmd/soho-fuzz -list\n":           1,
		"          go run ./cmd/soho-fuzz -time 20s\n":       1,
		"uses:":             0,
		"continue-on-error": 0,
		"|| true":           0,
	} {
		if got := countOf(fuzz, want); got != times {
			t.Errorf("fuzz.yml: want %d of %q, got %d", times, want, got)
		}
	}
	targets := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(source), "\n") {
			after, found := strings.CutPrefix(line, "func Fuzz")
			if !found {
				continue
			}
			targets++
			name, _, _ := strings.Cut("Fuzz"+after, "(")
			if strings.Contains(fuzz, name) {
				t.Errorf("fuzz.yml names the target %s: the targets come from the code", name)
			}
			if relative, _ := filepath.Rel(root, path); !strings.HasPrefix(filepath.ToSlash(relative), "internal/") {
				t.Errorf("%s holds %s, and a change to it does not start fuzz.yml", relative, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if targets == 0 {
		t.Error("found no fuzz target in the repository")
	}
}

func readWorkflow(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
	if err != nil {
		t.Fatalf("read workflow %s: %v", name, err)
	}
	return string(data)
}

func countOf(text, needle string) int {
	if needle == "" {
		return 0
	}
	return strings.Count(text, needle)
}

// TestSoh1044ScopedSlowStepIsWhole pins the step that runs the parts line by
// line: a lost exit check, a lost guard or one more skip would make a part
// green with tests that failed or never ran. The checkout, the toolchain and
// the environment are the ones of the scoped job.
func TestSoh1044ScopedSlowStepIsWhole(t *testing.T) {
	check := readWorkflow(t, filepath.Join("..", ".."), "check.yml")
	_, jobs, ok := strings.Cut(check, "\n  scoped:\n")
	if !ok {
		t.Fatal("check.yml: no scoped job")
	}
	scoped, slow, ok := strings.Cut(jobs, "\n  scoped-slow:\n")
	if !ok {
		t.Fatal("check.yml: no scoped-slow job after the scoped job")
	}
	const want = `        shell: pwsh
        run: |
          $output = go run ./cmd/soho-ci-affected --base "${env:CHECK_BASE}" --head "${env:CHECK_SHA}"
          if ($LASTEXITCODE -ne 0) { throw "soho-ci-affected failed" }
          $affected = @($output | Where-Object { $_ -match '\S' })
          $importPath = (go list '${{ matrix.package }}').Trim()
          if ($LASTEXITCODE -ne 0) { throw "go list failed" }
          if ($affected -notcontains $importPath) {
            Write-Host "Package $importPath is not affected; skipping ${{ matrix.label }} ${{ matrix.part }}/${{ matrix.total }}"
            exit 0
          }
          $pattern = go run ./cmd/soho-ci-affected test-shard '${{ matrix.package }}' '${{ matrix.part }}/${{ matrix.total }}'
          if ($LASTEXITCODE -ne 0) { throw "soho-ci-affected test-shard failed" }
          if ([string]::IsNullOrWhiteSpace($pattern)) { throw "soho-ci-affected test-shard printed no pattern" }
          go test -timeout=30m "-run=$pattern" '${{ matrix.package }}'
          if ($LASTEXITCODE -ne 0) { throw "go test failed" }`
	_, step, ok := strings.Cut(slow, "      - name: Scoped slow tests\n")
	if !ok || strings.TrimRight(step, "\n") != want {
		t.Errorf("check.yml: the step of the slow parts changed:\n%s", step)
	}
	shared := func(job string) string {
		_, env, _ := strings.Cut(job, "\n    env:\n")
		_, setup, _ := strings.Cut(env, "    steps:\n")
		env, _, _ = strings.Cut(env, "    steps:\n")
		first, rest, _ := strings.Cut(setup, "      - name: Resolve the native Go toolchain\n")
		second, _, _ := strings.Cut(rest, "      - name: ")
		return env + first + second
	}
	if got := shared(slow); got == "" || got != shared(scoped) {
		t.Error("check.yml: the environment, the checkout or the toolchain of scoped-slow is not the one of scoped")
	}
}
