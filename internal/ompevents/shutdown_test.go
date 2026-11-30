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

func TestShutdownAssetBytesMatchTemplate(t *testing.T) {
	packaged, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", ShutdownAsset))
	if err != nil {
		t.Fatal(err)
	}
	if string(packaged) != ShutdownBytes {
		t.Fatal("compiled shutdown asset does not match its versioned template")
	}
}

func TestMaterializeShutdownCoreReplacesExactTokens(t *testing.T) {
	state := t.TempDir()
	observer, _, gen, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeShutdownCore(nil, state, gen); err == nil {
		t.Fatal("empty shutdown template was accepted")
	}
	path, err := MaterializeShutdownCore([]byte(ShutdownBytes), state, gen)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(filepath.Dir(observer), ShutdownAsset) {
		t.Fatalf("shutdown asset path=%q", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, stale := range []string{"__SOHO_GENERATION__", "__SOHO_REQUEST_FILE__", "__SOHO_RECEIPT_FILE__", "__SOHO_TERMINAL_EXPR__", "__SOHO_TERMINAL_GUARD__"} {
		if strings.Contains(text, stale) {
			t.Fatalf("unreplaced token %s", stale)
		}
	}
	if !strings.Contains(text, strconv.Quote(gen)) || !strings.Contains(text, strconv.Quote(filepath.Join(filepath.Dir(observer), "shutdown-request.json"))) {
		t.Fatalf("materialized shutdown did not bind its own generation: %q", text)
	}
}

func TestShutdownRequestReceiptAndClearAreRequestScoped(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	observer, eventFile, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeShutdownCore([]byte(ShutdownBytes), state, generation); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if !WriteLaunchState(ctx, state, "worker", LaunchState{Generation: generation, EventFile: eventFile, Terminal: "t7"}) {
		t.Fatal("binding was not written")
	}
	id, err := NewShutdownRequestID()
	if err != nil || !isRequestID(id) {
		t.Fatalf("request id=%q err=%v", id, err)
	}
	request := ShutdownRequest{V: 1, Generation: generation, Terminal: "t7", Session: "01a21f47-1491-71d6-88da-04729910c367",
		PID: 54449, RequestID: id, DeadlineMS: 9999999999999}
	if !WriteShutdownRequest(ctx, state, "worker", request) {
		t.Fatal("owned request was not written")
	}
	if _, ok := ReadShutdownReceipt(ctx, state, "worker", request); ok {
		t.Fatal("receipt accepted before one was written")
	}
	dir := filepath.Dir(observer)
	receipt := ShutdownReceipt{V: 1, Generation: generation, Terminal: "t7", Session: request.Session,
		PID: request.PID, RequestID: id, State: "accepted"}
	body, _ := json.Marshal(receipt)
	if err := os.WriteFile(filepath.Join(dir, "shutdown-receipt.json"), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadShutdownReceipt(ctx, state, "worker", request); !ok || got.State != "accepted" {
		t.Fatalf("receipt=%#v ok=%v", got, ok)
	}
	foreign := request
	foreign.RequestID = strings.Repeat("a", 32)
	if _, ok := ReadShutdownReceipt(ctx, state, "worker", foreign); ok {
		t.Fatal("foreign request id was accepted")
	}
	if !ClearShutdownRequest(ctx, state, "worker", request) {
		t.Fatal("owned request was not cleared")
	}
	if _, err := os.Stat(filepath.Join(dir, "shutdown-request.json")); !os.IsNotExist(err) {
		t.Fatalf("request file still present: %v", err)
	}
}

func TestCleanupAcceptsOnlyOwnedGenerationFiles(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	observer, eventFile, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if !WriteLaunchState(context.Background(), state, "worker", LaunchState{Generation: generation, EventFile: eventFile, Terminal: "t7"}) {
		t.Fatal("binding was not written")
	}
	dir := filepath.Dir(observer)
	for _, name := range []string{ShutdownAsset, "shutdown-request.json", "shutdown-receipt.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !Cleanup(context.Background(), state, "worker", generation) {
		t.Fatal("cleanup refused the exact owned file set")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("generation dir kept: %v", err)
	}
}

func TestCleanupRefusesExtraOrSymlinkedGenerationFile(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	for _, symlink := range []bool{false, true} {
		state := t.TempDir()
		observer, eventFile, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
		if err != nil {
			t.Fatal(err)
		}
		if !WriteLaunchState(context.Background(), state, "worker", LaunchState{Generation: generation, EventFile: eventFile, Terminal: "t7"}) {
			t.Fatal("binding was not written")
		}
		extra := filepath.Join(filepath.Dir(observer), "foreign.ts")
		if symlink {
			if err := os.Symlink(observer, extra); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(extra, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if Cleanup(context.Background(), state, "worker", generation) {
			t.Fatal("cleanup accepted an unowned generation entry")
		}
		if _, err := os.Stat(observer); err != nil {
			t.Fatalf("observer was removed on refusal: %v", err)
		}
	}
}

func newShutdownChannelFixture(t *testing.T) (context.Context, string, string, string, ShutdownRequest) {
	t.Helper()
	state := t.TempDir()
	observer, eventFile, generation, err := MaterializeCore([]byte(ObserverBytes), state, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeShutdownCore([]byte(ShutdownBytes), state, generation); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if !WriteLaunchState(ctx, state, "worker", LaunchState{Generation: generation, EventFile: eventFile, Terminal: "t7"}) {
		t.Fatal("binding was not written")
	}
	id, err := NewShutdownRequestID()
	if err != nil {
		t.Fatal(err)
	}
	request := ShutdownRequest{V: 1, Generation: generation, Terminal: "t7",
		Session: "01a21f47-1491-71d6-88da-04729910c367", PID: 54449, RequestID: id, DeadlineMS: 9999999999999}
	if !WriteShutdownRequest(ctx, state, "worker", request) {
		t.Fatal("request was not written")
	}
	return ctx, state, "worker", filepath.Dir(observer), request
}

func writeReceipt(t *testing.T, dir string, receipt ShutdownReceipt) {
	t.Helper()
	body, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shutdown-receipt.json"), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownReceiptRequiresFullRequestIdentity(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	good := func(req ShutdownRequest) ShutdownReceipt {
		return ShutdownReceipt{V: 1, Generation: req.Generation, Terminal: req.Terminal,
			Session: req.Session, PID: req.PID, RequestID: req.RequestID, State: "accepted"}
	}
	cases := []struct {
		name   string
		change func(*ShutdownReceipt, *ShutdownRequest)
	}{
		{"wrong session", func(r *ShutdownReceipt, _ *ShutdownRequest) { r.Session = "01a21f47-1b84-74f3-b8d8-e034e5987ae9" }},
		{"wrong pid", func(r *ShutdownReceipt, _ *ShutdownRequest) { r.PID++ }},
		{"wrong generation", func(r *ShutdownReceipt, _ *ShutdownRequest) { r.Generation = "11111111111111111111111111111111" }},
		{"wrong terminal", func(r *ShutdownReceipt, _ *ShutdownRequest) { r.Terminal = "t8" }},
		{"unknown reason", func(r *ShutdownReceipt, _ *ShutdownRequest) { r.Reason = "unknown" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, state, name, dir, request := newShutdownChannelFixture(t)
			receipt := good(request)
			tc.change(&receipt, &request)
			writeReceipt(t, dir, receipt)
			if _, ok := ReadShutdownReceipt(ctx, state, name, request); ok {
				t.Fatal("receipt with mismatched identity was accepted")
			}
		})
	}
	t.Run("matching", func(t *testing.T) {
		ctx, state, name, dir, request := newShutdownChannelFixture(t)
		writeReceipt(t, dir, good(request))
		if got, ok := ReadShutdownReceipt(ctx, state, name, request); !ok || got.State != "accepted" {
			t.Fatalf("matching receipt refused: %#v ok=%v", got, ok)
		}
	})
}

func TestShutdownBoundedFilesFailClosed(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	ctx, state, name, dir, request := newShutdownChannelFixture(t)
	receiptPath := filepath.Join(dir, "shutdown-receipt.json")
	for _, body := range []string{"{", strings.Repeat("x", shutdownMaxBytes+1) + "\n"} {
		if err := os.WriteFile(receiptPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadShutdownReceipt(ctx, state, name, request); ok {
			t.Fatalf("malformed receipt of %d bytes was accepted", len(body))
		}
	}
	if err := os.Remove(receiptPath); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "foreign.json")
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, receiptPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadShutdownReceipt(ctx, state, name, request); ok {
		t.Fatal("symlinked receipt was accepted")
	}
	if err := os.Remove(receiptPath); err != nil {
		t.Fatal(err)
	}
	altered := request
	altered.DeadlineMS--
	if ClearShutdownRequest(ctx, state, name, altered) {
		t.Fatal("request with a different deadline was cleared")
	}
	if _, err := os.Stat(filepath.Join(dir, "shutdown-request.json")); err != nil {
		t.Fatalf("unowned clear removed the exact request: %v", err)
	}
}

func TestShutdownAssetInstallsIdlePollingOnLifecycleEvents(t *testing.T) {
	text := ShutdownBytes
	for _, want := range []string{
		`["session_start", "session_switch"]`,
		`api.on(name,`,
		`ctx.setInterval(`,
		`ctx.clearTimer(`,
		`api.on("session_shutdown"`,
		"O_NOFOLLOW",
		"fstatSync(fd)",
		"readSync(fd",
		"MAX_BYTES = 4096",
		"token.dead",
		"active !== token",
		"let answeredID: string | null = null;",
		"if (answeredID === request.request_id) return;",
		`if (refuse(request, "busy")) answeredID = request.request_id;`,
		`if (refuse(request, "expired")) answeredID = request.request_id;`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("shipped shutdown asset is missing %q", want)
		}
	}
	for _, stale := range []string{`api.on("turn_end"`, `api.on("agent_end"`, "let accepted"} {
		if strings.Contains(text, stale) {
			t.Fatalf("shipped shutdown asset still depends on %q", stale)
		}
	}
}
