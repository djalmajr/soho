package placar

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// The scoreboard file tests (SOH-584 fatia 2): the upsert keeps each record's
// outcome, foreign records stay intact, the outcome subcommand creates and
// updates, the exit codes are 2/3/4 by rule, invalid lines are kept and
// warned, and the write is atomic at mode 0600.

// jsonlPath is the scoreboard file of the fixture's state root.
func (f *fixture) jsonlPath() string {
	return filepath.Join(filepath.Dir(f.sd), jsonlFileName)
}

// runCmdFull runs CmdPlacar capturing stdout, stderr and the die panic.
func runCmdFull(t *testing.T, f *fixture, args ...string) (code int, stdout, stderr, errMsg string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	defer func() {
		if v := recover(); v != nil {
			exitErr, ok := v.(*platform.ExitError)
			if !ok {
				panic(v)
			}
			code, errMsg = exitErr.Code, exitErr.Msg
		}
	}()
	code = CmdPlacar(args, CommandContext{Config: config(), Env: f.env(), Cwd: f.root, FrictionLog: ""})
	return code, out.String(), errOut.String(), errMsg
}

// readJSONLRecords parses the file's non-empty lines into maps.
func readJSONLRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("record line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// TestPlacarJSONLUpsertKeepsOutcome: the outcome subcommand creates the
// record with its outcome; a later --jsonl upsert refreshes the fields and
// keeps outcome and outcome_ref (decision 3).
func TestPlacarJSONLUpsertKeepsOutcome(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s940a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m1", "effort": "high"})
	code, _, _, errMsg := runCmdFull(t, f, "outcome", "s940a", "merged", "--ref", "PR-1")
	if code != 0 || errMsg != "" {
		t.Fatalf("outcome code=%d err=%q", code, errMsg)
	}
	code, out, _, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	if !strings.HasPrefix(out, tableHeader+"\n") {
		t.Fatalf("jsonl stdout is not the table:\n%s", out)
	}
	recs := readJSONLRecords(t, f.jsonlPath())
	if len(recs) != 1 {
		t.Fatalf("records=%d want 1", len(recs))
	}
	r := recs[0]
	if r["outcome"] != "merged" || r["outcome_ref"] != "PR-1" {
		t.Errorf("outcome=%v ref=%v want merged/PR-1", r["outcome"], r["outcome_ref"])
	}
	if r["slice"] != "s940a" || r["type"] != "backend" || r["model"] != "m1" || r["harness"] != "claude (high)" {
		t.Errorf("record fields=%v", r)
	}
	if _, ok := r["updated_at"].(string); !ok {
		t.Errorf("updated_at=%v want an RFC 3339 string", r["updated_at"])
	}
}

// TestPlacarJSONLLeavesOtherRecordsIntact: a record of another slice keeps
// its line byte for byte, outcome included; the new record is appended.
func TestPlacarJSONLLeavesOtherRecordsIntact(t *testing.T) {
	f := newFixture(t)
	other := `{"date":"2026-11-01","project":"proj","slice":"other-slice","type":"docs","model":"m","harness":"claude","minutes":null,"rounds":1,"first_review":null,"outcome":"merged","outcome_ref":"PR-9","updated_at":"2026-11-02T00:00:00Z"}`
	if err := os.MkdirAll(filepath.Dir(f.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.jsonlPath(), []byte(other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch("s941a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, _, _, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	raw, err := os.ReadFile(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines=%d want 2: %q", len(lines), string(raw))
	}
	if lines[0] != other {
		t.Errorf("the other record changed:\ngot  %s\nwant %s", lines[0], other)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["slice"] != "s941a" || rec["outcome"] != nil || rec["outcome_ref"] != nil {
		t.Errorf("the new record=%v", rec)
	}
}

// TestPlacarOutcomeCreatesAndUpdates: with no record the outcome subcommand
// creates it from the current collection; a second outcome replaces the
// vocabulary and the ref, keeping every other field.
func TestPlacarOutcomeCreatesAndUpdates(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s942a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, stdout, stderr, errMsg := runCmdFull(t, f, "outcome", "s942a", "reverted", "--ref", "abc")
	if code != 0 || errMsg != "" {
		t.Fatalf("outcome code=%d err=%q", code, errMsg)
	}
	if want := "placar: recorded reverted for s942a in " + f.jsonlPath() + "\n"; stdout != "" || stderr != want {
		t.Errorf("outcome stdout=%q stderr=%q; want no stdout and the confirmation line %q", stdout, stderr, want)
	}
	recs := readJSONLRecords(t, f.jsonlPath())
	if len(recs) != 1 {
		t.Fatalf("records=%d want 1", len(recs))
	}
	r := recs[0]
	if r["slice"] != "s942a" || r["outcome"] != "reverted" || r["outcome_ref"] != "abc" || r["type"] != "backend" {
		t.Errorf("created record=%v", r)
	}
	code, _, _, errMsg = runCmdFull(t, f, "outcome", "s942a", "merged")
	if code != 0 || errMsg != "" {
		t.Fatalf("update code=%d err=%q", code, errMsg)
	}
	recs = readJSONLRecords(t, f.jsonlPath())
	if len(recs) != 1 {
		t.Fatalf("records=%d want 1 after the update", len(recs))
	}
	r = recs[0]
	if r["outcome"] != "merged" || r["outcome_ref"] != nil {
		t.Errorf("updated record outcome=%v ref=%v want merged/null", r["outcome"], r["outcome_ref"])
	}
	if r["slice"] != "s942a" || r["type"] != "backend" || r["model"] != "m" {
		t.Errorf("the update changed other fields: %v", r)
	}
}

// TestPlacarOutcomeMissingSlice: a slice the collection does not have exits
// 3 with the exact message, and writes nothing.
func TestPlacarOutcomeMissingSlice(t *testing.T) {
	f := newFixture(t)
	code, _, _, errMsg := runCmdFull(t, f, "outcome", "nosuch", "merged")
	if code != 3 || errMsg != "placar outcome: no slice nosuch in this workspace" {
		t.Fatalf("code=%d err=%q want exit 3 with the no-slice message", code, errMsg)
	}
	if _, err := os.Stat(f.jsonlPath()); !os.IsNotExist(err) {
		t.Fatalf("the refused outcome created the file: %v", err)
	}
}

// TestPlacarOutcomeValidation: the vocabulary, the shape and the --ref bound
// exit 2 (decision 4).
func TestPlacarOutcomeValidation(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"bad vocabulary", []string{"outcome", "s1", "shipped"}, "placar outcome: unknown outcome 'shipped' (want merged, reverted, ci-broken or retrabalho)"},
		{"missing slice", []string{"outcome"}, outcomeUsage},
		{"missing outcome", []string{"outcome", "s1"}, outcomeUsage},
		{"ref without value", []string{"outcome", "s1", "merged", "--ref"}, "placar outcome: --ref expects a value"},
		{"extra argument", []string{"outcome", "s1", "merged", "extra"}, outcomeUsage},
		{"ref over the bound", []string{"outcome", "s1", "merged", "--ref", strings.Repeat("r", maxRefBytes+1)}, "placar outcome: --ref is over 200 bytes"},
		{"ref with a line break", []string{"outcome", "s1", "merged", "--ref", "a\nb"}, "placar outcome: --ref must not contain a line break"},
	} {
		code, _, _, errMsg := runCmdFull(t, f, tc.args...)
		if code != 2 || errMsg != tc.want {
			t.Errorf("%s: code=%d err=%q want exit 2 %q", tc.name, code, errMsg, tc.want)
		}
	}
}

// TestPlacarJSONLRefusesSymlinkAndOversize: a symlinked or over-bound
// scoreboard file is an exit-4 refusal without writing (decision 5): neither
// the target nor the file itself changes.
func TestPlacarJSONLRefusesSymlinkAndOversize(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s943a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	outside := filepath.Join(f.root, "outside.jsonl")
	if err := os.WriteFile(outside, []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.jsonlPath()); err != nil {
		t.Fatal(err)
	}
	code, _, _, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 4 || !strings.Contains(errMsg, "not a regular file") {
		t.Fatalf("symlink: code=%d err=%q want exit 4 without writing", code, errMsg)
	}
	raw, err := os.ReadFile(outside)
	if err != nil || string(raw) != "keep me\n" {
		t.Fatalf("the symlink target changed: %q err=%v", raw, err)
	}
	info, err := os.Lstat(f.jsonlPath())
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced: %v", err)
	}

	f2 := newFixture(t)
	f2.dispatch("s943b-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	big := strings.Repeat("x", maxJSONLBytes+1)
	if err := os.MkdirAll(filepath.Dir(f2.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2.jsonlPath(), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, _, errMsg = runCmdFull(t, f2, "--jsonl")
	if code != 4 || !strings.Contains(errMsg, "4 MiB") {
		t.Fatalf("oversize: code=%d err=%q want exit 4 without writing", code, errMsg)
	}
	raw, err = os.ReadFile(f2.jsonlPath())
	if err != nil || string(raw) != big {
		t.Fatalf("the oversize file changed: len=%d err=%v", len(raw), err)
	}
}

// TestPlacarJSONLKeepsInvalidLine: an invalid JSON line is kept as it is and
// warned on stderr; the valid records and the new record coexist with it.
func TestPlacarJSONLKeepsInvalidLine(t *testing.T) {
	f := newFixture(t)
	invalid := `{"project":"proj","slice":"broken"`
	other := `{"date":"2026-11-01","project":"proj","slice":"other","type":"docs","model":"m","harness":"claude","minutes":null,"rounds":1,"first_review":null,"outcome":null,"outcome_ref":null,"updated_at":"2026-11-02T00:00:00Z"}`
	if err := os.MkdirAll(filepath.Dir(f.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.jsonlPath(), []byte(invalid+"\n"+other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch("s944a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, _, stderr, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	if !strings.Contains(stderr, "line 1: invalid JSON, kept as is") {
		t.Errorf("stderr=%q want the invalid-line warning", stderr)
	}
	raw, err := os.ReadFile(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines=%d want 3: %q", len(lines), string(raw))
	}
	if lines[0] != invalid {
		t.Errorf("the invalid line changed:\ngot  %s\nwant %s", lines[0], invalid)
	}
	if lines[1] != other {
		t.Errorf("the valid record changed:\ngot  %s\nwant %s", lines[1], other)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["slice"] != "s944a" {
		t.Errorf("the new record=%v", rec)
	}
}

// TestPlacarJSONLMode0600: the atomic rewrite ends at mode 0600 even over an
// existing file with a looser mode — the direct-write path would keep the old
// mode (decision 5; Unix).
func TestPlacarJSONLMode0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not asserted on Windows")
	}
	f := newFixture(t)
	f.dispatch("s945a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	if err := os.MkdirAll(filepath.Dir(f.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.jsonlPath(), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.jsonlPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, _, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	info, err := os.Stat(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode=%v want 0600", info.Mode().Perm())
	}
}

// TestPlacarJSONLOutput: the table goes to stdout and the written-record
// count to stderr, with the exact line of decision 3.
func TestPlacarJSONLOutput(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s946a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, out, stderr, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	if !strings.HasPrefix(out, tableHeader+"\n") {
		t.Errorf("stdout=%q want the table", out)
	}
	want := fmt.Sprintf("placar: wrote 1 record(s) to %s\n", f.jsonlPath())
	if stderr != want {
		t.Errorf("stderr=%q want %q", stderr, want)
	}
}

// TestPlacarJSONLExclusiveWithJSON: --json and --jsonl together exit 2.
func TestPlacarJSONLExclusiveWithJSON(t *testing.T) {
	f := newFixture(t)
	code, _, _, errMsg := runCmdFull(t, f, "--json", "--jsonl")
	if code != 2 || errMsg != "placar: --json and --jsonl are exclusive" {
		t.Fatalf("code=%d err=%q want exit 2 with the exclusivity message", code, errMsg)
	}
}

// The review fix tests (SOH-584 fatia 2, s584a-rev F1..F4): every line is
// kept byte for byte, the whole transaction runs under the scoreboard lock,
// an over-limit content is refused before the temporary file, and the
// atomicity of the write is proven with an injected failure.

// TestPlacarJSONLKeepsEveryByteAsWritten (review F1): the rewrite keeps every
// line as written — a BOM line, a CRLF record, a whitespace-only line,
// invalid UTF-8 bytes and a blank line all survive byte for byte; the invalid
// lines are warned and numbered on stderr, and the appended record follows
// the untouched seed.
func TestPlacarJSONLKeepsEveryByteAsWritten(t *testing.T) {
	f := newFixture(t)
	valid := `{"date":"2026-11-01","project":"proj","slice":"crlf","type":"docs","model":"m","harness":"claude","minutes":null,"rounds":1,"first_review":null,"outcome":null,"outcome_ref":null,"updated_at":"2026-11-02T00:00:00Z"}`
	seed := []byte(
		"\xef\xbb\xbf{\"project\":\"proj\",\"slice\":\"bom\"}\n" + // a BOM line: invalid, kept
			valid + "\r\n" + // a CRLF record: kept with its carriage return
			"   \t \n" + // a whitespace-only line: structural, kept
			"\xff\xba\xad\n" + // invalid UTF-8 bytes: kept as written
			"\n") // a blank line: structural, kept
	if err := os.MkdirAll(filepath.Dir(f.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.jsonlPath(), seed, 0o600); err != nil {
		t.Fatal(err)
	}
	// Phase 1: no dispatches, so nothing is appended: the file must come
	// back byte for byte, with the two invalid lines warned by number.
	code, _, stderr, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	raw, err := os.ReadFile(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, seed) {
		t.Errorf("the rewrite changed the bytes:\ngot  %x\nwant %x", raw, seed)
	}
	for _, want := range []string{"line 1: invalid JSON, kept as is", "line 4: invalid JSON, kept as is"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr=%q want the warning %q", stderr, want)
		}
	}
	// Phase 2: one dispatched record is appended; every seeded line is
	// still kept as written.
	f.dispatch("s947a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "m", "effort": ""})
	code, _, _, errMsg = runCmdFull(t, f, "--jsonl")
	if code != 0 || errMsg != "" {
		t.Fatalf("jsonl code=%d err=%q", code, errMsg)
	}
	raw, err = os.ReadFile(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, seed) {
		t.Errorf("the seeded lines changed:\ngot  %q\nwant %q", raw, seed)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw[len(seed):]), &rec); err != nil {
		t.Fatalf("the appended record %q: %v", raw[len(seed):], err)
	}
	if rec["slice"] != "s947a" {
		t.Errorf("the new record=%v", rec)
	}
}

// TestPlacarScoreboardLockCoversTheTransaction (review F2): the lock is taken
// before the read and held through the change — a second acquisition from
// inside the transaction is busy — and released after it.
func TestPlacarScoreboardLockCoversTheTransaction(t *testing.T) {
	f := newFixture(t)
	lock := scoreboardLockPath(f.jsonlPath())
	if _, err := scoreboardTransaction(f.jsonlPath(), func(l *jsonlLoad) error {
		if unexpected, lockErr := core.TryLockPath(lock); !errors.Is(lockErr, core.ErrWorkerLifecycleBusy) {
			t.Errorf("the transaction lock does not cover the change: a second acquisition returned %v", lockErr)
			if unexpected != nil {
				unexpected()
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("transaction: %v", err)
	}
	// After the transaction the lock is free again.
	unlock, err := core.TryLockPath(lock)
	if err != nil {
		t.Fatalf("the lock was not released after the transaction: %v", err)
	}
	unlock()
}

// TestPlacarConcurrentTransactionsKeepEveryRecord (review F2): eight
// goroutines appending a unique record through the transaction, ten rounds,
// keep every record — no two writers interleave a read with the other's
// write. The review probe's forced order (both loads before both writes) is
// exactly what the lock forbids: with it, only serialized transactions run.
func TestPlacarConcurrentTransactionsKeepEveryRecord(t *testing.T) {
	f := newFixture(t)
	const goroutines, rounds = 8, 10
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				slice := fmt.Sprintf("s948g%d-r%d", g, r)
				if _, err := scoreboardTransaction(f.jsonlPath(), func(l *jsonlLoad) error {
					appendRecord(l, row{Project: "proj", Slice: slice}, "merged", "", platform.Now())
					return nil
				}); err != nil {
					t.Errorf("round %d of goroutine %d: %v", r, g, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	recs := readJSONLRecords(t, f.jsonlPath())
	if len(recs) != goroutines*rounds {
		t.Fatalf("records=%d want %d: concurrent transactions lost records", len(recs), goroutines*rounds)
	}
	seen := map[string]bool{}
	for _, r := range recs {
		s, _ := r["slice"].(string)
		if seen[s] {
			t.Errorf("duplicate record %q", s)
		}
		seen[s] = true
		if r["outcome"] != "merged" {
			t.Errorf("record %q outcome=%v want merged", s, r["outcome"])
		}
	}
}

// TestPlacarScoreboardBusyLockRefuses (review F2): while another writer holds
// the lock, both placar --jsonl and placar outcome retry for the window and
// then exit 4 with the fixed message, without writing and without leaving a
// temporary file.
func TestPlacarScoreboardBusyLockRefuses(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s949a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "m", "effort": ""})
	unlock, err := core.TryLockPath(scoreboardLockPath(f.jsonlPath()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	oldWindow := scoreboardLockRetry
	scoreboardLockRetry = 150 * time.Millisecond
	t.Cleanup(func() { scoreboardLockRetry = oldWindow })
	want := "placar: another placar write holds " + scoreboardLockPath(f.jsonlPath()) + "; try again"
	for _, args := range [][]string{{"--jsonl"}, {"outcome", "s949a", "merged"}} {
		code, _, _, errMsg := runCmdFull(t, f, args...)
		if code != 4 || errMsg != want {
			t.Errorf("%v: code=%d err=%q want exit 4 %q", args, code, errMsg, want)
		}
	}
	if _, err := os.Stat(f.jsonlPath()); !os.IsNotExist(err) {
		t.Fatalf("the refused writes created the file: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(f.jsonlPath()))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".placar.jsonl-") {
			t.Errorf("the refused write left a temporary file: %s", e.Name())
		}
	}
}

// TestPlacarJSONLRefusesOverLimitWrite (review F3): a write whose serialized
// content passes the 4 MiB bound is refused with exit 4 and the fixed message
// before the temporary file is created: the destination keeps its bytes and
// no temporary file is left behind.
func TestPlacarJSONLRefusesOverLimitWrite(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s950a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "m", "effort": ""})
	// An invalid line kept as is brings the file close to the bound; the
	// appended record would pass it (the review probe's fixture).
	before := strings.Repeat("x", maxJSONLBytes-2) + "\n"
	if err := os.MkdirAll(filepath.Dir(f.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.jsonlPath(), []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, _, errMsg := runCmdFull(t, f, "--jsonl")
	want := "placar: " + f.jsonlPath() + " would exceed 4 MiB; trim it before writing"
	if code != 4 || errMsg != want {
		t.Fatalf("code=%d err=%q want exit 4 %q", code, errMsg, want)
	}
	raw, err := os.ReadFile(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != before {
		t.Errorf("the refused write changed the file: len=%d want %d", len(raw), len(before))
	}
	entries, err := os.ReadDir(filepath.Dir(f.jsonlPath()))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".placar.jsonl-") {
			t.Errorf("the refused write left a temporary file: %s", e.Name())
		}
	}
}

// TestPlacarJSONLAtomicWriteInjectsFailureBeforeRename (review F4): a failure
// injected between the temporary write and the rename leaves the destination
// with its previous bytes and no temporary file in the directory. The direct-
// write mutant (os.WriteFile plus Chmod) fails here: it never reaches the
// injection point and the destination changes.
func TestPlacarJSONLAtomicWriteInjectsFailureBeforeRename(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s951a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "m", "effort": ""})
	original := `{"project":"proj","slice":"old","outcome":"merged"}` + "\n"
	if err := os.MkdirAll(filepath.Dir(f.jsonlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.jsonlPath(), []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	realRename := renameScoreboard
	renameScoreboard = func(string, string) error { return errors.New("injected failure before the rename") }
	t.Cleanup(func() { renameScoreboard = realRename })
	code, _, _, errMsg := runCmdFull(t, f, "--jsonl")
	if code != 4 || !strings.Contains(errMsg, "cannot write") {
		t.Fatalf("code=%d err=%q want exit 4 cannot-write", code, errMsg)
	}
	raw, err := os.ReadFile(f.jsonlPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != original {
		t.Errorf("the destination changed after the injected failure:\ngot  %q\nwant %q", raw, original)
	}
	entries, err := os.ReadDir(filepath.Dir(f.jsonlPath()))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".placar.jsonl-") {
			t.Errorf("the failed write left a temporary file: %s", e.Name())
		}
	}
}

// Updating one record rewrites only its own line: the neighbouring records,
// a blank line and an invalid trailing line keep their bytes, for outcome
// and for --jsonl (SOH-584 fatia 2, second review F1).
func TestPlacarUpdateRewritesOnlyTheRecordLine(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s950a-impl", "20261201T100000", "Type: backend\n", map[string]any{"role": "implementer"})
	project := filepath.Base(f.root)
	recB := `{"project":"` + project + `","slice":"s950b","outcome":"merged"}`
	recC := `{"project":"` + project + `","slice":"s950c","outcome":null}`
	recA := `{"project":"` + project + `","slice":"s950a","outcome":null}`
	original := recA + "\n" + recB + "\n\n" + recC + "\n" + "{not json\n"
	if err := os.WriteFile(f.jsonlPath(), []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"outcome", "s950a", "merged"}, {"--jsonl"}} {
		code, _, _, errMsg := runCmdFull(t, f, args...)
		if code != 0 || errMsg != "" {
			t.Fatalf("%v: code=%d err=%q", args, code, errMsg)
		}
		raw, err := os.ReadFile(f.jsonlPath())
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		if len(lines) != 6 || lines[1] != recB || lines[2] != "" || lines[3] != recC || lines[4] != "{not json" || lines[5] != "" {
			t.Fatalf("%v: neighbours changed:\n%s", args, raw)
		}
		if !strings.Contains(lines[0], `"slice":"s950a"`) || !strings.Contains(lines[0], `"outcome":"merged"`) {
			t.Fatalf("%v: first line is not the updated s950a record: %q", args, lines[0])
		}
	}
}
