package cli

// GH-565: the dispatch receipt. A dispatch or amendment that emitted the
// atomic report publication contract records the one documented
// discriminator (taskreport.AtomicReportKey) in the existing task-report
// pointer, without changing invocation flags or settings. The pointer is
// read back through the same parser the wait uses, so the receipt the
// orchestrator gets and the fast path the wait takes are the same fact.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// composedBriefs returns the composed prompt files the dispatch wrote.
func composedBriefs(t *testing.T, f *dispatchHcFixture) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "worker-") || !strings.HasSuffix(name, ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(f.sd, "briefs", name))
		if err != nil {
			t.Fatal(err)
		}
		out[name] = string(raw)
	}
	return out
}

func TestDispatchHcPointerRecordsAtomicReportContract(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
	}...))
	// Keep the Core client and guarded-send parser in the path without
	// tying the pointer assertion to child-process startup time.
	f.scriptDispatchHc(t)
	clock := platform.Now
	var offset time.Duration
	platform.Now = func() time.Time { return clock().Add(offset) }
	t.Cleanup(func() { platform.Now = clock })
	decode := func(out string) map[string]any {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &obj); err != nil {
			t.Fatalf("output=%q: %v", out, err)
		}
		return obj
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("dispatch: exit=%d out=%q stderr=%q", code, out, stderr)
	}
	first := decode(out)
	firstReport, _ := first["report"].(string)
	if firstReport == "" || first["wait_status"] != "submitted" {
		t.Fatalf("dispatch receipt=%v", first)
	}
	pointer := taskreport.ReadTaskReportPointer(f.sd, "worker")
	if pointer == nil {
		t.Fatal("missing pointer after dispatch")
	}
	if !taskreport.PointerAtomicReport(pointer) {
		t.Fatalf("pointer=%s, want the atomic publication discriminator", jsonjs.Stringify(pointer))
	}
	if current, _ := pointer.Get("current"); current != firstReport {
		t.Fatalf("pointer current=%v, want the dispatched report %s", current, firstReport)
	}
	for name, prompt := range composedBriefs(t, f) {
		if !strings.Contains(prompt, "Publish it atomically:") || !strings.Contains(prompt, "completion marker `<!-- soho:report-complete -->`") {
			t.Fatalf("composed brief %s lacks the publish step (with the completion marker) while the pointer records the contract", name)
		}
	}
	// The amendment re-emits the contract: the rewritten pointer keeps the
	// discriminator for the amendment's own report path, and the prior
	// report stays reachable through history.
	if err := os.WriteFile(firstReport, []byte("# First task report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	offset += 5 * time.Second
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nAmend the task.\n# Owned files\n\nnone\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 0 {
		t.Fatalf("amendment: exit=%d out=%q stderr=%q", code, out, stderr)
	}
	amend := decode(out)
	amendReport, _ := amend["report"].(string)
	if amendReport == "" || amendReport == firstReport {
		t.Fatalf("amendment receipt=%v first report=%s", amend, firstReport)
	}
	pointer = taskreport.ReadTaskReportPointer(f.sd, "worker")
	if pointer == nil || !taskreport.PointerAtomicReport(pointer) {
		t.Fatalf("pointer after amendment=%v, want the discriminator", pointer)
	}
	if current, _ := pointer.Get("current"); current != amendReport {
		t.Fatalf("pointer current=%v, want the amendment report %s", current, amendReport)
	}
	if history, _ := pointer.Get("history"); len(history.([]any)) == 0 {
		t.Fatal("amendment pointer lost its history")
	}
	if len(composedBriefs(t, f)) != 2 {
		t.Fatalf("want two composed briefs (dispatch and amendment)")
	}
	for name, prompt := range composedBriefs(t, f) {
		if !strings.Contains(prompt, "Publish it atomically:") || !strings.Contains(prompt, "completion marker `<!-- soho:report-complete -->`") {
			t.Fatalf("composed brief %s lacks the publish step (with the completion marker) while the amendment pointer records the contract", name)
		}
	}
}
