package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// A legacy GitHub Copilot CLI target records every prompt it takes into its
// session events file (session-state/<id>/events.jsonl) as a user.message
// carrying hasSubmittedTask and the full composed prompt. These tests prove
// the dispatch arrival proof that counts those records for the pane's
// recorded session id: the header must self-attest the id, the line must be
// a complete user.message holding both dispatch locators and the dispatch's
// per-attempt nonce (carried in the sent line itself, so a stale or replayed
// prompt quoting the same locators cannot count), and the identity is
// rechecked when the count is accepted. A pane whose session is typed only
// during the first managed send (the stock hook publishes it around the
// submission) is proven by the cold probe instead of a pinned read, under the
// same record rules. Without a bound receipt the screen-based uncertain path
// (exit 15, not-received marker, no Enter, no resend) stands unchanged.

const (
	copilotTranscriptSession = "af9ddc4b-718b-42b1-bed2-2c704f752d49"
	copilotTranscriptSwapped = "35ea3b40-20fa-403d-aded-42fde07bb2b9"
)

type copilotDispatchFixture struct {
	*dispatchArrivalFixture
	composed string
	report   string
	events   string
}

// copilotAgentGet is an agent get response with the roster state and, when
// sessionValue is set, the agent_session herdr records for a copilot worker
// with the stock SessionStart hook.
func copilotAgentGet(mode string, seq int, sessionKind, sessionValue string) string {
	body := `{"result":{"agent":{"agent_status":"` + mode + `","state_change_seq":` + strconv.Itoa(seq)
	if sessionValue != "" {
		body += `,"agent_session":{"source":"herdr:copilot","agent":"copilot","kind":"` + sessionKind + `","value":"` + sessionValue + `"}}`
	}
	return body + `}}`
}

func copilotEventBody(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("copilotEventBody: %v", err))
	}
	return string(body)
}

// copilotSessionHeader is the events file's first line, self-attesting the
// given session id the way the stock copilot session start record does.
func copilotSessionHeader(id string) string {
	return copilotEventBody(map[string]any{"type": "session.start", "data": map[string]any{"sessionId": id, "producer": "copilot-agent", "copilotVersion": "1.0.119"}})
}

// copilotReceiptLine is the events line copilot writes for a prompt it took:
// a user.message with both locators in its content (the text goes through
// json.Marshal, so a Windows-shaped path lands JSON-escaped in the file, the
// way the real record holds it).
func copilotReceiptLine(text string) string {
	return copilotEventBody(map[string]any{"type": "user.message", "data": map[string]any{
		"content": text, "transformedContent": text, "delivery": "idle",
		"hasSubmittedTask": true, "turnId": "0",
	}})
}

// copilotEventLineWith builds one events line with an arbitrary type and
// data (for the records that must not count).
func copilotEventLineWith(kind string, data map[string]any) string {
	return copilotEventBody(map[string]any{"type": kind, "data": data})
}

// newCopilotDispatchFixture builds the arrival fixture with the roster kind
// copilot, COPILOT_HOME at a temp root, the check window at 2 s and the
// poll at 100 ms. The `agent get` rules are the resolver (call 2, the one
// arming receipt read), and the identity recheck on acceptance (calls 4 and
// 5: whichever poll first sees the growth consumes one of them; recheckValue
// names what those probes report, defaulting to sessionValue so a stable
// pane passes its own recheck). The session events file exists only when
// sessionValue carries a session id; any other recorded id additionally
// gets its own existing events file, so a recheck can resolve it and still
// refuse it.
func newCopilotDispatchFixture(t *testing.T, mode string, seq int, sessionValue, recheckValue, settle string, extraRules ...fakecli.Rule) *copilotDispatchFixture {
	t.Helper()
	if recheckValue == "" {
		recheckValue = sessionValue
	}
	extra := append([]fakecli.Rule{}, extraRules...)
	if sessionValue != "" {
		extra = append(extra,
			fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 2, Stdout: copilotAgentGet(mode, seq, "id", sessionValue)},
			fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 4, Stdout: copilotAgentGet(mode, seq, "id", recheckValue)},
			fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 5, Stdout: copilotAgentGet(mode, seq, "id", recheckValue)},
		)
	}
	base := newDispatchArrivalFixture(t, mode, seq, seq, "old work output without a prompt marker\n", settle, extra...)
	f := copilotFixtureBase(t, base)
	if sessionValue != "" {
		f.events = copilotEventsPath(t, base, sessionValue)
		if err := os.WriteFile(f.events, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if sessionValue != copilotTranscriptSwapped {
			swapped := copilotEventsPath(t, base, copilotTranscriptSwapped)
			if err := os.WriteFile(swapped, []byte(copilotSessionHeader(copilotTranscriptSwapped)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

// newCopilotColdDispatchFixture builds the fixture for a freshly trusted
// idle pane whose recorded session is not typed yet: the resolver call (#2,
// the pre-send arming) reports no agent_session — the stock hook publishes
// the session only around the first submission — while the arrival probes
// (calls 3 to 8) report what probeSessionKind/probeSessionValue name. The
// events file exists on disk (session.start is written at session start;
// only the typed publication is late) holding headerLine plus the seeded
// stale lines, so a probe that resolves the id can read a bounded window
// no baseline can claim.
func newCopilotColdDispatchFixture(t *testing.T, mode string, seq int, probeSessionKind, probeSessionValue, headerLine string, stale ...string) *copilotDispatchFixture {
	t.Helper()
	extra := []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Call: 2, Stdout: copilotAgentGet(mode, seq, "", "")},
	}
	for _, call := range []int{3, 4, 5, 6, 7, 8} {
		extra = append(extra, fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: call, Stdout: copilotAgentGet(mode, seq, probeSessionKind, probeSessionValue)})
	}
	base := newDispatchArrivalFixture(t, mode, seq, seq, "old work output without a prompt marker\n", "0", extra...)
	f := copilotFixtureBase(t, base)
	if headerLine != "" {
		f.events = copilotEventsPath(t, base, probeSessionValue)
		content := headerLine
		for _, line := range stale {
			content += "\n" + line
		}
		content += "\n"
		if err := os.WriteFile(f.events, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// copilotFixtureBase swaps the base fixture's roster to the copilot kind and
// points COPILOT_HOME at a private root with the check window at 2 s and the
// poll at 100 ms.
func copilotFixtureBase(t *testing.T, base *dispatchArrivalFixture) *copilotDispatchFixture {
	t.Helper()
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" +
		"worker\tw0test:p0a\tcopilot\timplementer\tcopilot\t0\t\tnow\tgpt-5\ttask\timplementer\t\t\t\thigh\n"
	if err := os.WriteFile(filepath.Join(base.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	base.env["COPILOT_HOME"] = t.TempDir()
	base.env["SOHO_PROMPT_CHECK_SECONDS"] = "2"
	base.env["SOHO_WAIT_POLL_MS"] = "100"
	return &copilotDispatchFixture{
		dispatchArrivalFixture: base,
		composed:               filepath.Join(base.state, "ws", "briefs", "worker-"+claudeTranscriptStamp+".md"),
		report:                 filepath.Join(base.state, "ws", "reports", "worker-"+claudeTranscriptStamp+".md"),
	}
}

func copilotEventsPath(t *testing.T, base *dispatchArrivalFixture, session string) string {
	t.Helper()
	path := filepath.Join(base.env["COPILOT_HOME"], "session-state", session, "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// seedCopilotEvents writes the events file's pre-send content.
func (f *copilotDispatchFixture) seedCopilotEvents(t *testing.T, lines ...string) {
	t.Helper()
	content := ""
	if len(lines) > 0 {
		content = strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(f.events, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// appendCopilotReceipt appends once the fake herdr's call log shows the
// `agent prompt` call (the same idiom appendTranscriptLine uses), so the
// record lands after the pre-send count and inside the check window. The
// line is built from the text actually sent (the prompt call's argv), so the
// record carries exactly the locators and the per-attempt nonce the product
// wrote into the sent line — the fixture never has to know the nonce.
func appendCopilotReceipt(t *testing.T, f *copilotDispatchFixture, build func(sent string) string) {
	t.Helper()
	go func() {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
			for _, call := range calls {
				if len(call.Argv) >= 4 && call.Argv[0] == "agent" && call.Argv[1] == "prompt" {
					file, err := os.OpenFile(f.events, os.O_APPEND|os.O_WRONLY, 0o600)
					if err != nil {
						t.Errorf("copilot events append open: %v", err)
						return
					}
					defer file.Close()
					// The bare prompt is `agent prompt <id> <body>`; the body
					// is the final argument however the machine args prefix it.
					if _, err := file.WriteString(build(call.Argv[len(call.Argv)-1]) + "\n"); err != nil {
						t.Errorf("copilot events append: %v", err)
					}
					return
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()
}

// copilotWithEarlierReport makes --amend valid for the fixture's worker.
func copilotWithEarlierReport(t *testing.T, f *copilotDispatchFixture) {
	t.Helper()
	previous := filepath.Join(f.state, "ws", "reports", "previous.md")
	if err := os.WriteFile(previous, []byte("old report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "ws", "last-report-worker"), []byte(previous+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// requireCopilotRecheckProved asserts that the identity recheck ran: after
// the arrival proof the product resolves the session path again, which shows
// up as a fourth or later `agent get worker` in the call log (call 1 is the
// pre-send state, call 2 the arming resolution, call 3 the arrival probe).
func requireCopilotRecheckProved(t *testing.T, bin string) {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, call := range calls {
		if len(call.Argv) == 3 && call.Argv[0] == "agent" && call.Argv[1] == "get" {
			got++
		}
	}
	if got < 4 {
		t.Fatalf("agent get calls=%d, want at least 4 (the identity recheck on acceptance never ran)", got)
	}
}

func TestDispatchCopilotSessionReceiptArrival(t *testing.T) {
	previousPrompt := "Read the file /var/tmp/old/worker-19990101T000000.md in full and execute it."
	// copilotReceiptLineOfSent records the prompt the way copilot does: the
	// sent line verbatim, so the record carries this dispatch's locators and
	// its per-attempt nonce.
	copilotReceiptLineOfSent := func(sent string) string { return copilotReceiptLine(sent) }

	t.Run("a normal dispatch to an idle copilot: the recorded session proves arrival, exit 0, no Enter, no resend", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || dispatchOutputStatus(t, out) != "submitted" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 1 {
			t.Fatalf("prompt attempts=%d, want 1 (no resend)", got)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "wait", "worker.not-received")); !os.IsNotExist(err) {
			t.Fatalf("a not-received marker was written: %v", err)
		}
		requireCopilotRecheckProved(t, f.bin)
	})
	t.Run("an amend to a working copilot: the receipt lands the queued result without a resend", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "working", 5, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		copilotWithEarlierReport(t, f)
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		code, out, errText := f.run(t, "worker", f.brief, "--amend", "--no-wait")
		if code != 0 || dispatchOutputStatus(t, out) != "queued" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 1 {
			t.Fatalf("prompt attempts=%d, want 1 (no resend)", got)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "wait", "worker.queued")); err != nil {
			t.Fatalf("queued marker missing: %v", err)
		}
	})
	t.Run("no new record: today's exit 15 with the marker and no Enter", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		if _, err := os.Stat(filepath.Join(f.state, "ws", "wait", "worker.not-received")); err != nil {
			t.Fatalf("not-received marker missing: %v", err)
		}
	})
	t.Run("a worker with no recorded session keeps today's path", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, "", "", "0")
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a foreign events file at the recorded path proves nothing", func(t *testing.T) {
		// The file under the recorded session dir self-attests another
		// session id: nothing in it counts, and a matching user record in
		// it does not arrive the prompt.
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSwapped), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a torn final record holding both locators is not a receipt", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, func(sent string) string {
			full := copilotReceiptLine(sent)
			cut := strings.Index(full, `"delivery"`)
			if cut <= 0 {
				t.Fatalf("fixture line shape changed: %s", full)
			}
			return full[:cut]
		})
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a system record quoting both locators is not a receipt", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, func(sent string) string {
			return copilotEventLineWith("system.message", map[string]any{"content": sent, "hasSubmittedTask": true})
		})
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a user record without hasSubmittedTask is not a receipt", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, func(sent string) string {
			return copilotEventLineWith("user.message", map[string]any{"content": sent, "delivery": "idle"})
		})
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a stale record with the same locators before the send is not a rise", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(claudeDispatchText(f.composed, f.report, false)))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a session swap before acceptance leaves the growth unproven", func(t *testing.T) {
		// The pane's recorded session changes between the arming resolution
		// (call 2 names the fixture's id) and the identity recheck (calls 4
		// and 5 name the swapped id, whose events file exists and stays
		// silent): the growth inside the armed file belongs to a session the
		// pane no longer runs, so it proves nothing.
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, copilotTranscriptSwapped, "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a replacement object repeating the header and exact locators proves nothing", func(t *testing.T) {
		// After the send, the events path is moved aside and a fresh file
		// takes its name, carrying the same session header and a convincing
		// user record with both exact locators (and the pre-send records
		// copied). Path equality and header equality prove neither file
		// continuity nor an append: the receipt was anchored on the original
		// object, so the delivery stays unproven.
		pinDispatchClock(t)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		seeded := mustRead(t, f.events)
		go func() {
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
				replaced := false
				for _, call := range calls {
					if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "prompt" {
						if err := os.Rename(f.events, f.events+".orig"); err != nil {
							t.Errorf("replacement rename: %v", err)
							return
						}
						content := seeded + copilotReceiptLine(call.Argv[len(call.Argv)-1]) + "\n"
						if err := os.WriteFile(f.events, []byte(content), 0o600); err != nil {
							t.Errorf("replacement write: %v", err)
							return
						}
						replaced = true
						break
					}
				}
				if replaced {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})

	// The first managed send from a freshly trusted idle pane: the stock
	// SessionStart hook types the pane's session only around the first
	// submitted prompt, so nothing can be armed before the send and the
	// arrival proof is the cold probe (one agent get plus one bounded read
	// per poll). The live fixture r-104020-23102 saw exactly this ordering
	// and exited 15; these tests drive the same ordering against the fix.
	t.Run("a first send whose session is typed during the send: the cold probe proves arrival", func(t *testing.T) {
		pinDispatchClock(t)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSession, copilotSessionHeader(copilotTranscriptSession))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || dispatchOutputStatus(t, out) != "submitted" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 1 {
			t.Fatalf("prompt attempts=%d, want 1 (no resend, no extra input)", got)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "wait", "worker.not-received")); !os.IsNotExist(err) {
			t.Fatalf("a not-received marker was written: %v", err)
		}
	})
	t.Run("a cold session that appears without this attempt's record is not an arrival", func(t *testing.T) {
		// The hook publishes the session, but the pane never takes the
		// prompt (no user.message lands): a session appearing proves
		// nothing, and today's uncertain path stands.
		pinDispatchClock(t)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSession, copilotSessionHeader(copilotTranscriptSession))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		if _, err := os.Stat(filepath.Join(f.state, "ws", "wait", "worker.not-received")); err != nil {
			t.Fatalf("not-received marker missing: %v", err)
		}
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 1 {
			t.Fatalf("prompt attempts=%d, want 1", got)
		}
	})
	t.Run("a cold stale record with the exact locators but no attempt token is not an arrival", func(t *testing.T) {
		// The events file that resolves mid-send already holds a user
		// message quoting this dispatch's exact locators (a replayed or
		// stale prompt): the locators alone are not an attempt proof, and
		// only the nonce this send carries can count the record.
		pinDispatchClock(t)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSession, copilotSessionHeader(copilotTranscriptSession))
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(claudeDispatchText(f.composed, f.report, false)))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a cold session swap cannot adopt another pane's receipt", func(t *testing.T) {
		// The typed id after the send is not the session that took the
		// prompt: the submitted record with the nonce sits in the original
		// session's file, and the resolved swapped file stays silent — no
		// arrival for a session the prompt never reached.
		pinDispatchClock(t)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSwapped, copilotSessionHeader(copilotTranscriptSwapped))
		original := copilotEventsPath(t, f.dispatchArrivalFixture, copilotTranscriptSession)
		if err := os.WriteFile(original, []byte(copilotSessionHeader(copilotTranscriptSession)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.events = original
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})
	t.Run("a cold non-copilot session cannot be adopted", func(t *testing.T) {
		// After the send the pane reports a session id of another kind
		// (kind "path"): it names no Copilot events file, so the probe has
		// no window and nothing counts.
		pinDispatchClock(t)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "path", "/tmp/claude-session.jsonl", "")
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
	})

	// F1 (review 2026-12-03): the Copilot receipt calls must stay inside the
	// dispatch's own deadlines. These use the scripted-clock idiom of
	// dispatch_nowait_ceiling_test.go: the fake clocks advance on what the
	// fake herdr call log shows the product actually asked for.
	copilotIsGet := func(c fakecli.Call) bool { return slices.Equal(c.Argv, []string{"agent", "get", "worker"}) }
	copilotIsPrompt := func(c fakecli.Call) bool {
		return len(c.Argv) >= 4 && slices.Equal(c.Argv[:3], []string{"agent", "prompt", "worker"})
	}
	copilotCount := func(calls []fakecli.Call, pred func(fakecli.Call) bool) int {
		n := 0
		for _, c := range calls {
			if pred(c) {
				n++
			}
		}
		return n
	}
	t.Run("a pre-send session lookup that exhausts the shared ceiling sends nothing and exits 10", func(t *testing.T) {
		// The arming `agent get` (call 2) is a pre-send Copilot observation.
		// Once it lands in the log the scripted shared clock is past the 2 s
		// ceiling: dispatch must take the existing code-10 path there, with
		// the task restored and NO input sent — a slow lookup may not slip
		// past the --no-wait promise and still call Send.
		zeroCeilingMargin(t)
		pinDispatchClock(t)
		base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		oldCeilingNow := dispatchCeilingNow
		t.Cleanup(func() { dispatchCeilingNow = oldCeilingNow })
		dispatchCeilingNow = func() time.Time {
			calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
			if copilotCount(calls, copilotIsGet) >= 2 {
				return base.Add(3 * time.Second)
			}
			return base
		}
		started := time.Now()
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		assertWithinCeiling(t, started, 2*time.Second, 4*time.Second)
		if code != 10 || out != "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errText)
		}
		assertNoWaitCeilingLine(t, errText, "2", "copilot session lookup", "herdr agent get worker && herdr agent read worker")
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 0 {
			t.Fatalf("prompt calls=%d, want none: the ceiling hit came before any input: %#v", got, calls)
		}
		requireNoEnter(t, f.bin)
	})
	copilotPostPromptGets := func(f *copilotDispatchFixture) (int, bool) {
		calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		i := slices.IndexFunc(calls, copilotIsPrompt)
		if i < 0 {
			return 0, false
		}
		return copilotCount(calls[i+1:], copilotIsGet), true
	}
	copilotPostPromptClocks := func(f *copilotDispatchFixture, base time.Time) (func() time.Time, func() time.Time) {
		// The fake clocks advance on what the call log shows the product
		// actually asked for after the prompt went out: the poll's own state
		// check is the first post-prompt `agent get`, the receipt probe (or
		// the identity recheck) the second. The phase clock keeps the phase
		// inside its nominal window while the shared clock crosses the
		// ceiling the moment the observation's lookup returns; the third
		// post-prompt get ends the phase so the wait cannot spin.
		return func() time.Time {
				n, after := copilotPostPromptGets(f)
				if !after {
					return base
				}
				if n >= 3 {
					return base.Add(10 * time.Second)
				}
				return base.Add(2 * time.Second)
			}, func() time.Time {
				if n, after := copilotPostPromptGets(f); after && n >= 2 {
					return base.Add(3 * time.Second)
				}
				return base
			}
	}
	copilotAssertLateObservation := func(t *testing.T, f *copilotDispatchFixture, errText string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(f.state, "ws", "wait", "worker.not-received")); err != nil {
			t.Fatalf("not-received marker missing: %v", err)
		}
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 1 {
			t.Fatalf("prompt attempts=%d, want 1 (no duplicate Enter or resend when evidence arrives late): %v", got, errText)
		}
	}
	t.Run("an arrival observation that finishes past the arrival deadline is not accepted", func(t *testing.T) {
		pinDispatchClock(t)
		base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSession, copilotSessionHeader(copilotTranscriptSession))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		oldNow, oldCeilingNow := platform.Now, dispatchCeilingNow
		t.Cleanup(func() { platform.Now, dispatchCeilingNow = oldNow, oldCeilingNow })
		dispatchCeilingNow = func() time.Time { return base }
		platform.Now = func() time.Time {
			// The lookup returns past the arrival cutoff while the shared ceiling still has room.
			n, after := copilotPostPromptGets(f)
			if !after {
				return base
			}
			if n >= 2 {
				return base.Add(5 * time.Second)
			}
			return base.Add(2 * time.Second)
		}
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		copilotAssertLateObservation(t, f, errText)
	})
	t.Run("a cold observation that finishes past the shared ceiling stays uncertain although the phase still has nominal time", func(t *testing.T) {
		// First send on the cold path: the arrival probe runs on the first
		// poll and the record this attempt wrote is already on disk, so the
		// observation would accept the arrival — but its identity lookup is
		// the second post-prompt get, and the shared clock crosses the 2 s
		// --no-wait ceiling (zero margin) when it returns, while the arrival
		// phase's own deadline is still two nominal seconds away. A receipt
		// obtained after the earlier cutoff proves nothing: the uncertain
		// result stands, with one prompt, no Enter and no resend. Without
		// the shared-ceiling term in the acceptance cutoff this dispatch
		// reports exit 0 on a proof that arrived after the shared budget.
		zeroCeilingMargin(t)
		pinDispatchClock(t)
		base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
		f := newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSession, copilotSessionHeader(copilotTranscriptSession))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		nowFn, ceilingNowFn := copilotPostPromptClocks(f, base)
		oldNow, oldCeilingNow := platform.Now, dispatchCeilingNow
		t.Cleanup(func() { platform.Now, dispatchCeilingNow = oldNow, oldCeilingNow })
		platform.Now, dispatchCeilingNow = nowFn, ceilingNowFn
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		copilotAssertLateObservation(t, f, errText)
	})
	t.Run("a warm growth observation that finishes past the shared ceiling stays uncertain although the phase still has nominal time", func(t *testing.T) {
		// The warm arm's twin: the pinned file grew (the appended record
		// carries this send's nonce) and the acceptance-time identity recheck
		// (call 3, naming the armed session) would accept it — but that
		// recheck's lookup is the second post-prompt get, and the shared
		// ceiling ends with it while the phase still has nominal time. The
		// deadline rule applies to the warm growth path exactly as to the
		// cold read.
		zeroCeilingMargin(t)
		pinDispatchClock(t)
		base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0",
			fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 3, Stdout: copilotAgentGet("idle", 1, "id", copilotTranscriptSession)})
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		appendCopilotReceipt(t, f, copilotReceiptLineOfSent)
		nowFn, ceilingNowFn := copilotPostPromptClocks(f, base)
		oldNow, oldCeilingNow := platform.Now, dispatchCeilingNow
		t.Cleanup(func() { platform.Now, dispatchCeilingNow = oldNow, oldCeilingNow })
		platform.Now, dispatchCeilingNow = nowFn, ceilingNowFn
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		requireNoEnter(t, f.bin)
		copilotAssertLateObservation(t, f, errText)
	})
	t.Run("a preflight that exhausts the shared ceiling after the arming check sends nothing at the input boundary and exits 10", func(t *testing.T) {
		// The arming `agent get` still has ceiling room, so the early code-10
		// check passes; then the ordinary pre-send steps run and the shared
		// clock crosses the ceiling — the milestone here is the dispatch
		// sidecar gaining its Git capture fields, the real work the review
		// named. The boundary check before the one input must take the
		// existing code-10 path: task bytes restored, no prompt, no Enter —
		// a review guard that does not apply to this role may not stand in
		// for it (this dispatch's role is implementer, so the guard returns
		// immediately).
		zeroCeilingMargin(t)
		pinDispatchClock(t)
		base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
		f := newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession), copilotReceiptLine(previousPrompt))
		copilotWithEarlierReport(t, f)
		sd := filepath.Join(f.state, "ws")
		previous := filepath.Join(sd, "reports", "previous.md")
		stable := filepath.Join(sd, "reports", "previous.current.md")
		task := jsonjs.O("version", 1, "task_report", stable, "current", previous, "history", []any{}, "role", "implementer", "pane", "w0test:p0a")
		if err := taskreport.WriteTaskReportPointer(sd, "worker", task); err != nil {
			t.Fatal(err)
		}
		pointers := []string{filepath.Join(sd, "last-report-worker"), taskreport.TaskReportPointerPath(sd, "worker")}
		before := make([][]byte, len(pointers))
		for i, path := range pointers {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			before[i] = content
		}
		// The shared clock crosses the ceiling exactly at the boundary
		// check: after the arming lookup returns, the copilot pre-send path
		// reads the shared clock only at the two ceiling checks (the arming
		// one, then the one at the input boundary), so the second read after
		// the lookup landed models a pre-send step — the Git capture is the
		// review's example — having spent the remainder in between.
		oldCeilingNow := dispatchCeilingNow
		t.Cleanup(func() { dispatchCeilingNow = oldCeilingNow })
		armedReads := 0
		dispatchCeilingNow = func() time.Time {
			calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
			if copilotCount(calls, copilotIsGet) >= 2 {
				armedReads++
			}
			if slices.ContainsFunc(calls, copilotIsPrompt) || armedReads >= 2 {
				return base.Add(3 * time.Second)
			}
			return base
		}
		started := time.Now()
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		assertWithinCeiling(t, started, 2*time.Second, 4*time.Second)
		if code != 10 || out != "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errText)
		}
		assertNoWaitCeilingLine(t, errText, "2", "copilot session lookup", "herdr agent get worker && herdr agent read worker")
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := countDispatchCalls(calls, "prompt"); got != 0 {
			t.Fatalf("prompt calls=%d, want none: the boundary check fires before any input: %v", got, errText)
		}
		requireNoEnter(t, f.bin)
		for i, path := range pointers {
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, before[i]) {
				t.Fatalf("the previous pointer %s was not restored: before=%q after=%q err=%v", filepath.Base(path), before[i], after, err)
			}
		}
		if report, err := os.ReadFile(stable); err != nil || string(report) != "old report\n" {
			t.Fatalf("the stable copy was not synchronized: report=%q err=%v", report, err)
		}
	})
}
