package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-669 stage a: the feedback nudge as the `soho hook feedback` subcommand.
// The tests pin the Python hook's five gates in order (worker, opt-out,
// project, trigger, interval), the silent-on-error contract and the printed
// Claude PostToolUse JSON. Every run is hermetic: commandFixture puts HOME,
// the config dir, the state dir and TMPDIR on temp roots, and the tests assert
// the Python tool's state dir is never created.

// soh669Fixture is the fixture repo of commandFixture plus the soho project
// marker (.agents/soho.conf), so the project gate passes by default and each
// gate test turns exactly its own gate off.
func soh669Fixture(t *testing.T) (platform.Env, string) {
	t.Helper()
	env, cwd := commandFixture(t)
	soh669MarkProject(t, cwd)
	return env, cwd
}

// soh669MarkProject writes the empty project marker that makes cwd a soho
// project for the gate-3 walk.
func soh669MarkProject(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agents", "soho.conf"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// soh669Event is a Claude PostToolUse(Bash) event as the harness pipes it.
func soh669Event(cwd, sessionID, command string) string {
	raw, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"cwd":             cwd,
		"hook_event_name": "PostToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command},
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// soh669Run drives `soho hook feedback` with the given stdin, the way the
// registered hook runs it.
func soh669Run(t *testing.T, env platform.Env, cwd, stdin string) (int, string, string) {
	t.Helper()
	old := hookStdin
	hookStdin = strings.NewReader(stdin)
	defer func() { hookStdin = old }()
	return runIn(t, []string{"hook", "feedback"}, env, cwd)
}

// soh669StampPath is the nudge stamp the hook writes under the state dir.
func soh669StampPath(t *testing.T, env platform.Env, session string) string {
	t.Helper()
	return filepath.Join(env["SOHO_DIR"], "feedback", "nudge-claude-"+session)
}

// soh669AssertPythonStateUntouched asserts the hook never created the Python
// tool's state dir: the nudge stamps live in the soho state dir only.
func soh669AssertPythonStateUntouched(t *testing.T, env platform.Env) {
	t.Helper()
	pythonState := filepath.Join(env["HOME"], ".local", "state", "soho-feedback")
	if _, err := os.Stat(pythonState); !os.IsNotExist(err) {
		t.Fatalf("the Python state dir was created or exists: %s (err=%v)", pythonState, err)
	}
}

// TestSoh669WorkerGate proves gate 1: SOHO_AGENT present, even empty, turns
// the nudge off silently, with no stamp; without it the same event nudges.
func TestSoh669WorkerGate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		set   bool
	}{
		{name: "present_with_value", value: "claude", set: true},
		{name: "present_empty", value: "", set: true},
		{name: "absent", set: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := soh669Fixture(t)
			if tc.set {
				env["SOHO_AGENT"] = tc.value
			}
			code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "worker-gate-1", "soho gc"))
			if code != 0 || stderr != "" {
				t.Fatalf("worker gate: code=%d stderr=%q; want exit 0 and silence", code, stderr)
			}
			if tc.set {
				if out != "" {
					t.Fatalf("worker gate: stdout=%q; want silence with SOHO_AGENT present", out)
				}
				if _, err := os.Stat(soh669StampPath(t, env, "worker-gate-1")); !os.IsNotExist(err) {
					t.Fatalf("worker gate wrote a stamp: err=%v", err)
				}
			} else if !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
				t.Fatalf("worker gate control: stdout=%q; want the nudge JSON without SOHO_AGENT", out)
			}
			soh669AssertPythonStateUntouched(t, env)
		})
	}
}

// TestSoh669OptOutGate proves gate 2: SOHO_HOOKS_OFF or the terminal marker
// turns the nudge off with the spec's stderr line and no stdout; the two
// order cases pin that the worker gate precedes the opt-out notice and the
// opt-out notice precedes the stdin read.
func TestSoh669OptOutGate(t *testing.T) {
	const notice = "soho-hooks: feedback is off for this session (%s)\n"
	for _, tc := range []struct {
		name       string
		prepare    func(t *testing.T, env platform.Env, cwd string)
		wantSource string // the opt-out source named in the stderr line
		wantSilent bool   // gate 1 won: off with nothing printed at all
	}{
		{name: "env_token_feedback", prepare: func(_ *testing.T, env platform.Env, _ string) { env["SOHO_HOOKS_OFF"] = "feedback" }, wantSource: "SOHO_HOOKS_OFF"},
		{name: "env_token_all_in_list", prepare: func(_ *testing.T, env platform.Env, _ string) { env["SOHO_HOOKS_OFF"] = "checklist, all" }, wantSource: "SOHO_HOOKS_OFF"},
		{name: "env_token_case_insensitive", prepare: func(_ *testing.T, env platform.Env, _ string) { env["SOHO_HOOKS_OFF"] = "FEEDBACK" }, wantSource: "SOHO_HOOKS_OFF"},
		{name: "env_token_must_match_exactly", prepare: func(_ *testing.T, env platform.Env, _ string) { env["SOHO_HOOKS_OFF"] = "feedbackx" }},
		{
			name: "marker_feedback",
			prepare: func(t *testing.T, env platform.Env, _ string) {
				env["HC_TERMINAL_ID"] = "t1234567"
				soh669WriteMarker(t, env, "t1234567", "feedback\n")
			},
			wantSource: "marker",
		},
		{
			name: "marker_all",
			prepare: func(t *testing.T, env platform.Env, _ string) {
				env["HC_TERMINAL_ID"] = "t1234567"
				soh669WriteMarker(t, env, "t1234567", "  ALL  \n")
			},
			wantSource: "marker",
		},
		{
			name: "marker_other_terminal",
			prepare: func(t *testing.T, env platform.Env, _ string) {
				env["HC_TERMINAL_ID"] = "t2222222"
				soh669WriteMarker(t, env, "t1111111", "feedback\n")
			},
		},
		{
			name: "marker_invalid_terminal_id",
			prepare: func(t *testing.T, env platform.Env, _ string) {
				env["HC_TERMINAL_ID"] = "x123"
				soh669WriteMarker(t, env, "x123", "feedback\n")
			},
		},
		{
			name: "marker_oversized_ignored",
			prepare: func(t *testing.T, env platform.Env, _ string) {
				env["HC_TERMINAL_ID"] = "t1234567"
				soh669WriteMarker(t, env, "t1234567", strings.Repeat("x", 4097)+"feedback\n")
			},
		},
		{
			name: "order_worker_beats_opt_out",
			prepare: func(_ *testing.T, env platform.Env, _ string) {
				env["SOHO_AGENT"] = ""
				env["SOHO_HOOKS_OFF"] = "feedback"
			},
			wantSilent: true, // gate 1 wins: no opt-out notice, no nudge
		},
		{
			name:       "order_opt_out_beats_malformed_stdin",
			prepare:    func(_ *testing.T, env platform.Env, _ string) { env["SOHO_HOOKS_OFF"] = "feedback" },
			wantSource: "SOHO_HOOKS_OFF", // the notice comes before the stdin read
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := soh669Fixture(t)
			tc.prepare(t, env, cwd)
			stdin := soh669Event(cwd, "opt-out-gate-2", "soho gc")
			if tc.name == "order_opt_out_beats_malformed_stdin" {
				stdin = "not json"
			}
			code, out, stderr := soh669Run(t, env, cwd, stdin)
			if code != 0 {
				t.Fatalf("opt-out gate: code=%d; want exit 0", code)
			}
			if tc.wantSilent {
				if out != "" || stderr != "" {
					t.Fatalf("opt-out gate: out=%q stderr=%q; want silence (the worker gate precedes the opt-out)", out, stderr)
				}
				return
			}
			if tc.wantSource == "" {
				// The gate did not turn the hook off: the nudge still speaks,
				// with nothing on stderr.
				if stderr != "" {
					t.Fatalf("opt-out gate: stderr=%q; want silence", stderr)
				}
				if !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
					t.Fatalf("opt-out gate: stdout=%q; want the nudge", out)
				}
				return
			}
			if out != "" {
				t.Fatalf("opt-out gate: stdout=%q; want no nudge JSON", out)
			}
			if want := fmt.Sprintf(notice, tc.wantSource); stderr != want {
				t.Fatalf("opt-out gate: stderr=%q; want %q", stderr, want)
			}
			soh669AssertPythonStateUntouched(t, env)
		})
	}
}

// soh669WriteMarker writes the terminal off marker under the fixture HOME.
func soh669WriteMarker(t *testing.T, env platform.Env, terminal, content string) {
	t.Helper()
	dir := filepath.Join(env["HOME"], ".local", "state", "soho-hooks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, terminal+".off"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSoh669ProjectGate proves gate 3: off outside a soho project, on inside
// one, off in the soho repository itself (both detections), and the 12-level
// parent walk with its limit.
func TestSoh669ProjectGate(t *testing.T) {
	t.Run("outside_a_soho_project", func(t *testing.T) {
		env, root := commandFixture(t) // no .agents/soho.conf marker
		// The event cwd sits ten directories deep inside the fixture repo, so
		// the walk's twelve levels never reach the temp root's own ancestors:
		// this host's TMPDIR carries a stray .soho/ directory, and the gate
		// must fail on the walk itself, not on the host's temp layout.
		cwd := root
		for i := 1; i <= 10; i++ {
			cwd = filepath.Join(cwd, fmt.Sprintf("deep%d", i))
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "project-gate-outside", "soho gc"))
		if code != 0 || out != "" || stderr != "" {
			t.Fatalf("outside a soho project: code=%d out=%q stderr=%q; want silence", code, out, stderr)
		}
	})

	t.Run("marker_in_a_parent_directory", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		deep := filepath.Join(cwd, "a", "b", "c")
		if err := os.MkdirAll(deep, 0o700); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := soh669Run(t, env, deep, soh669Event(deep, "project-gate-parent", "soho gc"))
		if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
			t.Fatalf("marker in a parent: code=%d out=%q stderr=%q; want the nudge", code, out, stderr)
		}
	})

	t.Run("soho_repository_via_git_config", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		config := filepath.Join(cwd, ".git", "config")
		raw, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, []byte("\n\tremote \"origin\"\t\turl = https://github.com/djalmajr/soho\n")...)
		if err := os.WriteFile(config, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "project-gate-repo", "soho gc"))
		if code != 0 || out != "" || stderr != "" {
			t.Fatalf("soho repository: code=%d out=%q stderr=%q; want silence", code, out, stderr)
		}
	})

	t.Run("soho_repository_via_directories_without_git_config", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		if err := os.Remove(filepath.Join(cwd, ".git", "config")); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{"skills/soho", "internal/dispatch"} {
			if err := os.MkdirAll(filepath.Join(cwd, dir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "project-gate-repo-fallback", "soho gc"))
		if code != 0 || out != "" || stderr != "" {
			t.Fatalf("soho repository fallback: code=%d out=%q stderr=%q; want silence", code, out, stderr)
		}
	})

	t.Run("fallback_needs_both_directories", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		if err := os.Remove(filepath.Join(cwd, ".git", "config")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, "skills", "soho"), 0o700); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "project-gate-fallback-partial", "soho gc"))
		if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
			t.Fatalf("partial fallback: code=%d out=%q stderr=%q; want the nudge", code, out, stderr)
		}
	})

	// The walk checks the cwd and at most 11 parents (the Python hook's
	// range(12)): a marker 11 parents up is found, one 12 up is not.
	for _, tc := range []struct {
		name      string
		depth     int
		wantNudge bool
	}{
		{name: "walk_finds_marker_11_parents_up", depth: 11, wantNudge: true},
		{name: "walk_stops_past_12_parents_up", depth: 12, wantNudge: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := soh669Fixture(t)
			root := t.TempDir()
			project := filepath.Join(root, "project")
			soh669MarkProject(t, project)
			cwd := project
			for i := 0; i < tc.depth; i++ {
				cwd = filepath.Join(cwd, fmt.Sprintf("d%d", i))
			}
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "project-gate-walk", "soho gc"))
			if code != 0 || stderr != "" {
				t.Fatalf("walk depth %d: code=%d stderr=%q", tc.depth, code, stderr)
			}
			if tc.wantNudge && !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
				t.Fatalf("walk depth %d: stdout=%q; want the nudge", tc.depth, out)
			}
			if !tc.wantNudge && out != "" {
				t.Fatalf("walk depth %d: stdout=%q; want silence past the 12-level limit", tc.depth, out)
			}
		})
	}
}

// TestSoh669TriggerGate proves gate 4: the trigger regex matches the release
// close and gc commands and nothing else, and only a Bash call reaches it.
func TestSoh669TriggerGate(t *testing.T) {
	matches := []string{
		"soho gc",
		"soho   release   soh1 --close",
		"cd /tmp && soho gc",
		"time soho gc",
		"soho release --close",
	}
	noMatches := []string{
		"soho release soh1",
		"soho release a\n--close",
		"soho gced",
		"soho status",
		"xsoho gc",
		// The prefix class is a shell separator or whitespace: an opening
		// quote before soho is neither, so the wrapped command does not
		// trigger — exactly as the Python hook's TRIGGER reads.
		"bash -c 'soho release a --close'",
		"",
	}
	for i, command := range matches {
		t.Run(fmt.Sprintf("match_%d", i), func(t *testing.T) {
			env, cwd := soh669Fixture(t)
			session := fmt.Sprintf("trigger-match-%d", i)
			code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, session, command))
			if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
				t.Fatalf("trigger %q: code=%d out=%q stderr=%q; want the nudge", command, code, out, stderr)
			}
		})
	}
	for i, command := range noMatches {
		t.Run(fmt.Sprintf("no_match_%d", i), func(t *testing.T) {
			env, cwd := soh669Fixture(t)
			session := fmt.Sprintf("trigger-no-match-%d", i)
			code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, session, command))
			if code != 0 || out != "" || stderr != "" {
				t.Fatalf("trigger %q: code=%d out=%q stderr=%q; want silence", command, code, out, stderr)
			}
		})
	}
	t.Run("non_bash_tool_never_triggers", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		raw, err := json.Marshal(map[string]any{
			"session_id": "trigger-tool", "cwd": cwd, "hook_event_name": "PostToolUse",
			"tool_name": "Read", "tool_input": map[string]any{"command": "soho gc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		code, out, stderr := soh669Run(t, env, cwd, string(raw))
		if code != 0 || out != "" || stderr != "" {
			t.Fatalf("non-Bash tool: code=%d out=%q stderr=%q; want silence", code, out, stderr)
		}
	})
}

// TestSoh669IntervalGate proves gate 5 with an injected clock: the second
// call within 30 minutes is silent, the nudge speaks again once the interval
// passed (exactly 30 minutes included, as the Python hook's strict <), the
// stamp is per harness and session, and the session id is sanitized.
func TestSoh669IntervalGate(t *testing.T) {
	old := platform.Now
	t.Cleanup(func() { platform.Now = old })
	base := time.Unix(1700000000, 0)
	platform.Now = func() time.Time { return base }

	env, cwd := soh669Fixture(t)
	const session = "interval-session"
	stamp := soh669StampPath(t, env, session)

	// First call: the nudge speaks and writes the stamp.
	code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, session, "soho gc"))
	if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
		t.Fatalf("first call: code=%d out=%q stderr=%q; want the nudge", code, out, stderr)
	}
	raw, err := os.ReadFile(stamp)
	if err != nil {
		t.Fatalf("stamp not written: %v", err)
	}
	if string(raw) != "1700000000" {
		t.Fatalf("stamp content=%q; want the injected Unix seconds", raw)
	}

	// 29 minutes later: silent, and the stamp untouched.
	platform.Now = func() time.Time { return base.Add(29 * time.Minute) }
	code, out, stderr = soh669Run(t, env, cwd, soh669Event(cwd, session, "soho gc"))
	if code != 0 || out != "" || stderr != "" {
		t.Fatalf("second call within the interval: code=%d out=%q stderr=%q; want silence", code, out, stderr)
	}
	raw, err = os.ReadFile(stamp)
	if err != nil || string(raw) != "1700000000" {
		t.Fatalf("stamp rewritten inside the interval: %q err=%v", raw, err)
	}

	// Exactly 30 minutes: the Python hook's strict < speaks again.
	platform.Now = func() time.Time { return base.Add(30 * time.Minute) }
	code, out, stderr = soh669Run(t, env, cwd, soh669Event(cwd, session, "soho gc"))
	if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
		t.Fatalf("call at exactly 30 minutes: code=%d out=%q stderr=%q; want the nudge", code, out, stderr)
	}
	raw, err = os.ReadFile(stamp)
	if err != nil || string(raw) != fmt.Sprint(base.Add(30*time.Minute).Unix()) {
		t.Fatalf("stamp after the interval: %q err=%v", raw, err)
	}

	// Another session at the same moment: its own stamp, the nudge speaks.
	platform.Now = func() time.Time { return base.Add(31 * time.Minute) }
	code, out, stderr = soh669Run(t, env, cwd, soh669Event(cwd, "other-session", "soho gc"))
	if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
		t.Fatalf("other session: code=%d out=%q stderr=%q; want the nudge", code, out, stderr)
	}

	// Sanitization: "s 1" and "s!1" both key to "s1", sharing the stamp.
	code, _, _ = soh669Run(t, env, cwd, soh669Event(cwd, "s 1", "soho gc"))
	if code != 0 {
		t.Fatalf("sanitized session first call: code=%d", code)
	}
	if _, err := os.Stat(soh669StampPath(t, env, "s1")); err != nil {
		t.Fatalf("sanitized stamp missing: %v", err)
	}
	platform.Now = func() time.Time { return base.Add(32 * time.Minute) }
	code, out, _ = soh669Run(t, env, cwd, soh669Event(cwd, "s!1", "soho gc"))
	if code != 0 || out != "" {
		t.Fatalf("sanitized session within the interval: code=%d out=%q; want silence sharing the stamp", code, out)
	}

	// A missing session id keys to "unknown".
	platform.Now = func() time.Time { return base.Add(33 * time.Minute) }
	anon, err := json.Marshal(map[string]any{"cwd": cwd, "hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": "soho gc"}})
	if err != nil {
		t.Fatal(err)
	}
	code, out, _ = soh669Run(t, env, cwd, string(anon))
	if code != 0 || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
		t.Fatalf("anonymous session: code=%d out=%q; want the nudge", code, out)
	}
	if _, err := os.Stat(soh669StampPath(t, env, "unknown")); err != nil {
		t.Fatalf("unknown-session stamp missing: %v", err)
	}

	soh669AssertPythonStateUntouched(t, env)
}

// TestSoh669MalformedStdin proves the silent contract: any stdin that is not
// the JSON of an event exits 0 with no output on either stream.
func TestSoh669MalformedStdin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stdin string
	}{
		{name: "empty", stdin: ""},
		{name: "plain_text", stdin: "not json"},
		{name: "array", stdin: "[]"},
		{name: "string", stdin: `"a string"`},
		{name: "number", stdin: "123"},
		{name: "truncated_object", stdin: "{\"cwd\":"},
		{name: "null", stdin: "null"},
		{name: "wrong_field_type", stdin: `{"tool_name": 5}`},
		{name: "wrong_tool_input_type", stdin: `{"tool_input": "x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := soh669Fixture(t)
			code, out, stderr := soh669Run(t, env, cwd, tc.stdin)
			if code != 0 || out != "" || stderr != "" {
				t.Fatalf("malformed stdin %s: code=%d out=%q stderr=%q; want exit 0 and silence", tc.name, code, out, stderr)
			}
			if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], "feedback")); !os.IsNotExist(err) {
				t.Fatalf("malformed stdin %s created state: err=%v", tc.name, err)
			}
		})
	}
}

// TestSoh669PassPrintsHookJSON proves the printed contract: one Claude
// PostToolUse JSON line whose note follows the project config (SOH-669
// stage c: the default ask note describes the candidate issue to the user
// and files it on the feedback_repo repository), and the event's command
// text never echoed back (it is matched, never executed or returned).
func TestSoh669PassPrintsHookJSON(t *testing.T) {
	env, cwd := soh669Fixture(t)
	const marker = "INJECTED-CMD-MARKER"
	code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "print-contract", "soho gc # "+marker))
	if code != 0 || stderr != "" {
		t.Fatalf("print contract: code=%d stderr=%q; want exit 0 and no stderr", code, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("print contract: stdout has %d lines (%q); want exactly one JSON line", len(lines), out)
	}
	var parsed hookFeedbackOutput
	if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
		t.Fatalf("print contract: stdout is not JSON: %v (%q)", err, lines[0])
	}
	if parsed.HookSpecificOutput.HookEventName != "PostToolUse" {
		t.Fatalf("print contract: hookEventName=%q; want PostToolUse", parsed.HookSpecificOutput.HookEventName)
	}
	note := parsed.HookSpecificOutput.AdditionalContext
	for _, want := range []string{
		"describe the candidate issue to the user",
		"and, with their yes, file it",
		"following the skill's \"Improving this skill\" section",
	} {
		if !strings.Contains(note, want) {
			t.Fatalf("note missing %q in %q", want, note)
		}
	}
	if strings.Contains(out, marker) {
		t.Fatalf("the event command text was echoed back: %q", out)
	}
	soh669AssertPythonStateUntouched(t, env)
}

// TestSoh669HookHelpLine pins the usage line and the subcommand routing: the
// hook help names feedback, and a flag or an unknown subcommand keeps the
// family's usage refusal.
func TestSoh669HookHelpLine(t *testing.T) {
	env, cwd := soh669Fixture(t)
	code, out, stderr := runIn(t, []string{"hook", "--help"}, env, cwd)
	if code != 0 || stderr != "" {
		t.Fatalf("hook --help: code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{"soho hook reminder|doctor|inbound|feedback|stop", "PostToolUse(Bash)", "30 minutes"} {
		if !strings.Contains(out, want) {
			t.Fatalf("hook --help missing %q in %q", want, out)
		}
	}
	code, out, stderr = runIn(t, []string{"hook", "feedback", "--codex"}, env, cwd)
	if code != 2 || out != "" || !strings.Contains(stderr, "usage: hook reminder|doctor|inbound|feedback|stop") {
		t.Fatalf("hook feedback --codex: code=%d out=%q stderr=%q; want the usage refusal", code, out, stderr)
	}
	code, out, stderr = runIn(t, []string{"hook", "bogus"}, env, cwd)
	if code != 2 || out != "" || !strings.Contains(stderr, "usage: hook reminder|doctor|inbound|feedback|stop") {
		t.Fatalf("hook bogus: code=%d out=%q stderr=%q; want the usage refusal", code, out, stderr)
	}
}

// TestSoh669NowriteSilent proves the SOHO_NOWRITE=1 case (review F1 of the
// SOH-669 stage-a slice): the read-only gate admits `hook feedback`, and the
// hook itself writes nothing under it — exit 0 with no output on either
// stream, no stamp and no feedback state dir. The finding's probe combination
// (SOHO_AGENT set too) stays silent, the flagged form stays refused (the
// one-argument form only), and the control proves the same event nudges and
// stamps without the flag, so the silence is the read-only mode's, not a
// dead hook.
func TestSoh669NowriteSilent(t *testing.T) {
	t.Run("nowrite_exit0_silent_no_stamp", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		env["SOHO_NOWRITE"] = "1"
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "nowrite-1", "soho gc"))
		if code != 0 {
			t.Fatalf("SOHO_NOWRITE=1: code=%d; want the read-only gate to admit `hook feedback` with exit 0, not the refusal", code)
		}
		if out != "" || stderr != "" {
			t.Fatalf("SOHO_NOWRITE=1: out=%q stderr=%q; want silence on both streams", out, stderr)
		}
		if _, err := os.Stat(soh669StampPath(t, env, "nowrite-1")); !os.IsNotExist(err) {
			t.Fatalf("SOHO_NOWRITE=1 wrote a stamp: err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], "feedback")); !os.IsNotExist(err) {
			t.Fatalf("SOHO_NOWRITE=1 created the feedback state dir (MkdirAll): err=%v", err)
		}
		soh669AssertPythonStateUntouched(t, env)
	})
	t.Run("nowrite_with_soho_agent_stays_silent", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		env["SOHO_NOWRITE"] = "1"
		env["SOHO_AGENT"] = "w1"
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "nowrite-agent", "soho gc"))
		if code != 0 || out != "" || stderr != "" {
			t.Fatalf("SOHO_NOWRITE=1 with SOHO_AGENT (the finding's probe combination): code=%d out=%q stderr=%q; want exit 0 and silence", code, out, stderr)
		}
		if _, err := os.Stat(soh669StampPath(t, env, "nowrite-agent")); !os.IsNotExist(err) {
			t.Fatalf("SOHO_NOWRITE=1 with SOHO_AGENT wrote a stamp: err=%v", err)
		}
	})
	t.Run("nowrite_rejects_the_flagged_form", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		env["SOHO_NOWRITE"] = "1"
		old := hookStdin
		hookStdin = strings.NewReader(soh669Event(cwd, "nowrite-flag", "soho gc"))
		defer func() { hookStdin = old }()
		code, _, stderr := runIn(t, []string{"hook", "feedback", "--codex"}, env, cwd)
		if code != 2 || !strings.Contains(stderr, "SOHO_NOWRITE=1 is read-only") {
			t.Fatalf("hook feedback --codex under SOHO_NOWRITE=1: code=%d stderr=%q; want the read-only refusal (the one-argument form only)", code, stderr)
		}
	})
	t.Run("control_without_nowrite_nudges_and_stamps", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "nowrite-control", "soho gc"))
		if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
			t.Fatalf("control: code=%d out=%q stderr=%q; want the nudge without SOHO_NOWRITE", code, out, stderr)
		}
		if _, err := os.Stat(soh669StampPath(t, env, "nowrite-control")); err != nil {
			t.Fatalf("control stamp missing: %v", err)
		}
	})
}
