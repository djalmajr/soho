package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Copilot receipt reads one session's events file anchored before the
// send: the header must self-attest the session id the path was built from,
// a line counts only as a complete user.message record whose
// data.hasSubmittedTask is true and whose decoded content carries both
// dispatch locators and the dispatch's per-attempt token, and arrival needs
// growth on the same file object with the pinned pre-send prefix intact.
// CopilotReceiptWindow answers the same record question without any
// pre-send anchor: it counts what a first-send probe can see, or returns -1
// when no bounded window can be proved.

const (
	copilotCounterSession  = "af9ddc4b-718b-42b1-bed2-2c704f752d49"
	copilotCounterForeign  = "35ea3b40-20fa-403d-aded-42fde07bb2b9"
	copilotCounterToken    = "soho-attempt-0000cafe"
	copilotMarkerBriefPath = "/tmp/hs/state/ws/briefs/w-20261203T024240.md"
	copilotMarkerRepPath   = "/tmp/hs/state/ws/reports/w-20261203T024240.md"
)

func copilotHeader(id string) string {
	return copilotEventLine("session.start", map[string]any{"sessionId": id, "producer": "copilot-agent"})
}

func copilotUserLine(content, transformed string, submitted any) string {
	data := map[string]any{"delivery": "idle", "turnId": "0"}
	if content != "" {
		data["content"] = content
	}
	if transformed != "" {
		data["transformedContent"] = transformed
	}
	if submitted != nil {
		data["hasSubmittedTask"] = submitted
	}
	return copilotEventLine("user.message", data)
}

func copilotEventLine(kind string, data map[string]any) string {
	body, err := json.Marshal(map[string]any{"type": kind, "data": data})
	if err != nil {
		panic(fmt.Sprintf("copilotEventLine: %v", err))
	}
	return string(body)
}

// copilotSent is the shape of the line dispatch sends: both locators plus
// the attempt nonce the send carries.
func copilotSent(content string) string {
	return content + " " + copilotCounterToken
}

var copilotReceiptText = copilotSent("Read the file " + copilotMarkerBriefPath + " in full; write your report to " + copilotMarkerRepPath)

func writeCopilotEventsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// armCopilot arms the receipt on an events file and returns it; the test's
// baseline assertions carry the shape discrimination (what counts and what
// does not), and the Grown calls carry the continuity rules.
func armCopilot(t *testing.T, path string) (*CopilotReceipt, bool) {
	t.Helper()
	return ArmCopilotReceipt(path, copilotCounterSession, copilotMarkerBriefPath, copilotMarkerRepPath, copilotCounterToken)
}

func appendCopilotLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestArmCopilotReceiptBaseline(t *testing.T) {
	t.Run("a user message holding both locators and the token counts in the baseline", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(copilotReceiptText, copilotReceiptText, true)+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok || rcpt.Baseline() != 1 {
			t.Fatalf("ok=%v baseline=%d want true 1", ok, rcpt.Baseline())
		}
	})
	t.Run("transformed content alone carries the receipt", func(t *testing.T) {
		text := "<current_datetime>2026-12-03T02:42:42</current_datetime>\n\n" + copilotReceiptText
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine("short prompt", text, true)+"\n")
		if rcpt, ok := armCopilot(t, path); !ok || rcpt.Baseline() != 1 {
			t.Fatalf("ok=%v baseline=%d want true 1", ok, rcpt.Baseline())
		}
	})
	t.Run("one locator per field is not one record holding both", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(copilotMarkerBriefPath+" "+copilotCounterToken, copilotMarkerRepPath+" "+copilotCounterToken, true)+"\n")
		if rcpt, ok := armCopilot(t, path); !ok || rcpt.Baseline() != 0 {
			t.Fatalf("ok=%v baseline=%d want true 0", ok, rcpt.Baseline())
		}
	})
	t.Run("a record with both locators but no attempt token is not this attempt", func(t *testing.T) {
		// A stale or replayed prompt can quote the exact locator pair;
		// without the nonce this send wrote into its line it cannot be
		// read as this dispatch's submission.
		text := "Read the file " + copilotMarkerBriefPath + " in full; write your report to " + copilotMarkerRepPath
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(text, text, true)+"\n")
		if rcpt, ok := armCopilot(t, path); !ok || rcpt.Baseline() != 0 {
			t.Fatalf("ok=%v baseline=%d want true 0", ok, rcpt.Baseline())
		}
	})
	t.Run("hasSubmittedTask false or missing is not a receipt", func(t *testing.T) {
		for _, submitted := range []any{false, "true", nil} {
			path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(copilotReceiptText, "", submitted)+"\n")
			if rcpt, ok := armCopilot(t, path); !ok || rcpt.Baseline() != 0 {
				t.Fatalf("submitted=%#v ok=%v baseline=%d want true 0", submitted, ok, rcpt.Baseline())
			}
		}
	})
	t.Run("a system or assistant record quoting both locators does not count", func(t *testing.T) {
		quoted := copilotEventLine("system.message", map[string]any{"content": copilotReceiptText, "hasSubmittedTask": true})
		echoed := copilotEventLine("assistant.message", map[string]any{"content": copilotReceiptText, "hasSubmittedTask": true})
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+quoted+"\n"+echoed+"\n")
		if rcpt, ok := armCopilot(t, path); !ok || rcpt.Baseline() != 0 {
			t.Fatalf("ok=%v baseline=%d want true 0", ok, rcpt.Baseline())
		}
	})
	t.Run("a torn final record holding both locator byte ranges does not count", func(t *testing.T) {
		full := copilotUserLine(copilotReceiptText, "", true)
		// Cut right after the content field so the surviving bytes still
		// hold both locators (the r4 scout's T5 shape): only the parse can
		// reject this line, a byte match cannot.
		cut := strings.Index(full, `"delivery"`)
		if cut <= 0 {
			t.Fatalf("fixture line shape changed: %s", full)
		}
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+full[:cut]+"\n")
		if rcpt, ok := armCopilot(t, path); !ok || rcpt.Baseline() != 0 {
			t.Fatalf("ok=%v baseline=%d want true 0", ok, rcpt.Baseline())
		}
	})
	t.Run("a header naming another session rejects the whole file", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterForeign)+"\n"+copilotUserLine(copilotReceiptText, copilotReceiptText, true)+"\n")
		if rcpt, ok := armCopilot(t, path); ok || rcpt != nil {
			t.Fatalf("ok=%v want false", ok)
		}
	})
	t.Run("a file ending mid-write arms nothing", func(t *testing.T) {
		// The last record is still being written (no trailing newline): the
		// pinned prefix would end inside a record, so the read is not yet
		// anchored and the caller keeps the screen-based path.
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine("an older prompt", "", true))
		if _, ok := armCopilot(t, path); ok {
			t.Fatal("mid-write file armed")
		}
	})
	t.Run("a file without a leading header arms nothing", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotUserLine(copilotReceiptText, copilotReceiptText, true)+"\n")
		if _, ok := armCopilot(t, path); ok {
			t.Fatal("headerless file armed")
		}
		path = writeCopilotEventsFile(t, "")
		if _, ok := armCopilot(t, path); ok {
			t.Fatal("empty file armed")
		}
	})
	t.Run("a symlink at the events path is refused", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "real.jsonl")
		if err := os.WriteFile(real, []byte(copilotHeader(copilotCounterSession)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "events.jsonl")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if _, ok := armCopilot(t, link); ok {
			t.Fatal("symlink armed")
		}
	})
	t.Run("a windows report path counts through its JSON-escaped form", func(t *testing.T) {
		// The product passes the locator escaped the way JSON writes it
		// (transcriptPathMarker): the separator doubled. The fixture line
		// marshals the raw path, so the file bytes hold the doubled form;
		// the counter re-encodes the decoded content, so the escaped
		// locator matches the decoded string, not raw bytes of any field.
		windowsBrief := `C:\hs\state\ws\briefs\w-20261203T024240.md`
		windowsReport := `C:\hs\state\ws\reports\w-20261203T024240.md`
		escapedBrief := `C:\\hs\\state\\ws\\briefs\\w-20261203T024240.md`
		escapedReport := `C:\\hs\\state\\ws\\reports\\w-20261203T024240.md`
		text := copilotSent("Read the file " + windowsBrief + "; report " + windowsReport)
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(text, text, true)+"\n")
		rcpt, ok := ArmCopilotReceipt(path, copilotCounterSession, escapedBrief, escapedReport, copilotCounterToken)
		if !ok || rcpt.Baseline() != 1 {
			t.Fatalf("escaped locator: ok=%v baseline=%d want true 1", ok, rcpt.Baseline())
		}
		// Control: the unescaped locator does not match the file, so a
		// caller that forgot to escape cannot count a Windows receipt.
		if rcpt, ok := ArmCopilotReceipt(path, copilotCounterSession, windowsBrief, windowsReport, copilotCounterToken); !ok || rcpt.Baseline() != 0 {
			t.Fatalf("raw locator control: ok=%v baseline=%d want true 0", ok, rcpt.Baseline())
		}
	})
}

func TestCopilotReceiptGrown(t *testing.T) {
	previous := copilotUserLine("an older prompt", "", true)

	t.Run("a genuine append grows", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok || rcpt.Baseline() != 0 || rcpt.Grown() {
			t.Fatalf("pre-send: ok=%v grown=%v want armed, quiet", ok, rcpt.Grown())
		}
		appendCopilotLine(t, path, copilotUserLine(copilotReceiptText, copilotReceiptText, true))
		if !rcpt.Grown() {
			t.Fatal("appended receipt did not grow")
		}
	})
	t.Run("an appended record without the attempt token does not grow", func(t *testing.T) {
		// Both locators, submitted, complete line — but no nonce: a
		// replayed prompt, not this send.
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		appendCopilotLine(t, path, copilotUserLine("Read the file "+copilotMarkerBriefPath+"; report "+copilotMarkerRepPath, "", true))
		if rcpt.Grown() {
			t.Fatal("a tokenless append grew the receipt")
		}
	})
	t.Run("a replacement by another object with the same header and exact locators proves nothing", func(t *testing.T) {
		// The dispatcher-visible path keeps holding a file that repeats the
		// session header and adds a convincing matching user record — but it
		// is a different object: the pinned read was anchored on the
		// original one, so the dispatch's send stays unproven.
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		replacement := writeCopilotEventsFile(t, "")
		if err := os.Rename(path, path+".orig"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(copilotReceiptText, copilotReceiptText, true)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if rcpt.Grown() {
			t.Fatal("a replacement object grew the receipt")
		}
	})
	t.Run("a rewrite that drops a pre-send record breaks the pinned prefix", func(t *testing.T) {
		// Same path, same header, plausible record — but the pre-send
		// content it was anchored on is gone: continuity is broken.
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		if err := os.WriteFile(path, []byte(copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(copilotReceiptText, copilotReceiptText, true)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if rcpt.Grown() {
			t.Fatal("a rewritten prefix grew the receipt")
		}
	})
	t.Run("a truncation after the baseline proves nothing", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(10); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if rcpt.Grown() {
			t.Fatal("a truncated file grew the receipt")
		}
	})
	t.Run("a torn appended record does not grow until the line is complete", func(t *testing.T) {
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		full := copilotUserLine(copilotReceiptText, "", true)
		cut := strings.Index(full, `"delivery"`)
		appendPartial := func(s string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(s); err != nil {
				t.Fatal(err)
			}
		}
		appendPartial(full[:cut])
		if rcpt.Grown() {
			t.Fatal("a torn append grew the receipt")
		}
		appendPartial(full[cut:] + "\n")
		if !rcpt.Grown() {
			t.Fatal("the completed record did not grow the receipt")
		}
	})
	t.Run("a second dispatch's distinct record on the grown file counts two", func(t *testing.T) {
		first := copilotUserLine(copilotReceiptText, "", true)
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		appendCopilotLine(t, path, first)
		appendCopilotLine(t, path, copilotUserLine(copilotSent("same locators second attempt: "+copilotMarkerBriefPath+" "+copilotMarkerRepPath), "", true))
		if !rcpt.Grown() {
			t.Fatal("two appends did not grow the receipt")
		}
	})
	t.Run("an append past the read bound proves nothing even with the receipt up front", func(t *testing.T) {
		// The warm growth path must refuse an oversized append as a whole:
		// clipping the read to the bound and accepting a receipt inside the
		// clip would let a growth the bound exists to refuse stand anyway.
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+previous+"\n")
		rcpt, ok := armCopilot(t, path)
		if !ok {
			t.Fatal("arm failed")
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		oversize := copilotUserLine(copilotReceiptText, "", true) + "\n" + strings.Repeat("x", copilotReceiptMaxBytes) + "\n"
		if _, err := f.WriteString(oversize); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if rcpt.Grown() {
			t.Fatal("an oversized append grew the receipt despite the read bound")
		}
	})
}

// TestCopilotReceiptScanAggregateBound proves the bound is enforced on the
// aggregate bytes the scan actually reads — not on metadata checked before
// the open, and not through the per-line token limit: the stream exceeds the
// cap as a whole while every single record stays far below any line limit,
// the matching receipt sits right at the front, and the scan stops pulling
// at copilotReceiptMaxBytes+1 (the overflow witness). A guard that only
// rejected long lines would accept this stream; a discarded aggregate
// guard fails the refusal or the measured byte count. The control keeps the
// same record mix under the cap and counts the receipt.
func TestCopilotReceiptScanAggregateBound(t *testing.T) {
	header := copilotHeader(copilotCounterSession)
	match := copilotUserLine(copilotReceiptText, "", true)
	noise := copilotEventLine("session.model_change", map[string]any{"newModel": "gpt-5"})
	if len(noise) > 4096 {
		t.Fatalf("fixture noise record grew: %d bytes", len(noise))
	}
	var b strings.Builder
	b.WriteString(header + "\n" + match + "\n")
	for b.Len() < copilotReceiptMaxBytes+4096 {
		b.WriteString(noise + "\n")
	}
	oversize := b.String()
	n, consumed, ok := scanCopilotEvents(strings.NewReader(oversize), copilotCounterSession, []byte(copilotMarkerBriefPath), []byte(copilotMarkerRepPath), []byte(copilotCounterToken))
	if ok || n != 0 {
		t.Fatalf("scan of a %d-byte short-record stream: n=%d ok=%v, want refusal (0,false): no line here reaches the token limit, only the aggregate does", len(oversize), n, ok)
	}
	if consumed != copilotReceiptMaxBytes+1 {
		t.Fatalf("aggregate read consumed=%d, want the scan stopped at %d bytes (cap + one overflow byte)", consumed, copilotReceiptMaxBytes+1)
	}
	control := header + "\n" + match + "\n" + noise + "\n"
	n, consumed, ok = scanCopilotEvents(strings.NewReader(control), copilotCounterSession, []byte(copilotMarkerBriefPath), []byte(copilotMarkerRepPath), []byte(copilotCounterToken))
	if !ok || n != 1 || consumed != int64(len(control)) {
		t.Fatalf("control scan: n=%d consumed=%d ok=%v, want (1,%d,true)", n, consumed, ok, len(control))
	}
}

func TestCopilotReceiptWindow(t *testing.T) {
	window := func(path string) int {
		return CopilotReceiptWindow(path, copilotCounterSession, copilotMarkerBriefPath, copilotMarkerRepPath, copilotCounterToken)
	}
	t.Run("counts the matching records a first-send probe can see", func(t *testing.T) {
		path := writeCopilotEventsFile(t,
			copilotHeader(copilotCounterSession)+"\n"+
				copilotEventLine("session.model_change", map[string]any{"newModel": "gpt-5"})+"\n"+
				copilotEventLine("instruction.update", map[string]any{"content": copilotReceiptText})+"\n"+
				copilotUserLine(copilotReceiptText, copilotReceiptText, true)+"\n")
		if got := window(path); got != 1 {
			t.Fatalf("count=%d want 1", got)
		}
	})
	t.Run("a headerless or foreign-header file proves nothing", func(t *testing.T) {
		if got := window(writeCopilotEventsFile(t, copilotUserLine(copilotReceiptText, "", true)+"\n")); got != -1 {
			t.Fatalf("headerless=%d want -1", got)
		}
		if got := window(writeCopilotEventsFile(t, "")); got != -1 {
			t.Fatalf("empty=%d want -1", got)
		}
		if got := window(writeCopilotEventsFile(t, copilotHeader(copilotCounterForeign)+"\n"+copilotUserLine(copilotReceiptText, "", true)+"\n")); got != -1 {
			t.Fatalf("foreign=%d want -1", got)
		}
	})
	t.Run("a stale record without the token counts zero, not a refusal", func(t *testing.T) {
		// The resolved session exists and reads fine but holds no record of
		// this attempt: 0 is the honest answer, and the caller keeps the
		// screen-based path (a refusal would be a different signal).
		stale := copilotUserLine("Read the file "+copilotMarkerBriefPath+"; report "+copilotMarkerRepPath, "", true)
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+stale+"\n")
		if got := window(path); got != 0 {
			t.Fatalf("count=%d want 0", got)
		}
	})
	t.Run("a torn tail does not poison the window", func(t *testing.T) {
		// A record still being written does not decode yet and simply does
		// not count; a later pass sees it complete.
		full := copilotUserLine(copilotReceiptText, "", true)
		cut := strings.Index(full, `"delivery"`)
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+full[:cut])
		if got := window(path); got != 0 {
			t.Fatalf("torn=%d want 0", got)
		}
		appendCopilotLine(t, path, full[cut:])
		if got := window(path); got != 1 {
			t.Fatalf("completed=%d want 1", got)
		}
	})
	t.Run("a symlink at the events path proves nothing", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "real.jsonl")
		if err := os.WriteFile(real, []byte(copilotHeader(copilotCounterSession)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "events.jsonl")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if got := window(link); got != -1 {
			t.Fatalf("symlink=%d want -1", got)
		}
	})
	t.Run("a file past the read bound proves nothing, even with the receipt near the start", func(t *testing.T) {
		// The bound is the contract's fallback trigger: a cold file already
		// past it proves nothing even though a matching record sits right
		// after the header, so no window read spends more than the bound.
		path := writeCopilotEventsFile(t, copilotHeader(copilotCounterSession)+"\n"+copilotUserLine(copilotReceiptText, "", true)+"\n")
		f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(copilotReceiptMaxBytes + 1); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if got := window(path); got != -1 {
			t.Fatalf("oversize-with-receipt=%d want -1", got)
		}
	})
	t.Run("a file past the read bound proves nothing", func(t *testing.T) {
		path := writeCopilotEventsFile(t, "")
		f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(copilotReceiptMaxBytes + 1); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if got := window(path); got != -1 {
			t.Fatalf("oversize=%d want -1", got)
		}
	})
	t.Run("a missing file proves nothing", func(t *testing.T) {
		if got := window(filepath.Join(t.TempDir(), "absent.jsonl")); got != -1 {
			t.Fatalf("missing=%d want -1", got)
		}
	})
}
