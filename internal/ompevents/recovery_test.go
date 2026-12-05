package ompevents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// GitHub #62 review F2: the model baseline a launch retained by the
// first-use wizard owes its later reuse is taken by CaptureRecoveryModel,
// on the exact identity the recovering dispatch admitted. These fixtures
// answer the generation's model request the way the managed extension
// does, and every hostile or drifting answer must attach nothing.

const recoveryGeneration = "abcdef0123456789abcdef0123456789"

type recoveryFixture struct {
	state  string
	genDir string
	exp    DecisionExpectation
}

func newRecoveryFixture(t *testing.T, mark bool) *recoveryFixture {
	t.Helper()
	state := t.TempDir()
	genDir := filepath.Join(state, "omp-events", recoveryGeneration)
	if err := os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binding := LaunchState{Generation: recoveryGeneration, Terminal: "t7",
		EventFile: filepath.Join(genDir, "events.jsonl")}
	if !WriteLaunchState(context.Background(), state, "worker", binding) {
		t.Fatal("could not write the fixture binding")
	}
	if mark && !MarkStartupRecovery(context.Background(), state, "worker") {
		t.Fatal("could not mark the fixture binding as pending recovery")
	}
	return &recoveryFixture{state: state, genDir: genDir,
		exp: DecisionExpectation{Generation: recoveryGeneration, Terminal: "t7", Session: "opening", PID: 42}}
}

func (f *recoveryFixture) binding(t *testing.T) LaunchState {
	t.Helper()
	state, ok := ReadLaunchState(context.Background(), f.state, "worker")
	if !ok {
		t.Fatal("the fixture binding is unreadable")
	}
	return state
}

// answerModelOnce answers the one model request published under genDir with
// a receipt carrying the request identity as seen by the responder. mutate
// corrupts exactly one identity field to model an answer about a different
// terminal, PID or generation.
func answerModelOnce(t *testing.T, genDir, model, thinking, effective string, levels []string, mutate func(map[string]any)) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(filepath.Join(genDir, ModelRequestFile))
		if err == nil {
			var req map[string]any
			if json.Unmarshal(raw, &req) == nil {
				receipt := map[string]any{"v": 1, "generation": req["generation"], "terminal": req["terminal"],
					"session": req["session"], "pid": req["pid"], "request_id": req["request_id"],
					"model": model, "thinking": thinking, "effective": effective}
				if thinking == "reported" {
					receipt["levels"] = levels
				} else {
					receipt["effective"] = nil
				}
				if mutate != nil {
					mutate(receipt)
				}
				body, _ := json.Marshal(receipt)
				if err := os.WriteFile(filepath.Join(genDir, ModelReceiptFile), append(body, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("no model request was published")
}

func TestCaptureRecoveryModelCapturesReportedBaseline(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	f := newRecoveryFixture(t, true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		answerModelOnce(t, f.genDir, "alpha/shared", "reported", "low", []string{"low", "high"}, nil)
	}()
	defer func() { <-done }()
	if got := CaptureRecoveryModel(context.Background(), f.state, "worker", f.exp); got != RecoveryCaptured {
		t.Fatalf("outcome = %v, want captured", got)
	}
	got := f.binding(t)
	if got.RecoveryPending {
		t.Fatal("the capture must clear the recovery mark in the same write")
	}
	if got.LaunchModel != "alpha/shared" || got.ModelState != "reported" || got.EffectiveAtLaunch != "low" {
		t.Fatalf("baseline not persisted: %+v", got)
	}
}

// GitHub #62 review F3: the recovery sample must obey the caller's deadline,
// not only its own one-second cap. This fixture hands the capture a
// sub-second parent budget and a responder that never answers. The request
// written to disk proves the effective bound: the deadline the query
// publishes must sit inside the parent budget, and the query must return
// early. Swapping only the context the sampler passes onward for a
// background one (the review's mutation) moves the published deadline and
// the elapsed time to the full one-second cap, failing both assertions.
func TestCaptureRecoveryModelParentDeadlineCapsTheQueryBound(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	f := newRecoveryFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	captured := make(chan modelRequest, 1)
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			raw, err := os.ReadFile(filepath.Join(f.genDir, ModelRequestFile))
			if err == nil {
				var req modelRequest
				if json.Unmarshal(raw, &req) == nil {
					captured <- req
					return // never answer: the capture must stop on its own deadline
				}
			}
			time.Sleep(2 * time.Millisecond)
		}
		captured <- modelRequest{}
	}()
	started := time.Now()
	if got := CaptureRecoveryModel(ctx, f.state, "worker", f.exp); got != RecoveryCaptureInconclusive {
		t.Fatalf("outcome = %v, want inconclusive (no receipt inside the parent budget)", got)
	}
	if elapsed := time.Since(started); elapsed > 600*time.Millisecond {
		t.Fatalf("elapsed=%s, want the query to stop with the 250ms parent deadline, not its one-second cap", elapsed)
	}
	req := <-captured
	if want := started.Add(400 * time.Millisecond).UnixMilli(); req.DeadlineMS <= 0 || req.DeadlineMS > want {
		t.Fatalf("published deadline_ms=%d want a positive bound at most %d (the parent budget must bound the query)", req.DeadlineMS, want)
	}
	if got := f.binding(t); !got.RecoveryPending {
		t.Fatal("an expired inconclusive sample must keep the recovery mark")
	}
}

func TestCaptureRecoveryModelCapturesUnsupportedBaseline(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	f := newRecoveryFixture(t, true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		answerModelOnce(t, f.genDir, "alpha/shared", "unsupported", "", nil, nil)
	}()
	defer func() { <-done }()
	if got := CaptureRecoveryModel(context.Background(), f.state, "worker", f.exp); got != RecoveryCaptured {
		t.Fatalf("outcome = %v, want captured", got)
	}
	got := f.binding(t)
	if got.RecoveryPending || got.LaunchModel != "alpha/shared" || got.ModelState != "unsupported" || got.EffectiveAtLaunch != "" {
		t.Fatalf("unsupported baseline not persisted: %+v", got)
	}
}

func TestCaptureRecoveryModelUnavailableReceiptIsInconclusive(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	f := newRecoveryFixture(t, true)
	before := f.binding(t)
	if got := CaptureRecoveryModel(context.Background(), f.state, "worker", f.exp); got != RecoveryCaptureInconclusive {
		t.Fatalf("outcome = %v, want inconclusive when nobody answers", got)
	}
	if after := f.binding(t); after != before {
		t.Fatalf("an unavailable receipt rewrote the binding: %+v -> %+v", before, after)
	}
	if !before.RecoveryPending {
		t.Fatal("fixture precondition: the mark must start set")
	}
}

// TestCaptureRecoveryModelForeignAnswersAttachNothing is the invariant
// (GitHub #62 review F2): a recovery observation never attaches model
// state for a different terminal, PID or generation. Each case corrupts
// exactly one identity field of an otherwise valid receipt; the control is
// the reported capture above, which keeps the mark off with the fields on.
func TestCaptureRecoveryModelForeignAnswersAttachNothing(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "another terminal", mutate: func(r map[string]any) { r["terminal"] = "t8" }},
		{name: "another pid", mutate: func(r map[string]any) { r["pid"] = float64(43) }},
		{name: "another generation", mutate: func(r map[string]any) { r["generation"] = strings.Repeat("c", 32) }},
		{name: "another session", mutate: func(r map[string]any) { r["session"] = "switched" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryFixture(t, true)
			before := f.binding(t)
			done := make(chan struct{})
			go func() {
				defer close(done)
				answerModelOnce(t, f.genDir, "alpha/shared", "reported", "low", []string{"low", "high"}, tc.mutate)
			}()
			defer func() { <-done }()
			if got := CaptureRecoveryModel(context.Background(), f.state, "worker", f.exp); got != RecoveryCaptureInconclusive {
				t.Fatalf("outcome = %v, want inconclusive: an answer about %s proves nothing for this launch", got, tc.name)
			}
			if after := f.binding(t); after != before {
				t.Fatalf("a foreign answer attached model state: %+v -> %+v", before, after)
			}
		})
	}
}

func TestCaptureRecoveryModelRefusesUnmarkedOrForeignBinding(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	t.Run("binding without the mark", func(t *testing.T) {
		f := newRecoveryFixture(t, false)
		before := f.binding(t)
		if got := CaptureRecoveryModel(context.Background(), f.state, "worker", f.exp); got != RecoveryCaptureRejected {
			t.Fatalf("outcome = %v, want rejected: an already confirmed binding gets no model rewrite", got)
		}
		if after := f.binding(t); after != before {
			t.Fatalf("the rejected capture rewrote the binding: %+v -> %+v", before, after)
		}
	})
	t.Run("expectation naming another terminal", func(t *testing.T) {
		f := newRecoveryFixture(t, true)
		before := f.binding(t)
		exp := f.exp
		exp.Terminal = "t8"
		if got := CaptureRecoveryModel(context.Background(), f.state, "worker", exp); got != RecoveryCaptureRejected {
			t.Fatalf("outcome = %v, want rejected: the identity the dispatch admitted is not this binding's", got)
		}
		if after := f.binding(t); after != before {
			t.Fatalf("the rejected capture rewrote the binding: %+v -> %+v", before, after)
		}
	})
	t.Run("expectation naming another generation", func(t *testing.T) {
		f := newRecoveryFixture(t, true)
		before := f.binding(t)
		exp := f.exp
		exp.Generation = strings.Repeat("c", 32)
		if got := CaptureRecoveryModel(context.Background(), f.state, "worker", exp); got != RecoveryCaptureRejected {
			t.Fatalf("outcome = %v, want rejected", got)
		}
		if after := f.binding(t); after != before {
			t.Fatalf("the rejected capture rewrote the binding: %+v -> %+v", before, after)
		}
	})
}
