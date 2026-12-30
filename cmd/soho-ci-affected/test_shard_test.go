package main

import (
	"bytes"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// runTestShardBinary runs the built command the way the workflow does
// and returns stdout, stderr and the exit code separately, so an error
// can be checked for an empty stdout.
func runTestShardBinary(t *testing.T, root string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(testBinary, args...)
	cmd.Dir = root
	cmd.Env = fixtureEnv(t)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("run test-shard %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

// patternNames unwraps a ^(A|B)$ pattern back into its names, in
// pattern order.
func patternNames(t *testing.T, pattern string) []string {
	t.Helper()
	if !strings.HasPrefix(pattern, "^(") || !strings.HasSuffix(pattern, ")$") {
		t.Fatalf("pattern %q is not of the form ^(...)$", pattern)
	}
	return strings.Split(pattern[2:len(pattern)-2], "|")
}

var shardFixtureNames = []string{
	"ExampleValue",
	"FuzzValue",
	"TestAlpha",
	"TestBeta",
	"TestDelta",
	"TestGamma",
}

func TestSoh1044TestShardPartsJoinToAllNames(t *testing.T) {
	root := copyFixture(t, "shard")
	// For n up to the number of names every part is non-empty and the
	// parts joined are all names, each exactly once.
	for n := 1; n <= len(shardFixtureNames); n++ {
		var joined []string
		for i := 1; i <= n; i++ {
			spec := strconv.Itoa(i) + "/" + strconv.Itoa(n)
			stdout, stderr, code := runTestShardBinary(t, root, "test-shard", "./shard", spec)
			if code != 0 {
				t.Fatalf("test-shard ./shard %s: exit %d, stderr %q", spec, code, stderr)
			}
			joined = append(joined, patternNames(t, strings.TrimSpace(stdout))...)
		}
		sort.Strings(joined)
		if !sameStrings(joined, shardFixtureNames) {
			t.Fatalf("n=%d: joined parts = %q, want %q", n, joined, shardFixtureNames)
		}
	}
	// With more parts than names the parts past the name count are
	// empty shards and error, so the workflow never asks for one.
	for _, spec := range []string{"7/7", "8/8"} {
		stdout, _, code := runTestShardBinary(t, root, "test-shard", "./shard", spec)
		if code != 1 || strings.TrimSpace(stdout) != "" {
			t.Errorf("test-shard ./shard %s: exit %d stdout %q, want exit 1 and empty stdout", spec, code, stdout)
		}
	}
}

func TestSoh1044TestShardStrideAndCounts(t *testing.T) {
	root := copyFixture(t, "shard")
	// n=4 over the six sorted names: 1/4 takes indices 0 and 4,
	// 2/4 takes 1 and 5, 3/4 takes 2, 4/4 takes 3. A start off by
	// one or a skipped last name changes these patterns.
	want := map[string][]string{
		"1/4": {"ExampleValue", "TestDelta"},
		"2/4": {"FuzzValue", "TestGamma"},
		"3/4": {"TestAlpha"},
		"4/4": {"TestBeta"},
	}
	wantStderr := map[string]string{
		"1/4": "shard 1/4 of ./shard: 2 of 6 tests\n",
		"2/4": "shard 2/4 of ./shard: 2 of 6 tests\n",
		"3/4": "shard 3/4 of ./shard: 1 of 6 tests\n",
		"4/4": "shard 4/4 of ./shard: 1 of 6 tests\n",
	}
	for spec, names := range want {
		stdout, stderr, code := runTestShardBinary(t, root, "test-shard", "./shard", spec)
		if code != 0 {
			t.Fatalf("test-shard ./shard %s: exit %d, stderr %q", spec, code, stderr)
		}
		if got := patternNames(t, strings.TrimSpace(stdout)); !sameStrings(got, names) {
			t.Fatalf("test-shard ./shard %s = %q, want %q", spec, got, names)
		}
		if stderr != wantStderr[spec] {
			t.Fatalf("test-shard ./shard %s stderr = %q, want %q", spec, stderr, wantStderr[spec])
		}
	}
}

func TestSoh1044TestShardRejectsBadForms(t *testing.T) {
	root := copyFixture(t, "shard")
	cases := [][]string{
		{"test-shard", "./shard", "0/4"},
		{"test-shard", "./shard", "5/4"},
		{"test-shard", "./shard", "1/0"},
		{"test-shard", "./shard", "a/b"},
		{"test-shard", "./shard"},
		{"test-shard"},
		{"test-shard", "./shard", "1/4", "extra"},
		{"test-shard", "./shard", "1"},
		{"test-shard", "./shard", "1/4/2"},
		{"test-shard", "./shard", "1/"},
		{"test-shard", "./shard", "/4"},
		{"test-shard", "./shard", "-1/4"},
	}
	for _, args := range cases {
		stdout, stderr, code := runTestShardBinary(t, root, args...)
		if code != 1 {
			t.Errorf("test-shard %v: exit %d, want 1 (stdout %q, stderr %q)", args, code, stdout, stderr)
		}
		if strings.TrimSpace(stdout) != "" {
			t.Errorf("test-shard %v: stdout %q, want empty on error", args, stdout)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Errorf("test-shard %v: stderr is empty, want one message", args)
		}
	}
}

func TestSoh1044TestShardRejectsUnknownAndBrokenPackages(t *testing.T) {
	root := copyFixture(t, "shard")
	for _, pkg := range []string{"./nonexistent", "./broken"} {
		stdout, stderr, code := runTestShardBinary(t, root, "test-shard", pkg, "1/1")
		if code != 1 {
			t.Errorf("test-shard %s 1/1: exit %d, want 1 (stdout %q)", pkg, code, stdout)
		}
		if strings.TrimSpace(stdout) != "" {
			t.Errorf("test-shard %s 1/1: stdout %q, want empty on error", pkg, stdout)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Errorf("test-shard %s 1/1: stderr is empty, want one message", pkg)
		}
	}
}

func TestSoh1044TestShardRejectsPackageWithNoTests(t *testing.T) {
	root := copyFixture(t, "shard")
	stdout, _, code := runTestShardBinary(t, root, "test-shard", "./plain", "1/1")
	if code != 1 {
		t.Fatalf("test-shard ./plain 1/1: exit %d, want 1 (stdout %q)", code, stdout)
	}
	if strings.TrimSpace(stdout) != "" {
		t.Fatalf("test-shard ./plain 1/1: stdout %q, want empty on error", stdout)
	}
}

func TestSoh1044TestShardRejectsEmptyShard(t *testing.T) {
	root := copyFixture(t, "shard")
	// Six names, eight parts: 7/8 and 8/8 take no name.
	for _, spec := range []string{"7/8", "8/8"} {
		stdout, _, code := runTestShardBinary(t, root, "test-shard", "./shard", spec)
		if code != 1 {
			t.Errorf("test-shard ./shard %s: exit %d, want 1 (stdout %q)", spec, code, stdout)
		}
		if strings.TrimSpace(stdout) != "" {
			t.Errorf("test-shard ./shard %s: stdout %q, want empty on error", spec, stdout)
		}
	}
}

func TestSoh1044ParseShardSpec(t *testing.T) {
	for _, want := range []struct {
		spec string
		i, n int
	}{
		{"1/1", 1, 1},
		{"4/4", 4, 4},
		{"2/8", 2, 8},
	} {
		i, n, err := parseShardSpec(want.spec)
		if err != nil || i != want.i || n != want.n {
			t.Errorf("parseShardSpec(%q) = %d/%d, %v; want %d/%d", want.spec, i, n, err, want.i, want.n)
		}
	}
	for _, bad := range []string{"", "1", "1/4/2", "a/b", "0/4", "5/4", "1/0", "1/", "/4", "-1/4", "1.0/4", "1 /4"} {
		if _, _, err := parseShardSpec(bad); err == nil {
			t.Errorf("parseShardSpec(%q): no error, want one", bad)
		}
	}
}

func TestSoh1044SelectShardStridesSortedNames(t *testing.T) {
	names := []string{"TestC", "TestA", "TestB", "TestE", "TestD"}
	if got := selectShard(names, 1, 2); !sameStrings(got, []string{"TestA", "TestC", "TestE"}) {
		t.Errorf("selectShard 1/2 = %q", got)
	}
	if got := selectShard(names, 2, 2); !sameStrings(got, []string{"TestB", "TestD"}) {
		t.Errorf("selectShard 2/2 = %q", got)
	}
}

func TestSoh1044ShardTestNamesFiltersAndSorts(t *testing.T) {
	output := "TestB\nBenchmarkValue\nTestA\nok  \texample.com/shard\t0.001s\nFuzzX\nExampleY\n"
	if got := shardTestNames(output); !sameStrings(got, []string{"ExampleY", "FuzzX", "TestA", "TestB"}) {
		t.Errorf("shardTestNames = %q", got)
	}
}
