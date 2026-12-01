package core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// shippedBackgroundPatternClaude is the default the skill ships for claude
// (DJA-405): a still screen counting a background shell or Monitor.
const shippedBackgroundPatternClaude = `\d+ (shells?|monitors?)(, \d+ (shells?|monitors?))* still running|· \d+ (shells?|monitors?)(, \d+ (shells?|monitors?))*( ·|$)`

// shippedBackgroundPatternOpenCode is the default the skill ships for opencode
// (GitHub #549): the live shell counter the prompt footer renders beside the
// first-child shortcut. OpenCode 2.4.0 formats the positive script, subagent
// and shell counts in that order joined with an interpunct behind the
// `session.child.first` shortcut (stock key `down`, rendered `↓`), so the
// footer reads `↓ 1 shell`, `↓ 2 shells` or
// `↓ 1 script · 1 subagent · 2 shells`, with a following footer segment or the
// end of the line as its boundary. A zero count is never rendered and a
// script- or subagent-only counter is not a background shell, so neither
// matches.
const shippedBackgroundPatternOpenCode = `↓ (?:[1-9]\d* scripts? · )*(?:[1-9]\d* subagents? · )*[1-9]\d* shells?\b`

func TestBackgroundPatternShippedDefault(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "config.defaults"))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "background_patterns.")
		if !ok {
			continue
		}
		kind, value, ok := strings.Cut(rest, "=")
		if !ok || kind == "" {
			t.Fatalf("a malformed default: %q", line)
		}
		if _, dup := values[kind]; dup {
			t.Fatalf("two defaults for %s", kind)
		}
		values[kind] = value
	}
	if len(values) != 2 || values["claude"] != shippedBackgroundPatternClaude || values["opencode"] != shippedBackgroundPatternOpenCode {
		t.Fatalf("shipped defaults = %#v, want claude %q and opencode %q", values, shippedBackgroundPatternClaude, shippedBackgroundPatternOpenCode)
	}
	cases := []struct {
		kind    string
		pattern string
		matches []string
		passes  []string
	}{
		{
			kind:    "claude",
			pattern: values["claude"],
			matches: []string{
				"✻ Cooked for 7m 37s · done 2:47 PM · 1 shell still running",
				"✻ Cogitated for 40s · done 11:47 AM · 2 monitors still running",
				"⏵⏵ bypass permissions on · PR #121 · 1 shell",
				"⏵⏵ bypass permissions on · 2 monitors · ← 1 agent",
				"done 7:28 PM · 1 shell, 1 monitor still running",
				"· 1 shell, 1 monitor · ← 3 agents",
				"⏵⏵ bypass permissions on · 2 shells, 1 monitor",
			},
			passes: []string{
				"✻ Cooked for 7m 37s · done 2:47 PM",
				"⏵⏵ bypass permissions on · PR #121",
				"I ran 2 monitors and 1 shell in the test",
				"⏵⏵ bypass permissions on · 1 shellfish",
				"the server is still running fine",
				"done 7:28 PM · 1 shell, 1 monitor still",
				"⏵⏵ bypass permissions on · 1 shell, 1 monitors-ish",
			},
		},
		{
			kind:    "opencode",
			pattern: values["opencode"],
			matches: []string{
				// The footer text quoted in GitHub #549.
				"↓ 1 shell",
				// Plural, and a following footer segment (the usage block).
				"↓ 2 shells · 12.3K (4%) · $0.12",
				// The upstream order with the script and subagent counters.
				"↓ 1 script · 1 subagent · 2 shells · $0.12",
				"↓ 1 subagent · 1 shell",
				// The footer's next node, separated by the row gap.
				"↓ 1 shell  ctrl+p commands",
				// A ten-count keeps its digits.
				"↓ 12 shells · $0.12",
			},
			passes: []string{
				// Script and subagent counters alone are no shell.
				"↓ 1 script · 2 subagents · 12.3K (4%)",
				"↓ 1 script",
				"↓ 3 subagents",
				// OpenCode renders no zero count, and a zero is no live task.
				"↓ 0 shells",
				"↓ 1 script · 0 shells",
				// The counters of another kind that carry the same shortcut.
				"↓ 135 tokens",
				"↓ 43k · $0.12",
				// Prose about shells carries no footer shortcut.
				"I ran 2 shells and 1 script in the test",
				"the server is still running fine",
				// A word that only starts like the counter.
				"↓ 1 shellfish",
				"↓ shells",
			},
		},
	}
	for _, c := range cases {
		re, err := regexp.Compile(c.pattern)
		if err != nil {
			t.Fatalf("the shipped %s default does not compile: %v", c.kind, err)
		}
		for _, line := range c.matches {
			if !re.MatchString(line) {
				t.Errorf("%s default does not match %q", c.kind, line)
			}
		}
		for _, line := range c.passes {
			if re.MatchString(line) {
				t.Errorf("%s default matches %q", c.kind, line)
			}
		}
	}
}

func TestBackgroundPatternKeyAndEnv(t *testing.T) {
	env, cwd := fixture(t)
	write(t, filepath.Join(cwd, ".agents", "soho.conf"), "background_patterns.claude=shell\n")
	ctx := LoadConfig(env, cwd)
	if got := Cfg(&ctx, BackgroundPatternKey("claude"), "", env); got != "shell" {
		t.Fatalf("cfg=%q, want shell (file layer)", got)
	}
	env["SOHO_BACKGROUND_PATTERNS_CLAUDE"] = "monitor"
	if got := Cfg(&ctx, BackgroundPatternKey("claude"), "", env); got != "monitor" {
		t.Fatalf("cfg=%q, want monitor (env wins)", got)
	}
	entries := BackgroundPatternEntries(&ctx, env)
	if len(entries) != 2 || entries["claude"].Value != "monitor" || entries["claude"].Source != "env" {
		t.Fatalf("entries=%#v", entries)
	}
	// The shipped opencode default reaches the effective entries through the
	// defaults layer, which is what lets `wait` match an opencode footer.
	if entries["opencode"].Value != shippedBackgroundPatternOpenCode || entries["opencode"].Source != "defaults" {
		t.Fatalf("opencode entry=%#v, want the shipped default from the defaults layer", entries["opencode"])
	}
	// An empty value drops the kind.
	empty := &Config{Entries: map[string]ConfigEntry{"background_patterns_codex": {Value: ""}}}
	if got := BackgroundPatternEntries(empty, platform.Env{}); len(got) != 0 {
		t.Fatalf("empty value in entries: %#v", got)
	}
}

func TestBackgroundPatternConfigKeyOkAndDottedName(t *testing.T) {
	for _, key := range []string{"background_patterns.claude", "background_patterns.codex"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q)=false, want true", key)
		}
	}
	for _, key := range []string{"background_patterns", "background_patterns.", "background_pattern.claude", "Background_patterns.claude"} {
		if ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q)=true, want false", key)
		}
	}
	ctx := &Config{Entries: map[string]ConfigEntry{}}
	if got := DottedKeyName("background_patterns_claude", ctx, platform.Env{}, ""); got != "background_patterns.claude" {
		t.Fatalf("DottedKeyName=%q, want background_patterns.claude", got)
	}
}

func TestConfigListsBackgroundPatternsLikeTheOtherDottedKeys(t *testing.T) {
	env, cwd := fixture(t)
	write(t, filepath.Join(cwd, ".agents", "soho.conf"), "effort.grok=xhigh\nbackground_patterns.claude="+shippedBackgroundPatternClaude+"\n")
	ctx := LoadConfig(env, cwd)
	out, _ := capture(t, func() { CmdConfig(&ctx, env, cwd) })
	wantLine := "background_patterns.claude " + shippedBackgroundPatternClaude + " project"
	lines := strings.Split(out, "\n")
	at, effort := -1, -1
	for i, line := range lines {
		if line == wantLine {
			at = i
		}
		if strings.HasPrefix(line, "effort.grok") {
			effort = i
		}
	}
	if at < 0 {
		t.Fatalf("config lacks the line %q:\n%s", wantLine, out)
	}
	if effort < 0 || at > effort {
		t.Fatalf("background_patterns.claude (line %d) must list before effort.grok (line %d): dotted keys are sorted", at, effort)
	}
	// A key that only exists in the environment is listed under its rebuilt
	// dotted name, as effort.* and context_window.* do.
	env["SOHO_BACKGROUND_PATTERNS_CODEX"] = "busy"
	out, _ = capture(t, func() { CmdConfig(&ctx, env, cwd) })
	found := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "background_patterns.codex") && strings.Contains(line, "busy") && strings.HasSuffix(line, "env") {
			found = true
		}
	}
	if !found {
		t.Fatalf("env-only key not listed under its dotted name:\n%s", out)
	}
}
