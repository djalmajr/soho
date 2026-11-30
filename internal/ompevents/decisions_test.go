package ompevents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	decisionTestGen     = "b731418f1b17e63ad4dfe5fb1c0b9f0d"
	decisionTestSession = "01a22091-b393-709e-9dec-948c20d4ab2b"
	decisionTestCall    = "9f2c1a3d4e5b6078899aabbccddeeff0"
	decisionTestPID     = int64(85520)
)

func TestDecisionAssetBytesMatchTemplate(t *testing.T) {
	packaged, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", DecisionAsset))
	if err != nil {
		t.Fatal(err)
	}
	if string(packaged) != DecisionBytes {
		t.Fatal("compiled decision asset does not match its versioned template")
	}
}

func TestMaterializeDecisionCoreReplacesExactTokens(t *testing.T) {
	state := t.TempDir()
	observer, eventFile, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if generation == "" {
		t.Fatal("no generation")
	}
	if _, err := MaterializeDecisionCore(nil, state, generation); err == nil {
		t.Fatal("empty decision template was accepted")
	}
	path, err := MaterializeDecisionCore([]byte(DecisionBytes), state, generation)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(filepath.Dir(observer), DecisionAsset) {
		t.Fatalf("decision path=%q", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{"__SOHO_DECISION_FILE__", "__SOHO_GENERATION__", "__SOHO_TERMINAL_EXPR__", "__SOHO_TERMINAL_GUARD__"} {
		if strings.Contains(string(body), stale) {
			t.Fatalf("unreplaced token %s", stale)
		}
	}
	if !strings.Contains(string(body), strconv.Quote(DecisionsPath(state, generation))) ||
		!strings.Contains(string(body), strconv.Quote(generation)) {
		t.Fatalf("decision asset does not bind its own generation: %q", body)
	}
	// The observer and event file are not touched by this materialization.
	if _, err := os.Stat(observer); err != nil {
		t.Fatalf("observer changed: %v", err)
	}
	if _, err := os.Stat(eventFile); err != nil {
		t.Fatalf("event file changed: %v", err)
	}
}

func decisionLine(kind string, extra string) string {
	base := map[string]any{"v": 1, "type": kind, "pid": decisionTestPID,
		"session": decisionTestSession, "terminal": "t7", "generation": decisionTestGen,
		"ts": int64(1795842754258), "tool": "write", "call": decisionTestCall}
	if extra != "" {
		var fields map[string]any
		_ = json.Unmarshal([]byte(extra), &fields)
		for key, value := range fields {
			base[key] = value
		}
	}
	body, _ := json.Marshal(base)
	return string(body) + "\n"
}

func TestParseDecisionFactsStrictShape(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		valid bool
	}{
		{"request", decisionLine("approval_requested", `{"mode":"always-ask"}`), true},
		{"resolved", decisionLine("approval_resolved", `{"approved":false}`), true},
		{"unknown field", decisionLine("approval_requested", `{"mode":"always-ask","reason":"denied by user"}`), false},
		{"raw call id", decisionLine("approval_requested", `{"mode":"always-ask","toolCallId":"abc"}`), false},
		{"request without mode", decisionLine("approval_requested", ""), false},
		{"request with approved", decisionLine("approval_requested", `{"mode":"write","approved":true}`), false},
		{"resolved with mode", decisionLine("approval_resolved", `{"approved":true,"mode":"write"}`), false},
		{"bad mode", decisionLine("approval_requested", `{"mode":"prompt"}`), false},
		{"bad tool", decisionLine("approval_requested", `{"mode":"write","tool":"custom.mcp.tool"}`), false},
		{"bad call", decisionLine("approval_requested", `{"mode":"write","call":"ABC"}`), false},
		{"wrong version", decisionLine("approval_requested", `{"v":2,"mode":"write"}`), false},
		{"string pid", decisionLine("approval_requested", `{"pid":"85520","mode":"write"}`), false},
		{"unknown type", decisionLine("auto_retry_start", ""), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts, ok := ParseDecisions([]byte(tc.line))
			if ok != tc.valid || (tc.valid && len(facts) != 1) {
				t.Fatalf("facts=%#v ok=%v want=%v", facts, ok, tc.valid)
			}
		})
	}
	if _, ok := ParseDecisions([]byte(strings.TrimSuffix(decisionLine("approval_requested", `{"mode":"write"}`), "\n"))); ok {
		t.Fatal("missing final newline was accepted")
	}
	if _, ok := ParseDecisions([]byte(strings.Repeat("x", DecisionMaxRecordSize) + "\n")); ok {
		t.Fatal("oversized record was accepted")
	}
	if _, ok := ParseDecisions([]byte(strings.Repeat("x", DecisionDataLimit+1))); ok {
		t.Fatal("saturated sidecar was accepted")
	}
	if facts, ok := ParseDecisions(nil); !ok || len(facts) != 0 {
		t.Fatalf("empty sidecar facts=%#v ok=%v", facts, ok)
	}
}

func writeDecisionSidecar(t *testing.T, state, generation, body string) string {
	t.Helper()
	path := DecisionsPath(state, generation)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadDecisionFactsFailClosed(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	good := decisionLine("approval_requested", `{"mode":"write"}`)
	writeDecisionSidecar(t, state, decisionTestGen, good)
	if facts, ok := ReadDecisions(context.Background(), state, decisionTestGen); !ok || len(facts) != 1 {
		t.Fatalf("facts=%#v ok=%v", facts, ok)
	}
	path := DecisionsPath(state, decisionTestGen)
	if err := os.WriteFile(path, []byte(strings.TrimSuffix(good, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadDecisions(context.Background(), state, decisionTestGen); ok {
		t.Fatal("partial tail was accepted")
	}
	target := filepath.Join(state, "foreign.jsonl")
	if err := os.WriteFile(target, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadDecisions(context.Background(), state, decisionTestGen); ok {
		t.Fatal("symlinked sidecar was accepted")
	}
	emptyGen := "11111111111111111111111111111111"
	if err := os.MkdirAll(filepath.Join(state, "omp-events", emptyGen), 0o700); err != nil {
		t.Fatal(err)
	}
	if facts, ok := ReadDecisions(context.Background(), state, emptyGen); !ok || len(facts) != 0 {
		t.Fatalf("absent sidecar in a proven generation facts=%#v ok=%v", facts, ok)
	}
	if _, ok := ReadDecisions(context.Background(), state, "22222222222222222222222222222222"); ok {
		t.Fatal("absent sidecar in an unproven generation was accepted")
	}
}

func TestPendingApprovalRequiresExactLaunchAndMatchingPair(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	expected := DecisionExpectation{Generation: decisionTestGen, Terminal: "t7",
		Session: decisionTestSession, PID: decisionTestPID}
	request := decisionLine("approval_requested", `{"mode":"write"}`)
	writeDecisionSidecar(t, state, decisionTestGen, request)
	tool, pending, known := PendingApproval(context.Background(), state, decisionTestGen, expected)
	if !pending || !known || tool != "write" {
		t.Fatalf("tool=%q pending=%v known=%v", tool, pending, known)
	}
	writeDecisionSidecar(t, state, decisionTestGen, request+decisionLine("approval_resolved", `{"approved":true}`))
	if _, pending, known := PendingApproval(context.Background(), state, decisionTestGen, expected); !known || pending {
		t.Fatalf("matching resolution did not end the fact: pending=%v known=%v", pending, known)
	}
	writeDecisionSidecar(t, state, decisionTestGen, request+request)
	if _, _, known := PendingApproval(context.Background(), state, decisionTestGen, expected); known {
		t.Fatal("duplicate request was treated as known")
	}
	writeDecisionSidecar(t, state, decisionTestGen, decisionLine("approval_resolved", `{"approved":true}`))
	if _, pending, known := PendingApproval(context.Background(), state, decisionTestGen, expected); known || pending {
		t.Fatalf("unpaired resolution proved absence: pending=%v known=%v", pending, known)
	}
	// Keep an unmatched request on disk so a foreign identity must be ignored.
	writeDecisionSidecar(t, state, decisionTestGen, request)
	for _, foreign := range []DecisionExpectation{
		{Generation: "11111111111111111111111111111111", Terminal: "t7", Session: decisionTestSession, PID: decisionTestPID},
		{Generation: decisionTestGen, Terminal: "t8", Session: decisionTestSession, PID: decisionTestPID},
		{Generation: decisionTestGen, Terminal: "t7", Session: "01a21f47-1b84-74f3-b8d8-e034e5987ae9", PID: decisionTestPID},
		{Generation: decisionTestGen, Terminal: "t7", Session: decisionTestSession, PID: 1},
	} {
		if _, pending, known := PendingApproval(context.Background(), state, decisionTestGen, foreign); known || pending {
			t.Fatalf("foreign identity proved a fact: %#v pending=%v known=%v", foreign, pending, known)
		}
	}
}

func TestDecisionAssetProjectsNativeEventNamesAndTrueAppend(t *testing.T) {
	text := DecisionBytes
	for _, want := range []string{
		`"tool_" + type !== event.type`,
		`O_NONBLOCK`,
		`info.isFile()`,
		`Buffer.from(JSON.stringify(record) + "\n", "utf8")`,
		`writeSync(fd, buffer, 0, buffer.length, null)`,
		`buffer.length > MAX_RECORD`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("shipped decision asset is missing %q", want)
		}
	}
	for _, stale := range []string{`writeSync(fd, buffer, offset`, `if (!event || type !== event.type)`, `line.length > MAX_RECORD`} {
		if strings.Contains(text, stale) {
			t.Fatalf("shipped decision asset still contains %q", stale)
		}
	}
}

func TestParseDecisionFactsRefusesDuplicateKeys(t *testing.T) {
	line := decisionLine("approval_requested", `{"mode":"write"}`)
	mixed := strings.Replace(line, `"tool":"write"`, `"tool":"write","tool":"bash"`, 1)
	if mixed == line {
		t.Fatal("fixture missing tool field")
	}
	if facts, ok := ParseDecisions([]byte(mixed)); ok || len(facts) != 0 {
		t.Fatalf("duplicate key accepted: facts=%#v ok=%v", facts, ok)
	}
}

func TestPendingApprovalPairsOnlyInOrder(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	expected := DecisionExpectation{Generation: decisionTestGen, Terminal: "t7",
		Session: decisionTestSession, PID: decisionTestPID}
	request := decisionLine("approval_requested", `{"mode":"write"}`)
	resolution := decisionLine("approval_resolved", `{"approved":true}`)

	t.Run("early resolution does not close a later request", func(t *testing.T) {
		writeDecisionSidecar(t, state, decisionTestGen, resolution+request)
		tool, pending, known := PendingApproval(context.Background(), state, decisionTestGen, expected)
		if tool != "write" || !pending || !known {
			t.Fatalf("tool=%q pending=%v known=%v", tool, pending, known)
		}
	})
	t.Run("mismatched tool is unknown", func(t *testing.T) {
		otherTool := strings.Replace(resolution, `"tool":"write"`, `"tool":"bash"`, 1)
		writeDecisionSidecar(t, state, decisionTestGen, request+otherTool)
		if _, _, known := PendingApproval(context.Background(), state, decisionTestGen, expected); known {
			t.Fatal("mismatched tool claimed known closure")
		}
	})
	t.Run("contradictory resolution is unknown", func(t *testing.T) {
		deny := strings.Replace(resolution, `"approved":true`, `"approved":false`, 1)
		writeDecisionSidecar(t, state, decisionTestGen, request+resolution+deny)
		if _, _, known := PendingApproval(context.Background(), state, decisionTestGen, expected); known {
			t.Fatal("contradictory resolution claimed known closure")
		}
	})
	t.Run("duplicate resolution is unknown", func(t *testing.T) {
		writeDecisionSidecar(t, state, decisionTestGen, request+resolution+resolution)
		if _, _, known := PendingApproval(context.Background(), state, decisionTestGen, expected); known {
			t.Fatal("duplicate resolution claimed known closure")
		}
	})
}

func TestReadDecisionFactsRefusesSymlinkedGeneration(t *testing.T) {
	state := t.TempDir()
	outside := filepath.Join(state, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	genPath := filepath.Join(state, "omp-events", decisionTestGen)
	if err := os.MkdirAll(filepath.Dir(genPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, genPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadDecisions(context.Background(), state, decisionTestGen); ok {
		t.Fatal("symlinked generation was read")
	}
}

func decisionLineWithIdentity(kind, session, terminal, extra string) string {
	base := map[string]any{"v": 1, "type": kind, "pid": decisionTestPID,
		"session": session, "terminal": terminal, "generation": decisionTestGen,
		"ts": int64(1795842754258), "tool": "web", "call": decisionTestCall}
	var fields map[string]any
	_ = json.Unmarshal([]byte(extra), &fields)
	for key, value := range fields {
		base[key] = value
	}
	body, _ := json.Marshal(base)
	return string(body) + "\n"
}

func TestDecisionSaturationBoundaryIsUnknown(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	base := decisionLineWithIdentity("approval_requested", "s", "t7", `{"mode":"yolo"}`)
	var prefix, last string
	found := false
	for n := 1; n < DecisionUnknownThreshold/len(base); n++ {
		candidate := strings.Repeat(base, n)
		remaining := DecisionUnknownThreshold - len(candidate)
		for _, mode := range []string{`{"mode":"yolo"}`, `{"mode":"always-ask"}`} {
			for sessionLen := 1; sessionLen <= 64 && !found; sessionLen++ {
				for terminalLen := 2; terminalLen <= 32 && !found; terminalLen++ {
					line := decisionLineWithIdentity("approval_requested",
						strings.Repeat("s", sessionLen), strings.Repeat("t", terminalLen), mode)
					if len(line) == remaining {
						prefix, last, found = candidate, line, true
					}
				}
			}
		}
		if found {
			break
		}
	}
	if !found {
		t.Fatal("could not construct an exact threshold fixture")
	}
	if len(last) >= DecisionMaxRecordSize {
		t.Fatalf("boundary line too long: %d", len(last))
	}
	atBoundary := []byte(prefix + last)
	if len(atBoundary) != DecisionUnknownThreshold {
		t.Fatalf("boundary fixture=%d want=%d", len(atBoundary), DecisionUnknownThreshold)
	}
	if facts, ok := ParseDecisions(atBoundary); !ok || len(facts) < 2 {
		t.Fatalf("boundary facts=%d ok=%v", len(facts), ok)
	}
	if _, ok := ParseDecisions(append(atBoundary, []byte(base)...)); ok {
		t.Fatal("oversaturated sidecar parsed as complete")
	}
	state := t.TempDir()
	writeDecisionSidecar(t, state, decisionTestGen, string(atBoundary))
	if _, ok := ReadDecisions(context.Background(), state, decisionTestGen); !ok {
		t.Fatal("reader refused the exact boundary")
	}
	writeDecisionSidecar(t, state, decisionTestGen, string(atBoundary)+base)
	if _, ok := ReadDecisions(context.Background(), state, decisionTestGen); ok {
		t.Fatal("reader accepted an oversaturated sidecar")
	}
}

func TestPendingApprovalNegativeEvidenceIsUnknown(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	expected := DecisionExpectation{Generation: decisionTestGen, Terminal: "t7",
		Session: decisionTestSession, PID: decisionTestPID}
	emptyGen := "11111111111111111111111111111111"
	if err := os.MkdirAll(filepath.Join(state, "omp-events", emptyGen), 0o700); err != nil {
		t.Fatal(err)
	}
	if facts, ok := ReadDecisions(context.Background(), state, emptyGen); !ok || len(facts) != 0 {
		t.Fatalf("raw read lost proven emptiness: facts=%#v ok=%v", facts, ok)
	}
	if _, pending, known := PendingApproval(context.Background(), state, emptyGen, expected); known || pending {
		t.Fatalf("absence proved a decision: pending=%v known=%v", pending, known)
	}
	writeDecisionSidecar(t, state, decisionTestGen, decisionLine("approval_resolved", `{"approved":true}`))
	if _, pending, known := PendingApproval(context.Background(), state, decisionTestGen, expected); known || pending {
		t.Fatalf("stray resolution proved a decision: pending=%v known=%v", pending, known)
	}
	request := decisionLine("approval_requested", `{"mode":"write"}`)
	deny := decisionLine("approval_resolved", `{"approved":false}`)
	writeDecisionSidecar(t, state, decisionTestGen, request+deny)
	tool, pending, known := PendingApproval(context.Background(), state, decisionTestGen, expected)
	if tool != "" || pending || !known {
		t.Fatalf("matched clean denial did not close a known request: tool=%q pending=%v known=%v", tool, pending, known)
	}
}

func TestParseDecisionFactsRefusesNullForbiddenFields(t *testing.T) {
	cases := []string{
		decisionLine("approval_requested", `{"mode":"write","approved":null}`),
		decisionLine("approval_resolved", `{"mode":null,"approved":true}`),
		decisionLine("approval_requested", `{"mode":null}`),
		decisionLine("approval_resolved", `{"approved":null}`),
		decisionLine("approval_requested", `{"pid":null,"mode":"write"}`),
	}
	for _, line := range cases {
		if facts, ok := ParseDecisions([]byte(line)); ok || len(facts) != 0 {
			t.Fatalf("null-forbidden key accepted: %q facts=%#v ok=%v", line, facts, ok)
		}
	}
}

func TestDecisionAssetAnswersOneBoundedModelQuery(t *testing.T) {
	text := DecisionBytes
	for _, want := range []string{
		`"__SOHO_MODEL_REQUEST_FILE__"`,
		`"__SOHO_MODEL_RECEIPT_FILE__"`,
		`O_RDONLY | O_NOFOLLOW | O_NONBLOCK`,
		`O_EXCL`,
		`function publishReceipt(record: Record<string, unknown>, requestId: string): boolean`,
		`Buffer.from(JSON.stringify(record) + "\n", "utf8")`,
		`writeSync(fd, buffer, 0, buffer.length, null)`,
		`let created = false;`,
		`created = true;`,
		`if (created && !published)`,
		`if (!selected) return;`,
		`if (registry && typeof registry.find === "function") entry = registry.find(provider, id);`,
		`if (!entry) return;`,
		`if (!Array.isArray(thinking.efforts) || thinking.efforts.length > 7) return;`,
		`if (!effective) return;`,
		`level === "off" || levels.indexOf(level) >= 0`,
		`getBranch`,
		`"model_change"`,
		`getThinkingLevel`,
		`MODEL_SELECTOR.test(row.model)`,
		`effective: null`,
		`"session_start", "session_switch"`,
		` retireModel(ctx);`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("shipped decision asset is missing %q", want)
		}
	}
	if !strings.Contains(text, "1024") || !strings.Contains(text, "MODEL_SELECTOR") {
		t.Fatal("model query does not enforce the bounded selector shape")
	}
	if strings.Contains(text, `thinking: "reported", effective: null`) {
		t.Fatal("producer still publishes reported with a null effective level")
	}
}

func TestCleanupRemovesOwnedModelLeavesOnly(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	observer, _, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(observer)
	if !WriteLaunchState(context.Background(), state, "worker", LaunchState{Generation: generation, EventFile: filepath.Join(dir, "events.jsonl"), Terminal: "t7"}) {
		t.Fatal("binding was not written")
	}
	for _, name := range []string{ModelRequestFile, ModelReceiptFile, "model-request.json.tmp-0123456789abcdef0123456789abcdef"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	foreign := filepath.Join(dir, "foreign.jsonl")
	if err := os.WriteFile(foreign, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Cleanup(context.Background(), state, "worker", generation) {
		t.Fatal("cleanup removed an unowned foreign leaf")
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	if !Cleanup(context.Background(), state, "worker", generation) {
		t.Fatal("cleanup refused the exact owned model leaves")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("generation kept after cleanup: %v", err)
	}
}
