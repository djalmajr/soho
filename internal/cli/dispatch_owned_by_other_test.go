package cli

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-711 F4/E5: dispatch's waited output forwards `owned_by_other` from
// the settled wait line, next to `outside_owned`, in both emitters.
// `uncited_changed` keeps its pre-existing absence (out of scope).

func ownedByOtherFixtureLast() *jsonjs.Object {
	return jsonjs.O(
		"status", "done",
		"outside_owned", []any{"forbidden.go"},
		"owned_by_other", jsonjs.O("src/b.go", "other-worker"),
		"uncited_changed", []any{"src/b.go"},
	)
}

func assertOwnedByOtherForwarded(t *testing.T, out string) {
	t.Helper()
	v, err := jsonjs.Parse([]byte(out))
	if err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	obj := v.(*jsonjs.Object)
	got, present := obj.Get("owned_by_other")
	if !present || jsonjs.Stringify(got) != `{"src/b.go":"other-worker"}` {
		t.Fatalf("owned_by_other not forwarded: %s", out)
	}
	if outside, present := obj.Get("outside_owned"); !present || jsonjs.Stringify(outside) != `["forbidden.go"]` {
		t.Fatalf("outside_owned changed alongside: %s", out)
	}
	if _, present := obj.Get("uncited_changed"); present {
		t.Fatalf("uncited_changed forwarding changed (out of scope): %s", out)
	}
}

func captureEmitterStdout(t *testing.T, emit func() int) (string, int) {
	t.Helper()
	var out bytes.Buffer
	saved := platform.Stdout
	platform.Stdout = &out
	t.Cleanup(func() { platform.Stdout = saved })
	code := emit()
	return out.String(), code
}

func TestDispatchForwardsOwnedByOther(t *testing.T) { // E5
	root := t.TempDir()
	out, code := captureEmitterStdout(t, func() int {
		return emitDispatchResult("worker", "implementer", "codex",
			filepath.Join(root, "brief.md"), filepath.Join(root, "report.md"), filepath.Join(root, "task.md"),
			"done", false, ownedByOtherFixtureLast(), 0, root, false, false)
	})
	if code != 0 {
		t.Fatalf("exit=%d out=%s", code, out)
	}
	assertOwnedByOtherForwarded(t, out)
}

func TestDuplicateDispatchForwardsOwnedByOther(t *testing.T) { // E5, history emitter
	root := t.TempDir()
	dup := &dispatchDuplicate{composed: filepath.Join(root, "brief.md"), report: filepath.Join(root, "report.md"), taskReport: filepath.Join(root, "task.md"), duplicateOf: "prior-brief"}
	out, code := captureEmitterStdout(t, func() int {
		return emitDuplicateDispatchResult("worker", "implementer", "codex", dup, ownedByOtherFixtureLast(), 0, root, dispatchWriter{})
	})
	if code != 0 {
		t.Fatalf("exit=%d out=%s", code, out)
	}
	assertOwnedByOtherForwarded(t, out)
}
