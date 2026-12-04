package spawn

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// The worker-context half of the #565 consumer tests: the harness in the
// worker's execution context, played by this test binary re-executed as `grok`
// (the repository's Go-only fixture tooling; a fake CLI drains stdin before it
// writes anything, so it cannot answer a live initialize exchange). The fixture
// records each stage of its own run, so the order the helper performed (request
// in, reply out, stdin closed, exit) is the child's own observation.

const (
	grokWorkerFixtureRoleEnv  = "SOHO_GROK_WORKER_FIXTURE_ROLE"
	grokWorkerFixtureDirEnv   = "SOHO_GROK_WORKER_FIXTURE_DIR"
	grokWorkerFixtureKindEnv  = "SOHO_GROK_WORKER_FIXTURE_KIND"
	grokWorkerFixtureReplyEnv = "SOHO_GROK_WORKER_FIXTURE_REPLY"
	grokWorkerFixtureExitEnv  = "SOHO_GROK_WORKER_FIXTURE_EXIT"
	// grokWorkerFixtureReplyWithoutEnv, when set, is the reply this harness
	// gives when GROK_HOME is absent from its own environment: the profile of a
	// worker whose Grok home was removed. Unset keeps one reply either way.
	grokWorkerFixtureReplyWithoutEnv = "SOHO_GROK_WORKER_FIXTURE_REPLY_WITHOUT_GROK_HOME"
	// grokWorkerFixtureReplyExeDirEnv names a directory whose own harness copy
	// answers with grokWorkerFixtureReplyForExeEnv, whatever the shared reply
	// says. It models two Grok installs that each answer for their own profile,
	// so a case can prove which executable replied.
	grokWorkerFixtureReplyExeDirEnv = "SOHO_GROK_WORKER_FIXTURE_REPLY_EXE_DIR"
	// grokWorkerFixtureReplyForExeEnv carries that copy's own reply.
	grokWorkerFixtureReplyForExeEnv = "SOHO_GROK_WORKER_FIXTURE_REPLY_FOR_EXE" // grokWorkerFixtureKeeperEnv names an unrelated variable a case sets so its
	// record can prove an environment filter left it untouched.
	grokWorkerFixtureKeeperEnv = "SOHO_GROK_WORKER_FIXTURE_KEEPER"
)

// grokProbeRequestLine is the one line the helper writes to the harness.
const grokProbeRequestLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}` + "\n"

// grokWorkerFixtureRecord is one stage of one fixture run.
type grokWorkerFixtureRecord struct {
	Stage   string `json:"stage"`
	Argv    string `json:"argv"`
	Cwd     string `json:"cwd"`
	Path    string `json:"path"`
	GotLine bool   `json:"got_line"`
	SawEOF  bool   `json:"saw_eof"`
	// GrokHome reports whether GROK_HOME was present in the environment this
	// harness ran with, so the record itself proves which profile it answered.
	GrokHome bool `json:"grok_home"`
	// Keeper holds the value of the unrelated variable the harness was told to
	// watch, so the record proves the filter left it in place.
	Keeper string `json:"keeper"`
	// OwnProfile reports that this harness answered with the reply its own
	// install was given (see grokWorkerFixtureReplyExeDirEnv), so the record
	// says which of the two installs replied.
	OwnProfile bool `json:"own_profile"`
}

func init() {
	// The dispatched helper is this same test binary, and it carries the
	// worker context's environment, so the role must not intercept a process
	// that was invoked in the private probe mode: that one runs the helper. The
	// private worker-environment helper mode is not intercepted either: it
	// filters the environment and execs the wrapped program, which then reaches
	// one of these routes with its own argv.
	if os.Getenv(grokWorkerFixtureRoleEnv) == "1" &&
		(len(os.Args) < 2 || (os.Args[1] != kinds.GrokCatalogProbeMode && os.Args[1] != platform.WorkerEnvExecMode)) {
		os.Exit(runGrokWorkerFixture())
	}
}

// runGrokWorkerFixture reads the initialize request, answers per its kind, and
// appends one record line per stage to the fixture directory.
// exit-without-reply is the measured shape a harness takes when its stdin
// closes at once: a clean exit with no reply.
func runGrokWorkerFixture() int {
	dir := os.Getenv(grokWorkerFixtureDirEnv)
	code, _ := strconv.Atoi(os.Getenv(grokWorkerFixtureExitEnv))
	reply := os.Getenv(grokWorkerFixtureReplyEnv)
	// A harness reads the profile its own environment selects. When the case
	// gives a different reply for a harness whose GROK_HOME was removed, that is
	// the answer it gives in that state, and the record says which state it
	// answered for. The fixture parent always gives a non-empty Grok home, so an
	// empty read means the name is gone.
	grokHome := os.Getenv("GROK_HOME") != ""
	if without := os.Getenv(grokWorkerFixtureReplyWithoutEnv); !grokHome && without != "" {
		reply = without
	}
	// A case with two Grok installs names the directory of the install whose
	// reply differs from the shared one. The harness answers with its own reply
	// only when it was started through that install, so the record shows which
	// executable the query really ran.
	ownProfile := false
	if exeDir := os.Getenv(grokWorkerFixtureReplyExeDirEnv); exeDir != "" {
		self := os.Args[0]
		if runtime.GOOS == "windows" {
			self = strings.TrimSuffix(self, ".exe")
		}
		if filepath.Dir(self) == exeDir {
			if own := os.Getenv(grokWorkerFixtureReplyForExeEnv); own != "" {
				reply = own
				ownProfile = true
			}
		}
	}
	record := func(stage string, gotLine, sawEOF bool) {
		rec := grokWorkerFixtureRecord{Stage: stage, Argv: strings.Join(os.Args[1:], " "), Path: os.Getenv("PATH"), GotLine: gotLine, SawEOF: sawEOF, GrokHome: grokHome, Keeper: os.Getenv(grokWorkerFixtureKeeperEnv), OwnProfile: ownProfile}
		if cwd, err := os.Getwd(); err == nil {
			rec.Cwd = cwd
		}
		body, _ := json.Marshal(rec)
		f, err := os.OpenFile(filepath.Join(dir, "probe-calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		_, _ = f.Write(append(body, '\n'))
		_ = f.Close()
	}
	line, readErr := bufio.NewReader(os.Stdin).ReadString('\n')
	if readErr != nil || line != grokProbeRequestLine {
		record("bad-request", false, false)
		return 3
	}
	switch os.Getenv(grokWorkerFixtureKindEnv) {
	case "exit-without-reply":
		record("exit-without-reply", true, false)
		return code
	case "answer":
		// The measured shape of a real harness: it works after reading the
		// request before it answers, and it exits without answering when
		// stdin closes first. The read runs during that work, so a helper
		// that closes stdin at once (instead of after the matching reply)
		// gets the same clean exit with no reply the brief observed.
		eof := make(chan bool, 1)
		reader := bufio.NewReader(os.Stdin)
		go func() {
			_, err := reader.ReadByte()
			eof <- err != nil
		}()
		select {
		case sawEOF := <-eof:
			record("exit-without-reply", true, sawEOF)
			return code
		case <-time.After(150 * time.Millisecond):
		}
		_, _ = os.Stdout.WriteString(reply + "\n")
		record("answered", true, false)
		record("closed", true, <-eof)
		return code
	case "hang":
		_, _ = os.Stdout.WriteString(reply + "\n")
		record("answered", true, false)
		time.Sleep(30 * time.Second)
		return code
	}
	record("unknown-kind", true, false)
	return 3
}

// grokWorkerEnv builds the environment of one worker context whose Grok profile
// answers (or does not) as the case asks: the fixture hard-linked into dir as
// `grok`, and the fixture's own home and temp dirs, so the context shares
// nothing with the caller's.
func grokWorkerEnv(t *testing.T, base platform.Env, dir, kind, reply string, exitCode int) platform.Env {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "grok.exe"), data, 0o700); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Link(self, filepath.Join(dir, "grok")); err != nil {
		t.Fatal(err)
	}
	env := base.Clone()
	env["PATH"] = dir
	env["HOME"] = dir
	env["USERPROFILE"] = dir
	env["TMPDIR"] = dir
	env[grokWorkerFixtureRoleEnv] = "1"
	env[grokWorkerFixtureDirEnv] = dir
	env[grokWorkerFixtureKindEnv] = kind
	env[grokWorkerFixtureReplyEnv] = reply
	env[grokWorkerFixtureExitEnv] = strconv.Itoa(exitCode)
	// A race-instrumented child would pause a second at exit inside the
	// exchange window.
	env["GORACE"] = fakecli.RaceOptions(nil)
	return env
}

// grokWorkerQueries returns the harness queries that reached the worker
// context (each carries the request line the fixture read), whether or not the
// profile answered them.
func grokWorkerQueries(t *testing.T, dir string) []grokWorkerFixtureRecord {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "probe-calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var answered []grokWorkerFixtureRecord
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		var rec grokWorkerFixtureRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		// One record per query, written where the query reached the harness:
		// the reply it sent, or the clean exit with none. The later "closed"
		// record (see grokWorkerClosedEOF) is separate EOF-order evidence.
		if rec.Stage == "answered" || rec.Stage == "exit-without-reply" {
			answered = append(answered, rec)
		}
	}
	return answered
}

// grokWorkerClosedEOF reports the stage record the fixture wrote after its
// stdin reached EOF, for the queries that answered. It is the child's own
// proof that the helper held the exchange open until the reply and closed it
// only then.
func grokWorkerClosedEOF(t *testing.T, dir string) []grokWorkerFixtureRecord {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "probe-calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var closed []grokWorkerFixtureRecord
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		var rec grokWorkerFixtureRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Stage == "closed" {
			closed = append(closed, rec)
		}
	}
	return closed
}

// resolveFixturePath resolves what a child records for a path inside a
// temporary directory (macOS resolves the /var symlink).
func resolveFixturePath(t *testing.T, path string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// callerGrokListing installs the model listing the launcher reads for itself,
// with no rule for a catalog query: a query against the caller's own profile
// exits 127 and shows up in the fake's call log, which no case may allow.
func callerGrokListing(t *testing.T, bin string, ids ...string) {
	t.Helper()
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"log":   filepath.Join(bin, "grok.calls.jsonl"),
		"rules": []map[string]any{{"argv": []string{"models"}, "stdout": strings.Join(ids, "\n") + "\n"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "grok.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOHO_FAKECLI_CONFIG", bin)
}

// callerProbeCalls returns catalog queries recorded against the caller's own
// fake grok: the launcher must never spend one.
func callerProbeCalls(t *testing.T, bin string) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "grok.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var probes []fakecli.Call
	for _, call := range calls {
		if strings.Join(call.Argv, " ") == grokProbeArgv {
			probes = append(probes, call)
		}
	}
	return probes
}

// grokProbeDispatch records one dispatched catalog query and what came back.
type grokProbeDispatch struct {
	req       transport.WorkerExecRequest
	call      transport.Call
	run       platform.RunResult
	body      []byte
	refused   string
	noReceipt bool
}

// stubWorkerExec stands in for the transport's worker-exec round trip the way
// the herdr backend performs it: the dispatched argv runs as a real program in
// the worker context's environment, with the receipt path appended to it, and
// only the receipt file the program publishes is handed back, because that is
// all a pane run reports. mode names what the backend does instead of
// publishing: "refused" (a refusal before dispatch) or "no-receipt" (the
// program ran and its receipt never arrived).
func stubWorkerExec(t *testing.T, workerEnv platform.Env, d *grokProbeDispatch, mode string) {
	t.Helper()
	previous := grokWorkerExec
	t.Cleanup(func() { grokWorkerExec = previous })
	grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
		d.req, d.call, d.refused = req, call, mode
		failed := func(kind transport.FailureKind, message string, res transport.WorkerExecResult) transport.Reply[transport.WorkerExecResult] {
			return transport.Reply[transport.WorkerExecResult]{
				Value:   res,
				Process: transport.ProcessResult{Status: d.run.Status, TimedOut: d.run.TimedOut, Error: d.run.Error},
				Err:     &transport.Failure{Kind: kind, Message: message},
			}
		}
		switch mode {
		case "unavailable":
			return failed(transport.FailureUnavailable, "the worker context could not be reached", transport.WorkerExecResult{})
		case "refused":
			return failed(transport.FailureCommand, "pane run refused an unsafe argument", transport.WorkerExecResult{})
		}
		if req.Receipt == "" {
			t.Fatalf("the catalog query named no receipt path: %+v", req)
		}
		d.run = platform.RunExecutable(req.Argv[0], append(append([]string{}, req.Argv[1:]...), "--receipt", req.Receipt), platform.RunOptions{
			Env:       workerEnv,
			Cwd:       req.Cwd,
			TimeoutMs: int(call.Timeout.Milliseconds()),
		})
		body, err := os.ReadFile(req.Receipt)
		if err != nil || mode == "no-receipt" {
			d.noReceipt = true
			return failed(transport.FailureCommand, "the worker-context program published no receipt", transport.WorkerExecResult{TimedOut: d.run.TimedOut})
		}
		d.body = body
		return transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{Receipt: body}, Valid: true}
	}
}

// grokWorkerFixtureDir is the bin dir of one worker context under a fixture
// root: the fixture's PATH, config dir and temp dir all point here.
func grokWorkerFixtureDir(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, "wctx")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
