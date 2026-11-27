package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// ompColdJournalName and ompColdMillisJournalName are announced first-turn
// journals: their timestamps and uuids are the header expectation a cold
// receipt checks. The nonzero-millisecond name is the native canary.
const (
	ompColdJournalName       = "2026-09-29T00-00-00-000Z_01a0ea76-0c00-7400-b091-e3998e515889.jsonl"
	ompColdMillisJournalName = "2026-09-29T00-00-00-946Z_01a0ea76-0fb2-7400-b091-e3998e515889.jsonl"
)

func TestOMPDispatchObservationCallFloor(t *testing.T) {
	now := time.Unix(1, 0)
	oldClock := dispatchCeilingNow
	t.Cleanup(func() { dispatchCeilingNow = oldClock })
	dispatchCeilingNow = func() time.Time { return now }
	for _, tc := range []struct {
		remaining time.Duration
		want      bool
	}{
		{time.Millisecond - time.Nanosecond, false},
		{time.Millisecond, true},
	} {
		call, ok := ompDispatchObservationCall(&dispatchWaitBudget{deadline: now.Add(tc.remaining)})
		if ok != tc.want || call.Timeout != tc.remaining {
			t.Errorf("remaining=%s call=%+v allowed=%t want %t", tc.remaining, call, ok, tc.want)
		}
	}
}

func TestDispatchOMPTranscriptArrival(t *testing.T) {
	probe := filepath.Join(t.TempDir(), "no-follow")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := platform.OpenRegularFileNoFollow(probe)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("OMP journal receipt is unavailable without an atomic no-follow open")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	const pane = "ws:p0a"
	for _, tc := range []struct {
		name, sessionKind, sessionSource, changeFrom, changeTo, probeEvent, fileKind string
		compact                                                                      string
		add                                                                          []string
		wantCode, wantPaneGets, wantStates, wantScreens                              int
		noCheck, rejectAtStart                                                       bool
	}{
		{name: "one fresh user line", add: []string{"metadata", "user"}, wantPaneGets: 2},
		{name: "first user line in a new journal after the turn settles", fileKind: "cold", add: []string{"coldHeader", "user"}, wantPaneGets: 2},
		{name: "first user line in a new journal with nonzero milliseconds", fileKind: "coldMillis", add: []string{"coldHeaderMillis", "user"}, wantPaneGets: 2},
		{name: "user marker before the cold journal header", fileKind: "coldMillis", add: []string{"user", "coldHeaderMillis"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with wrong session id", fileKind: "cold", add: []string{"coldWrongID", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with wrong timestamp", fileKind: "cold", add: []string{"coldWrongTimestamp", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with unsupported version", fileKind: "cold", add: []string{"coldWrongVersion", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal without session header", fileKind: "cold", add: []string{"coldTitleOnly", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with two session headers", fileKind: "cold", add: []string{"coldTwoHeaders", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with unrelated marker", fileKind: "cold", add: []string{"coldHeader", "unrelatedUser"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with marker outside a user record", fileKind: "cold", add: []string{"coldHeader", "metadata"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with duplicate user lines", fileKind: "cold", add: []string{"coldHeader", "user", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with malformed record", fileKind: "cold", add: []string{"coldHeader", "malformed", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with oversize record", fileKind: "cold", add: []string{"coldHeader", "oversize", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal with incomplete user line", fileKind: "cold", add: []string{"coldHeader", "user"}, probeEvent: "partial", wantCode: 15, wantPaneGets: 1},
		{name: "cold journal replaced at same path", fileKind: "cold", add: []string{"coldHeader", "user"}, probeEvent: "replace", wantCode: 15, wantPaneGets: 2},
		{name: "cold journal with changed worker identity", fileKind: "cold", add: []string{"coldHeader", "user"}, changeFrom: `"terminal_id":"term-start"`, changeTo: `"terminal_id":"term-changed"`, wantCode: 15, wantPaneGets: 2},
		{name: "cold journal source changed after send", fileKind: "cold", add: []string{"coldHeader", "user"}, changeFrom: `"source":"herdr:omp"`, changeTo: `"source":"herdr:pi"`, wantCode: 15, wantPaneGets: 2},
		{name: "cold journal roster changed during verification", fileKind: "cold", add: []string{"coldHeader", "user"}, probeEvent: "roster", wantCode: 15, wantPaneGets: 2},
		{name: "cold journal from untrusted session source", fileKind: "cold", sessionSource: "herdr:pi", add: []string{"coldHeader", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "cold journal budget exhausted by preflight", fileKind: "cold", probeEvent: "preflight", wantCode: 10, wantPaneGets: 1},
		{name: "cold journal budget exhausted before verification", fileKind: "cold", add: []string{"coldHeader", "user"}, probeEvent: "before", wantCode: 15, wantPaneGets: 1},
		{name: "cold journal budget exhausted during verification", fileKind: "cold", add: []string{"coldHeader", "user"}, probeEvent: "during", wantCode: 15, wantPaneGets: 2},
		{name: "cold symlink journal", fileKind: "coldsymlink", add: []string{"coldHeader", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "one user line after large retained history", fileKind: "large", add: []string{"user"}, wantPaneGets: 2},
		{name: "one fresh user line after compaction", compact: "success", add: []string{"metadata", "user"}, wantPaneGets: 2},
		{name: "failed compaction never starts receipt", compact: "failed", wantCode: 9},
		{name: "metadata only", add: []string{"metadata"}, wantCode: 15, wantPaneGets: 1},
		{name: "oversized append", add: []string{"oversize", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "incomplete appended user line", add: []string{"user"}, probeEvent: "partial", wantCode: 15, wantPaneGets: 1},
		{name: "budget exhausted by journal preflight", probeEvent: "preflight", wantCode: 10, wantPaneGets: 1},
		{name: "assistant only", add: []string{"assistant"}, wantCode: 15, wantPaneGets: 1},
		{name: "baseline only", wantCode: 15, wantPaneGets: 1},
		{name: "duplicate user lines", add: []string{"user", "user"}, wantCode: 15, wantPaneGets: 1},
		{name: "duplicate during verification", add: []string{"user"}, probeEvent: "duplicate", wantCode: 15, wantPaneGets: 2},
		{name: "journal replaced at same path", add: []string{"user"}, probeEvent: "replace", wantCode: 15, wantPaneGets: 2},
		{name: "changed terminal", add: []string{"user"}, changeFrom: `"terminal_id":"term-start"`, changeTo: `"terminal_id":"term-changed"`, wantCode: 15, wantPaneGets: 2},
		{name: "changed pane", add: []string{"user"}, changeFrom: `"pane_id":"ws:p0a"`, changeTo: `"pane_id":"ws:p0b"`, wantCode: 15, wantPaneGets: 2},
		{name: "changed workspace", add: []string{"user"}, changeFrom: `"workspace_id":"ws"`, changeTo: `"workspace_id":"other"`, wantCode: 15, wantPaneGets: 2},
		{name: "changed agent name", add: []string{"user"}, changeFrom: `"name":"worker"`, changeTo: `"name":"replacement"`, wantCode: 15, wantPaneGets: 2},
		{name: "changed kind", add: []string{"user"}, changeFrom: `"agent":"omp","agent_status"`, changeTo: `"agent":"pi","agent_status"`, wantCode: 15, wantPaneGets: 2},
		{name: "changed journal path", add: []string{"user"}, changeFrom: "session.jsonl", changeTo: "replacement.jsonl", wantCode: 15, wantPaneGets: 2},
		{name: "missing terminal", add: []string{"user"}, changeFrom: `"terminal_id":"term-start"`, changeTo: `"terminal_id":""`, rejectAtStart: true, wantCode: 15, wantPaneGets: 1},
		{name: "wrong workspace at start", add: []string{"user"}, changeFrom: `"workspace_id":"ws"`, changeTo: `"workspace_id":"other"`, rejectAtStart: true, wantCode: 15, wantPaneGets: 1},
		{name: "nonlocal session", sessionKind: "id", add: []string{"user"}, wantCode: 15, wantPaneGets: 1},
		{name: "missing session", sessionKind: "missing", add: []string{"user"}, wantCode: 15, wantPaneGets: 1},
		{name: "relative session path", fileKind: "relative", add: []string{"user"}, wantCode: 15, wantPaneGets: 1},
		{name: "missing session file", fileKind: "absent", wantCode: 15, wantPaneGets: 1},
		{name: "symlink journal", fileKind: "symlink", add: []string{"user"}, wantCode: 15, wantPaneGets: 1},
		{name: "budget exhausted before verification", add: []string{"user"}, probeEvent: "before", wantCode: 15, wantPaneGets: 1},
		{name: "budget exhausted during verification", add: []string{"user"}, probeEvent: "during", wantCode: 15, wantPaneGets: 2},
		{name: "late working state does not prove arrival", probeEvent: "late-state", wantCode: 15, wantPaneGets: 1},
		{name: "late report does not prove arrival", probeEvent: "late-report", wantCode: 15, wantPaneGets: 1},
		{name: "timely report below subprocess floor proves arrival", probeEvent: "sub-ms-report", wantPaneGets: 1},
		{name: "transient state kill cannot retry beyond ceiling", probeEvent: "retry", wantCode: 15, wantPaneGets: 1},
		{name: "submillisecond state budget skips launch", probeEvent: "sub-ms", wantCode: 15, wantPaneGets: 1},
		{name: "submillisecond raw identity budget skips launch", add: []string{"user"}, probeEvent: "sub-ms-identity", wantCode: 15, wantPaneGets: 1},
		{name: "submillisecond diagnostic budget keeps proved receipt", add: []string{"user"}, probeEvent: "sub-ms-diagnostic", wantPaneGets: 2},
		{name: "fallback auth state expiry skips remaining reads", probeEvent: "fallback-auth", wantCode: 15, wantPaneGets: 1, wantStates: 3, wantScreens: 1},
		{name: "fallback screen expiry skips state read", probeEvent: "fallback-screen", wantCode: 15, wantPaneGets: 1, wantStates: 3, wantScreens: 2},
		{name: "fallback submillisecond screen budget skips launch", probeEvent: "fallback-sub-ms", wantCode: 15, wantPaneGets: 1, wantStates: 3, wantScreens: 1},
		{name: "fallback timely report below subprocess floor proves arrival", probeEvent: "fallback-sub-ms-report", wantPaneGets: 1, wantStates: 2},
		{name: "fallback late working state does not prove arrival", probeEvent: "fallback-state", wantCode: 15, wantPaneGets: 1, wantStates: 4, wantScreens: 2},
		{name: "fallback transient state kill cannot retry beyond ceiling", probeEvent: "fallback-retry", wantCode: 15, wantPaneGets: 1, wantStates: 4, wantScreens: 2},
		{name: "fallback late report does not prove arrival", probeEvent: "fallback-late-report", wantCode: 15, wantPaneGets: 1, wantStates: 4, wantScreens: 2},
		{name: "fallback timely report proves arrival", probeEvent: "fallback-report", wantPaneGets: 1, wantStates: 4, wantScreens: 2},
		{name: "fallback timely working state proves arrival", probeEvent: "fallback-working", wantPaneGets: 1, wantStates: 5, wantScreens: 2},
		{name: "fallback timely provider stop is reported", probeEvent: "fallback-stop", wantCode: 14, wantPaneGets: 1, wantStates: 2, wantScreens: 1},
		{name: "confirmation disabled", add: []string{"user"}, noCheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			session, gate := filepath.Join(tmp, "session.jsonl"), filepath.Join(tmp, "prompt-gate")
			if tc.fileKind == "cold" || tc.fileKind == "coldsymlink" {
				session = filepath.Join(tmp, ompColdJournalName)
			} else if tc.fileKind == "coldMillis" {
				session = filepath.Join(tmp, ompColdMillisJournalName)
			}
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			kind := tc.sessionKind
			if kind == "" {
				kind = "path"
			}
			reportedPath := session
			if tc.fileKind == "relative" {
				reportedPath = filepath.Join("..", filepath.Base(tmp), filepath.Base(session))
			}
			source := tc.sessionSource
			if source == "" {
				source = "herdr:omp"
			}
			sessionRecord := fmt.Sprintf(`{"kind":%q,"source":%q,"value":%q}`, kind, source, reportedPath)
			if kind == "missing" {
				sessionRecord = "null"
			}
			raw := fmt.Sprintf(`{"result":{"agent":{"name":"worker","pane_id":%q,"workspace_id":"ws","terminal_id":"term-start","agent":"omp","agent_status":"idle","state_change_seq":1,"agent_session":%s}}}`, pane, sessionRecord)
			recheck := raw
			if tc.changeFrom != "" {
				recheck = strings.Replace(raw, tc.changeFrom, tc.changeTo, 1)
				if recheck == raw {
					t.Fatal("fixture did not change the worker record")
				}
				if tc.rejectAtStart {
					raw = recheck
				}
			}
			paneGet := []string{"agent", "get", pane}
			rules := []fakecli.Rule{
				{Argv: paneGet, Call: 1, Stdout: raw},
				{Argv: paneGet, Stdout: recheck},
				{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, WaitFile: gate, Stdout: `{"result":{"submitted":true}}`},
			}
			stateGet := []string{"agent", "get", "worker"}
			visibleRead := []string{"agent", "read", "worker", "--source", "visible"}
			if strings.HasPrefix(tc.probeEvent, "fallback-") {
				rules = append(rules,
					fakecli.Rule{Argv: stateGet, Call: 3, Stdout: compactStateJSON("idle", 2)},
					fakecli.Rule{Argv: stateGet, Call: 4, Stdout: compactStateJSON("idle", 2)},
				)
				switch tc.probeEvent {
				case "fallback-stop":
					rules = append(rules, fakecli.Rule{Argv: visibleRead, Call: 2, Stdout: "■ Server connection could not be restored"})
				case "fallback-report", "fallback-late-report":
					rules = append(rules, fakecli.Rule{Argv: stateGet, Call: 5, Stdout: compactStateJSON("idle", 2)})
				case "fallback-retry":
					rules = append(rules,
						fakecli.Rule{Argv: stateGet, Call: 5, Code: 137},
						fakecli.Rule{Argv: stateGet, Call: 6, Stdout: compactStateJSON("working", 3)},
					)
				default:
					rules = append(rules,
						fakecli.Rule{Argv: stateGet, Call: 5, Stdout: compactStateJSON("working", 3)},
						fakecli.Rule{Argv: stateGet, Call: 6, Stdout: compactStateJSON("working", 3)},
					)
				}
			}
			switch tc.probeEvent {
			case "late-state", "sub-ms":
				rules = append(rules, fakecli.Rule{Argv: stateGet, Call: 2, Stdout: compactStateJSON("working", 2)})
			case "retry":
				rules = append(rules,
					fakecli.Rule{Argv: stateGet, Call: 2, Code: 137},
					fakecli.Rule{Argv: stateGet, Call: 3, Stdout: compactStateJSON("working", 2)},
				)
			}
			if tc.compact != "" {
				after := ompCompactBefore + "\n" + ompCompactDivider + "\n"
				if tc.compact == "failed" {
					after = ompCompactFailed + "\n"
				}
				rules = append(rules,
					fakecli.Rule{Argv: compactReadArgv("worker"), Call: 1, Stdout: ompCompactBefore},
					fakecli.Rule{Argv: compactReadArgv("worker"), Stdout: after},
					fakecli.Rule{Argv: []string{"pane", "send-text", pane, "/compact"}, Stdout: `{"result":{}}`},
					fakecli.Rule{Argv: []string{"pane", "send-keys", pane, "Enter"}, Stdout: `{"result":{}}`},
				)
			}
			base := newDispatchArrivalFixture(t, "idle", 1, 1, "", "0", rules...)
			roster := filepath.Join(base.state, "ws", "agents.tsv")
			body := mustRead(t, roster)
			body = strings.Replace(body, "w0test:p0a\tcodex\t", pane+"\tomp\t", 1)
			if err := os.WriteFile(roster, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.noCheck {
				base.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
			}
			f := &piDispatchFixture{
				dispatchArrivalFixture: base,
				composed:               filepath.Join(base.state, "ws", "briefs", "worker-"+piTranscriptStamp+".md"),
				session:                session, promptGate: gate,
			}
			metadata := `{"type":"model_usage","completion":` + fmt.Sprintf("%q", f.composed) + `}`
			if tc.fileKind == "symlink" || tc.fileKind == "coldsymlink" {
				if err := os.Symlink(filepath.Join(tmp, "target.jsonl"), session); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			if tc.fileKind != "absent" && tc.fileKind != "cold" && tc.fileKind != "coldMillis" && tc.fileKind != "coldsymlink" {
				f.seedSession(t, piTranscriptLine("user", f.composed), metadata)
			}
			if tc.fileKind == "large" {
				file, err := os.OpenFile(session, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				// The retained extent exceeds the old line scanner's cap.
				_, writeErr := file.WriteAt([]byte{'\n'}, (128<<20)-1)
				closeErr := file.Close()
				if writeErr != nil || closeErr != nil {
					t.Fatalf("write retained history: %v, close: %v", writeErr, closeErr)
				}
			}
			if len(tc.add) != 0 {
				lines := make([]string, 0, len(tc.add))
				for _, role := range tc.add {
					if role == "coldHeader" {
						lines = append(lines,
							`{"type":"title","title":"OMP fixture"}`,
							`{"type":"session","version":3,"id":"01a0ea76-0c00-7400-b091-e3998e515889","timestamp":"2026-09-29T00:00:00.000Z"}`,
						)
					} else if role == "coldHeaderMillis" {
						lines = append(lines,
							`{"type":"title","title":"OMP fixture"}`,
							`{"type":"session","version":3,"id":"01a0ea76-0fb2-7400-b091-e3998e515889","timestamp":"2026-09-29T00:00:00.946Z"}`,
						)
					} else if role == "coldWrongID" {
						lines = append(lines,
							`{"type":"title","title":"OMP fixture"}`,
							`{"type":"session","version":3,"id":"00000000-0000-0000-0000-000000000000","timestamp":"2026-09-29T00:00:00.000Z"}`,
						)
					} else if role == "coldWrongTimestamp" {
						lines = append(lines,
							`{"type":"title","title":"OMP fixture"}`,
							`{"type":"session","version":3,"id":"01a0ea76-0c00-7400-b091-e3998e515889","timestamp":"2026-09-29T00:00:00.001Z"}`,
						)
					} else if role == "coldWrongVersion" {
						lines = append(lines,
							`{"type":"title","title":"OMP fixture"}`,
							`{"type":"session","version":2,"id":"01a0ea76-0c00-7400-b091-e3998e515889","timestamp":"2026-09-29T00:00:00.000Z"}`,
						)
					} else if role == "coldTitleOnly" {
						lines = append(lines, `{"type":"title","title":"OMP fixture"}`)
					} else if role == "coldTwoHeaders" {
						lines = append(lines,
							`{"type":"title","title":"OMP fixture"}`,
							`{"type":"session","version":3,"id":"01a0ea76-0c00-7400-b091-e3998e515889","timestamp":"2026-09-29T00:00:00.000Z"}`,
							`{"type":"session","version":3,"id":"01a0ea76-0c00-7400-b091-e3998e515889","timestamp":"2026-09-29T00:00:00.000Z"}`,
						)
					} else if role == "unrelatedUser" {
						lines = append(lines, piTranscriptLine("user", "/unrelated/brief.md"))
					} else if role == "malformed" {
						lines = append(lines, "{broken")
					} else if role == "oversize" {
						lines = append(lines, fmt.Sprintf(`{"type":"model_usage","completion":%q}`, strings.Repeat("x", 1<<20)))
					} else if role == "metadata" {
						lines = append(lines, metadata)
					} else {
						lines = append(lines, piTranscriptLine(role, f.composed))
					}
				}
				appendSessionLine(t, f, strings.Join(lines, "\n"))
			}

			readCalls := func() []fakecli.Call {
				calls, err := fakecli.ReadCalls(filepath.Join(base.bin, "herdr.calls.jsonl"))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return calls
			}
			postSendGet := func(calls []fakecli.Call) bool {
				sent := false
				for _, call := range calls {
					if sent && slices.Equal(call.Argv, []string{"agent", "get", "worker"}) {
						return true
					}
					if len(call.Argv) >= 3 && slices.Equal(call.Argv[:3], []string{"agent", "prompt", "worker"}) {
						sent = true
					}
				}
				return false
			}
			start := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
			// The fixture config sets a one-second check and zero settle.
			ceilingEnd := start.Add(11 * time.Second)
			oldNow, oldCeilingNow := platform.Now, dispatchCeilingNow
			t.Cleanup(func() { platform.Now, dispatchCeilingNow = oldNow, oldCeilingNow })
			platform.Now = func() time.Time {
				if postSendGet(readCalls()) {
					return start.Add(time.Second)
				}
				return start
			}
			verified, preflightChecks, postSendChecks := false, 0, 0
			var postSendStarted time.Time
			writeReport := func() {
				report := filepath.Join(base.state, "ws", "reports", "worker-"+piTranscriptStamp+".md")
				if err := os.WriteFile(report, []byte("fixture report\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			countAfterPrompt := func(calls []fakecli.Call, argv []string) int {
				for i, call := range calls {
					if len(call.Argv) >= 3 && slices.Equal(call.Argv[:3], []string{"agent", "prompt", "worker"}) {
						return countArgv(calls[i+1:], argv)
					}
				}
				return 0
			}
			dispatchCeilingNow = func() time.Time {
				switch tc.probeEvent {
				case "fallback-auth", "fallback-screen", "fallback-state":
					calls := readCalls()
					if tc.probeEvent == "fallback-auth" && countAfterPrompt(calls, stateGet) >= 3 ||
						tc.probeEvent == "fallback-screen" && countAfterPrompt(calls, visibleRead) >= 2 ||
						tc.probeEvent == "fallback-state" && countAfterPrompt(calls, stateGet) >= 4 {
						return ceilingEnd
					}
				case "fallback-retry":
					if countAfterPrompt(readCalls(), visibleRead) >= 2 {
						if postSendStarted.IsZero() {
							postSendStarted = time.Now()
						}
						return ceilingEnd.Add(time.Since(postSendStarted) - 750*time.Millisecond)
					}
				case "fallback-sub-ms":
					if countAfterPrompt(readCalls(), stateGet) >= 3 {
						postSendChecks++
						if postSendChecks >= 4 {
							return ceilingEnd
						}
						if postSendChecks == 3 {
							return ceilingEnd.Add(-500 * time.Microsecond)
						}
					}
				case "fallback-sub-ms-report":
					if countAfterPrompt(readCalls(), stateGet) >= 2 {
						postSendChecks++
						if postSendChecks == 2 {
							writeReport()
						}
						if postSendChecks >= 2 {
							return ceilingEnd.Add(-500 * time.Microsecond)
						}
					}
				case "fallback-report", "fallback-late-report":
					if countAfterPrompt(readCalls(), stateGet) >= 4 {
						postSendChecks++
						// Stage a report between the last state check and report lookup.
						if postSendChecks == 2 {
							writeReport()
						}
						if tc.probeEvent == "fallback-late-report" && postSendChecks >= 3 {
							return ceilingEnd
						}
					}
				case "retry":
					if countDispatchCalls(readCalls(), "prompt") != 0 {
						if postSendStarted.IsZero() {
							postSendStarted = time.Now()
						}
						return ceilingEnd.Add(time.Since(postSendStarted) - 750*time.Millisecond)
					}
				case "late-report", "sub-ms", "sub-ms-report":
					if countDispatchCalls(readCalls(), "prompt") != 0 {
						postSendChecks++
						expireAt := 4
						if tc.probeEvent == "sub-ms-report" {
							expireAt = 5
						}
						if postSendChecks >= expireAt {
							return ceilingEnd
						}
						if tc.probeEvent == "late-report" && postSendChecks == 3 ||
							tc.probeEvent == "sub-ms-report" && postSendChecks == 1 {
							writeReport()
						}
						if tc.probeEvent != "late-report" {
							return ceilingEnd.Add(-500 * time.Microsecond)
						}
						return ceilingEnd.Add(-750 * time.Millisecond)
					}
				case "late-state":
					if postSendGet(readCalls()) {
						return ceilingEnd
					}
				case "sub-ms-identity", "sub-ms-diagnostic":
					calls := readCalls()
					atProbe := tc.probeEvent == "sub-ms-identity" && postSendGet(calls) ||
						tc.probeEvent == "sub-ms-diagnostic" && countArgv(calls, paneGet) == 2
					if atProbe {
						postSendChecks++
						if postSendChecks >= 5 {
							return ceilingEnd
						}
						if postSendChecks == 4 {
							return ceilingEnd.Add(-500 * time.Microsecond)
						}
					}
				case "preflight":
					if countArgv(readCalls(), paneGet) == 1 {
						preflightChecks++
						if preflightChecks >= 3 {
							return start.Add(time.Minute)
						}
					}
				case "partial":
					if !verified && postSendGet(readCalls()) {
						verified = true
						data := mustRead(t, session)
						if err := os.Truncate(session, int64(len(data)-1)); err != nil {
							t.Fatal(err)
						}
					}
				case "before":
					if postSendGet(readCalls()) {
						return start.Add(time.Minute)
					}
				case "roster":
					if !verified && countArgv(readCalls(), paneGet) == 2 {
						verified = true
						// Leave the pane reply and journal intact. Only the
						// recorded row changes after the live identity read.
						changed := strings.Replace(body, "\tnow\t", "\tlater\t", 1)
						if changed == body {
							t.Fatal("fixture could not change the roster row")
						}
						if err := os.WriteFile(roster, []byte(changed), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				case "during", "duplicate", "replace":
					gets := 0
					for _, call := range readCalls() {
						if slices.Equal(call.Argv, paneGet) {
							gets++
						}
					}
					if gets == 2 && tc.probeEvent == "during" {
						return start.Add(time.Minute)
					}
					if gets == 2 && !verified {
						verified = true
						// The second raw call has finished. The journal may
						// change before the receipt is consumed.
						data := mustRead(t, session)
						if tc.probeEvent == "duplicate" {
							if err := os.WriteFile(session, []byte(data+piTranscriptLine("user", f.composed)+"\n"), 0o600); err != nil {
								t.Fatal(err)
							}
						} else {
							replacement := filepath.Join(tmp, "replacement.jsonl")
							if err := os.WriteFile(replacement, []byte(data), 0o600); err != nil {
								t.Fatal(err)
							}
							if err := os.Rename(replacement, session); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				return start
			}
			args := []string{"worker", base.brief, "--no-wait"}
			if tc.compact != "" {
				base.env["SOHO_COMPACT_TIMEOUT"] = "5s"
				args = append(args, "--compact")
			}
			code, out, stderr := base.run(t, args...)
			calls := readCalls()
			if tc.probeEvent == "roster" && !verified {
				t.Fatal("fixture did not replace the roster row during verification")
			}
			if tc.wantCode == 10 {
				sd := filepath.Join(base.state, "ws")
				if code != 10 || out != "" || strings.Count(stderr, "--no-wait gave up after") != 1 ||
					countDispatchCalls(calls, "prompt") != 0 || countArgv(calls, paneGet) != tc.wantPaneGets {
					t.Fatalf("expected one unsent ceiling outcome, exit=%d stdout=%q stderr=%q calls=%#v", code, out, stderr, calls)
				}
				for _, path := range []string{taskreport.TaskReportPointerPath(sd, "worker"), filepath.Join(sd, "last-report-worker")} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("pre-send cleanup left %s: %v", path, err)
					}
				}
				requireNoEnter(t, base.bin)
				return
			}
			if tc.compact != "" {
				success := tc.compact == "success"
				assertOMPCompactCalls(t, calls, pane, success, success)
				if !success {
					if code != tc.wantCode || compactJSON(t, out)["status"] != "failed" ||
						!strings.Contains(stderr, "the brief was not sent") || countArgv(calls, paneGet) != 0 {
						t.Fatalf("failed compaction reached receipt or send: exit=%d stdout=%q stderr=%q", code, out, stderr)
					}
					compactPhaseNoTaskStateFor(t, filepath.Join(base.state, "ws"), base.root)
					return
				}
			}
			wantStatus := "submitted"
			if tc.wantCode == 15 {
				wantStatus = "not-received"
			}
			if tc.wantCode == 14 {
				wantStatus = "provider-error"
				if !strings.Contains(out, "codex lost its server connection") {
					t.Errorf("missing provider stop cause: %s", out)
				}
			}
			if code != tc.wantCode || dispatchOutputStatus(t, out) != wantStatus {
				t.Errorf("exit=%d want=%d status=%q want=%q stderr=%q", code, tc.wantCode, dispatchOutputStatus(t, out), wantStatus, stderr)
			}
			seenPrompt, paneGets, postSendStateReads := false, 0, 0
			for _, call := range calls {
				if len(call.Argv) >= 3 && slices.Equal(call.Argv[:3], []string{"agent", "prompt", "worker"}) {
					seenPrompt = true
				}
				if seenPrompt && slices.Equal(call.Argv, []string{"agent", "get", "worker"}) {
					postSendStateReads++
				}
				if slices.Equal(call.Argv, paneGet) {
					paneGets++
					if seenPrompt != (paneGets == 2) {
						t.Fatalf("journal identity read on wrong side of send: %q", call.Argv)
					}
				}
			}
			if sends := countDispatchCalls(calls, "prompt"); sends != 1 || paneGets != tc.wantPaneGets {
				t.Errorf("prompt calls=%d want=1 journal identity calls=%d want=%d", sends, paneGets, tc.wantPaneGets)
			}
			if (tc.probeEvent == "before" || tc.probeEvent == "during") && postSendStateReads != 1 {
				t.Errorf("state reads after send=%d want=1 with no state reads past expired receipt ceiling", postSendStateReads)
			}
			if strings.HasPrefix(tc.probeEvent, "fallback-") {
				postSendScreens := countAfterPrompt(calls, visibleRead)
				if postSendStateReads != tc.wantStates || postSendScreens != tc.wantScreens {
					t.Errorf("post-send reads state=%d visible=%d want state=%d visible=%d", postSendStateReads, postSendScreens, tc.wantStates, tc.wantScreens)
				}
				if tc.wantCode == 15 {
					if strings.Count(stderr, "--no-wait gave up after") != 1 {
						t.Errorf("expected a single ceiling warning: %q", stderr)
					}
					marker := filepath.Join(base.state, "ws", "wait", "worker.not-received")
					fields := strings.Fields(mustRead(t, marker))
					if len(fields) != 2 || fields[1] != "2" {
						t.Errorf("not-received marker=%q want last timely sequence 2", fields)
					}
				}
			}
			switch tc.probeEvent {
			case "late-report", "sub-ms", "sub-ms-report", "late-state", "retry", "sub-ms-identity", "sub-ms-diagnostic":
				wantReads := 1
				if tc.probeEvent == "late-report" || tc.probeEvent == "sub-ms" || tc.probeEvent == "sub-ms-report" {
					wantReads = 0
				}
				if postSendStateReads != wantReads {
					t.Errorf("state reads after send=%d want=%d", postSendStateReads, wantReads)
				}
				if code == 15 {
					marker := filepath.Join(base.state, "ws", "wait", "worker.not-received")
					fields := strings.Fields(mustRead(t, marker))
					if len(fields) != 2 || fields[1] != "1" {
						t.Errorf("not-received marker=%q want last timely sequence 1", fields)
					}
				}
			}
			if tc.compact == "" {
				requireNoEnter(t, base.bin)
			} else if countArgvPrefix(calls, []string{"agent", "send-keys"}) != 0 {
				t.Error("dispatch sent a key after compaction")
			}
		})
	}
}
