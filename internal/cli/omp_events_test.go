package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	ompEventSession    = "01a21ef9-429e-73c3-a9ef-c154bedc9bc8"
	ompEventSessionB   = "01a21efa-429e-73c3-a9ef-c154bedc9bc8"
	ompEventTerminal   = "term-omp-1"
	ompEventGeneration = "aabbccddeeff00112233445566778899"
	ompEventText       = "Read the file /path/brief.md in full and execute it. It contains your role, your brief, and your report contract. When finished, write your report to /path/report.md and reply with exactly that path and nothing else."
	ompEventPath       = "/path/brief.md"
)

func ompEventExp() ompevents.Expectation {
	return ompevents.Expectation{
		Name: "worker", Pane: "w0:p0", Terminal: ompEventTerminal,
		Session: ompEventSession, Generation: ompEventGeneration,
	}
}

func ompDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func ompEventRecord(t *testing.T, typ string, ts int64, change func(*ompevents.Record)) string {
	t.Helper()
	r := ompevents.Record{V: 1, Type: typ, PID: 37460, Session: ompEventSession, Terminal: ompEventTerminal, Generation: ompEventGeneration, TS: ts}
	if change != nil {
		change(&r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func ompEventDir(t *testing.T) (dir, eventFile string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "ws", "omp-events")
	if err := os.MkdirAll(filepath.Join(dir, ompEventGeneration), 0o700); err != nil {
		t.Fatal(err)
	}
	eventFile = filepath.Join(dir, ompEventGeneration, "events.jsonl")
	if err := os.WriteFile(eventFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, eventFile
}

func writeOMPEventBinding(t *testing.T, dir, eventFile string) string {
	t.Helper()
	path := ompEventsStatePath(dir)
	binding, err := json.Marshal(ompevents.LaunchState{Generation: ompEventGeneration, EventFile: eventFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func ompEventsStatePath(dir string) string {
	return filepath.Join(dir, "worker.json")
}

func TestLoadOMPEventLaunch(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	dir, eventFile := ompEventDir(t)
	writeOMPEventBinding(t, dir, eventFile)
	sd := filepath.Dir(dir)
	state, ok := loadOMPEventLaunch(sd, "worker")
	if !ok || state.Generation != ompEventGeneration || state.EventFile != eventFile {
		t.Fatalf("load = %#v, %v", state, ok)
	}
	t.Run("missing", func(t *testing.T) {
		if _, ok := loadOMPEventLaunch(t.TempDir(), "worker"); ok {
			t.Fatal("missing binding admitted")
		}
	})
	t.Run("malformed", func(t *testing.T) {
		_ = os.WriteFile(ompEventsStatePath(dir), []byte("{not json\n"), 0o600)
		if _, ok := loadOMPEventLaunch(sd, "worker"); ok {
			t.Fatal("malformed binding admitted")
		}
	})
	t.Run("no trailing newline", func(t *testing.T) {
		_ = os.WriteFile(ompEventsStatePath(dir), []byte(`{"generation":"`+ompEventGeneration+`","event_file":"`+eventFile+`"}`), 0o600)
		if _, ok := loadOMPEventLaunch(sd, "worker"); ok {
			t.Fatal("incomplete binding shape admitted")
		}
	})
	t.Run("unsafe generation", func(t *testing.T) {
		_ = os.WriteFile(ompEventsStatePath(dir), []byte(`{"generation":"../escape","event_file":"`+eventFile+`"}`+"\n"), 0o600)
		if _, ok := loadOMPEventLaunch(sd, "worker"); ok {
			t.Fatal("unsafe generation admitted")
		}
	})
	t.Run("redirected event file", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "events.jsonl")
		_ = os.WriteFile(outside, nil, 0o600)
		_ = os.WriteFile(ompEventsStatePath(dir), []byte(`{"generation":"`+ompEventGeneration+`","event_file":"`+outside+`"}`+"\n"), 0o600)
		if _, ok := loadOMPEventLaunch(sd, "worker"); ok {
			t.Fatal("redirected event file admitted")
		}
	})
	t.Run("symlink binding", func(t *testing.T) {
		target := filepath.Join(dir, "real.json")
		_ = os.WriteFile(target, []byte("{}\n"), 0o600)
		link := ompEventsStatePath(dir)
		_ = os.Remove(link)
		_ = os.Symlink(target, link)
		if _, ok := loadOMPEventLaunch(sd, "worker"); ok {
			t.Fatal("symlink binding admitted")
		}
	})
}

func TestArmOMPEventProof(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	digest := ompDigest(ompEventText)
	pathDigest := ompDigest(ompEventPath)
	exp := ompEventExp()
	verifyOK := func(context.Context, transport.Call) bool { return true }
	verifyBad := func(context.Context, transport.Call) bool { return false }

	t.Run("accepts matching input with a completed turn", func(t *testing.T) {
		_, eventFile := ompEventDir(t)
		baseline := ompEventRecord(t, "session_start", 10, nil)
		if err := os.WriteFile(eventFile, []byte(baseline), 0o600); err != nil {
			t.Fatal(err)
		}
		proof, cleanup := armOMPEventProof(exp, eventFile, digest, nil, verifyOK)
		defer cleanup()
		if proof == nil {
			t.Fatal("no proof armed")
		}
		appended := ompEventRecord(t, "input", 100, func(r *ompevents.Record) { r.SHA256 = digest }) +
			ompEventRecord(t, "turn_start", 110, nil) + ompEventRecord(t, "turn_end", 120, nil)
		f, err := os.OpenFile(eventFile, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(appended)
		_ = f.Close()
		if !proof() {
			t.Fatal("matching accepted input was not proved")
		}
	})
	t.Run("brief path digest does not match the sent text", func(t *testing.T) {
		_, eventFile := ompEventDir(t)
		appended := ompEventRecord(t, "input", 100, func(r *ompevents.Record) { r.SHA256 = digest }) +
			ompEventRecord(t, "turn_end", 120, nil)
		if err := os.WriteFile(eventFile, []byte(appended), 0o600); err != nil {
			t.Fatal(err)
		}
		proof, cleanup := armOMPEventProof(exp, eventFile, pathDigest, nil, verifyOK)
		defer cleanup()
		if proof == nil || proof() {
			t.Fatal("brief path digest was accepted as the sent text")
		}
	})
	t.Run("post-send identity or row change refuses", func(t *testing.T) {
		_, eventFile := ompEventDir(t)
		appended := ompEventRecord(t, "input", 100, func(r *ompevents.Record) { r.SHA256 = digest }) +
			ompEventRecord(t, "turn_end", 120, nil)
		if err := os.WriteFile(eventFile, []byte(appended), 0o600); err != nil {
			t.Fatal(err)
		}
		proof, cleanup := armOMPEventProof(exp, eventFile, digest, nil, verifyBad)
		defer cleanup()
		if proof == nil || proof() {
			t.Fatal("receipt accepted without the post-send recheck")
		}
	})
	t.Run("rejects stale same-pid generation", func(t *testing.T) {
		_, eventFile := ompEventDir(t)
		appended := ompEventRecord(t, "session_switch", 100, func(r *ompevents.Record) { r.Prev = ompEventSession; r.Session = ompEventSessionB }) +
			ompEventRecord(t, "input", 110, func(r *ompevents.Record) { r.SHA256 = digest; r.Session = ompEventSessionB }) +
			ompEventRecord(t, "turn_end", 120, func(r *ompevents.Record) { r.Session = ompEventSessionB })
		if err := os.WriteFile(eventFile, []byte(appended), 0o600); err != nil {
			t.Fatal(err)
		}
		proof, cleanup := armOMPEventProof(exp, eventFile, digest, nil, verifyOK)
		defer cleanup()
		if proof == nil || proof() {
			t.Fatal("stale generation was accepted")
		}
	})
	t.Run("rejects repeated input", func(t *testing.T) {
		_, eventFile := ompEventDir(t)
		appended := strings.Repeat(ompEventRecord(t, "input", 100, func(r *ompevents.Record) { r.SHA256 = digest }), 2) +
			ompEventRecord(t, "turn_end", 120, nil)
		if err := os.WriteFile(eventFile, []byte(appended), 0o600); err != nil {
			t.Fatal(err)
		}
		proof, cleanup := armOMPEventProof(exp, eventFile, digest, nil, verifyOK)
		defer cleanup()
		if proof == nil || proof() {
			t.Fatal("repeated input was accepted")
		}
	})
}

func TestOMPEventCompactProof(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	dir, eventFile := ompEventDir(t)
	sd := filepath.Dir(dir)
	writeOMPEventBinding(t, dir, eventFile)
	exp := ompEventExp()

	matching := ompEventRecord(t, "session_compact", 150, func(r *ompevents.Record) { r.CompactionID = "89c8e64d" })
	if err := os.WriteFile(eventFile, []byte(matching), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _ := ompEventCompactProof(sd, "worker", exp, "89c8e64d", 100, 200, nil); !ok {
		t.Fatal("matching compact ID was not proved")
	}
	if ok, _ := ompEventCompactProof(sd, "worker", exp, "00000000", 100, 200, nil); ok {
		t.Fatal("mismatched compact ID was proved")
	}
	if ok, _ := ompEventCompactProof(sd, "worker", exp, "89c8e64d", 160, 200, nil); ok {
		t.Fatal("stale compact outside the command window was proved")
	}
	if ok, _ := ompEventCompactProof(sd, "worker", exp, "89c8e64d", 100, 200, nil); !ok {
		t.Fatal("second proof call lost earlier evidence")
	}
}

func TestEvaluateCompactNew(t *testing.T) {
	exp := ompEventExp()
	good := ompEventRecord(t, "session_compact", 150, func(r *ompevents.Record) { r.CompactionID = "89c8e64d" })
	t.Run("manual new id", func(t *testing.T) {
		records, ok := ompevents.Parse([]byte(good))
		if !ok {
			t.Fatal("parse failed")
		}
		if ompevents.EvaluateCompactNew(records, exp, "89c8e64d").Decision != ompevents.Accept {
			t.Fatal("manual compaction not accepted")
		}
	})
	t.Run("automatic is refused", func(t *testing.T) {
		auto := ompEventRecord(t, "session_compact", 150, func(r *ompevents.Record) { r.CompactionID = "89c8e64d"; r.FromExtension = true })
		records, ok := ompevents.Parse([]byte(auto))
		if !ok {
			t.Fatal("parse failed")
		}
		if ompevents.EvaluateCompactNew(records, exp, "89c8e64d").Decision != ompevents.Reject {
			t.Fatal("automatic compaction accepted")
		}
	})
	t.Run("stale id in replaced generation", func(t *testing.T) {
		stale := ompEventRecord(t, "session_compact", 150, func(r *ompevents.Record) { r.CompactionID = "89c8e64d"; r.Session = ompEventSessionB })
		records, ok := ompevents.Parse([]byte(stale))
		if !ok {
			t.Fatal("parse failed")
		}
		if ompevents.EvaluateCompactNew(records, exp, "89c8e64d").Decision != ompevents.Reject {
			t.Fatal("replaced-generation compaction accepted")
		}
	})
}

func setupCompactOMPEvent(t *testing.T, f *compactFixture, session, gen string) string {
	t.Helper()
	sd := filepath.Join(f.root, "state", "ws")
	dir := filepath.Join(sd, "omp-events")
	genDir := filepath.Join(dir, gen)
	if err := os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventFile := filepath.Join(genDir, "events.jsonl")
	if err := os.WriteFile(eventFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{Generation: gen, EventFile: eventFile})
	if err := os.WriteFile(filepath.Join(dir, "worker.json"), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return eventFile
}

func writeCompactOMPJournal(t *testing.T, journal, session string) {
	t.Helper()
	prefix := `{"type":"title","v":1}` + "\n" +
		`{"type":"session","version":3,"id":"` + session + `","timestamp":"2026-11-27T21:46:21.726Z"}` + "\n"
	if err := os.WriteFile(journal, []byte(prefix), 0o600); err != nil {
		t.Fatal(err)
	}
}

// watchCompactOMPWrite appends the native evidence only after the public CLI
// has sent /compact, so both the event and journal baselines are taken before
// the command. A stale run uses a different generation and compaction ID.
func watchCompactOMPWrite(t *testing.T, f *compactFixture, eventFile, journal, session, gen, id string, valid bool) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		callsPath := filepath.Join(f.bin, "herdr.calls.jsonl")
		for time.Now().Before(deadline) {
			calls, err := fakecli.ReadCalls(callsPath)
			if err == nil {
				for _, call := range calls {
					if len(call.Argv) >= 4 && call.Argv[0] == "pane" && call.Argv[1] == "send-text" && call.Argv[3] == "/compact" {
						evGen, evSession, evID := gen, session, id
						if !valid {
							evGen, evID = "ffffffffffffffffffffffffffffffff", "00000000"
						}
						r := ompevents.Record{V: 1, Type: "session_compact", PID: 37460, Session: evSession,
							Terminal: ompEventTerminal, Generation: evGen, TS: time.Now().UnixMilli(), CompactionID: evID}
						body, _ := json.Marshal(r)
						appendFile(eventFile, string(body)+"\n")
						appendFile(journal, `{"type":"compaction","id":"`+evID+`","fromExtension":false}`+"\n")
						return
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
}

func appendFile(path, body string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(body)
	_ = f.Close()
}

// TestDispatchOMPEventReceipt drives the public dispatch with an event-only
// arrival proof: no journal marker, no prompt on screen. The watcher hashes the
// exact text the CLI hands to `agent prompt`, so a brief-path digest cannot
// satisfy it.
func TestDispatchOMPEventReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name        string
		wrongDigest bool
		wantCode    int
		wantStatus  string
	}{
		{"exact sent text", false, 0, "submitted"},
		{"brief path digest refused", true, 15, "not-received"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pane = "w0test:p0a"
			journal := filepath.Join(t.TempDir(), "2026-11-27T21-46-21-726Z_"+ompEventSession+".jsonl")
			writeCompactOMPJournal(t, journal, ompEventSession)
			f := newDispatchArrivalFixture(t, "idle", 1, 1, "", "0", fakecli.Rule{
				Argv: []string{"agent", "get", pane}, Stdout: ompDispatchIdentityJSON(pane, journal),
			})
			dir, eventFile := setupDispatchOMPEvent(t, f, pane, journal)
			watchDispatchOMPInput(t, f, eventFile, tc.wrongDigest)
			_ = dir
			// Replace the codex roster row with an OMP one.
			roster := "worker\t" + pane + "\tomp\timplementer\t\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
			if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, _ := f.run(t, "worker", f.brief, "--no-wait", "--timeout", "5s")
			if code != tc.wantCode || dispatchLastLineStatus(t, out) != tc.wantStatus {
				t.Fatalf("exit=%d want %d status=%q want %q out=%q", code, tc.wantCode, dispatchLastLineStatus(t, out), tc.wantStatus, out)
			}
			calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
			if err != nil {
				t.Fatal(err)
			}
			if sends := countDispatchCalls(calls, "prompt"); sends != 1 {
				t.Fatalf("prompt sends=%d want 1: %#v", sends, calls)
			}
		})
	}
}

func ompDispatchIdentityJSON(pane, journal string) string {
	return `{"result":{"agent":{"name":"worker","agent":"omp","pane_id":"` + pane + `","terminal_id":"term-omp-1","workspace_id":"ws","agent_session":{"kind":"path","source":"herdr:omp","value":"` + journal + `"}}}}`
}

func setupDispatchOMPEvent(t *testing.T, f *dispatchArrivalFixture, pane, journal string) (string, string) {
	t.Helper()
	sd := filepath.Join(f.state, "ws")
	dir := filepath.Join(sd, "omp-events")
	genDir := filepath.Join(dir, ompEventGeneration)
	if err := os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventFile := filepath.Join(genDir, "events.jsonl")
	if err := os.WriteFile(eventFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{Generation: ompEventGeneration, EventFile: eventFile})
	if err := os.WriteFile(filepath.Join(dir, "worker.json"), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = pane
	return dir, eventFile
}

func watchDispatchOMPInput(t *testing.T, f *dispatchArrivalFixture, eventFile string, wrongDigest bool) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		callsPath := filepath.Join(f.bin, "herdr.calls.jsonl")
		for time.Now().Before(deadline) {
			calls, err := fakecli.ReadCalls(callsPath)
			if err == nil {
				for _, call := range calls {
					if len(call.Argv) >= 4 && call.Argv[0] == "agent" && call.Argv[1] == "prompt" && call.Argv[2] == "worker" {
						digest := ompDigest(call.Argv[3])
						if wrongDigest {
							digest = ompDigest(ompEventPath)
						}
						now := time.Now().UnixMilli()
						body := ompEventRecord(t, "input", now, func(r *ompevents.Record) { r.SHA256 = digest })
						body += ompEventRecord(t, "turn_start", now+5, nil)
						body += ompEventRecord(t, "turn_end", now+10, nil)
						appendFile(eventFile, body)
						return
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
}

func TestDispatchOMPPostSendIdentityChangeRefused(t *testing.T) {
	const pane = "w0test:p0a"
	journal := filepath.Join(t.TempDir(), "2026-11-27T21-46-21-726Z_"+ompEventSession+".jsonl")
	writeCompactOMPJournal(t, journal, ompEventSession)
	f := newDispatchArrivalFixture(t, "idle", 1, 1, "", "0",
		fakecli.Rule{Argv: []string{"agent", "get", pane}, Stdout: ompDispatchIdentityJSON(pane, journal)},
	)
	_, eventFile := setupDispatchOMPEvent(t, f, pane, journal)
	rosterPath := filepath.Join(f.state, "ws", "agents.tsv")
	roster := "worker\t" + pane + "\tomp\timplementer\t\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
	if err := os.WriteFile(rosterPath, []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	changedRoster := "worker\t" + pane + "\tomp\timplementer\t\t0\t\tnow\t\ttask\timplementer\t\t\t\tlow\n"
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
			if err == nil {
				for _, call := range calls {
					if len(call.Argv) >= 4 && call.Argv[0] == "agent" && call.Argv[1] == "prompt" {
						now := time.Now().UnixMilli()
						digest := ompDigest(call.Argv[3])
						body := ompEventRecord(t, "input", now, func(r *ompevents.Record) { r.SHA256 = digest })
						body += ompEventRecord(t, "turn_start", now+5, nil)
						body += ompEventRecord(t, "turn_end", now+10, nil)
						appendFile(eventFile, body)
						_ = os.WriteFile(rosterPath, []byte(changedRoster), 0o600)
						configPath := filepath.Join(f.bin, "herdr.json")
						if cfg, err := os.ReadFile(configPath); err == nil {
							changedCfg := strings.Replace(string(cfg), "term-omp-1", "term-replaced", 1)
							_ = os.WriteFile(configPath, []byte(changedCfg), 0o600)
						}
						return
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
	code, out, _ := f.run(t, "worker", f.brief, "--no-wait", "--timeout", "5s")
	if code != 15 || dispatchLastLineStatus(t, out) != "not-received" {
		t.Fatalf("post-send change was accepted: exit=%d out=%q", code, out)
	}
}
