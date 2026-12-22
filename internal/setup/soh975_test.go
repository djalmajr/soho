package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// rowsWithoutSoho hands jsonjs rows to the raw row filter the writers use, for
// the recognition test in soh669b_test.go, which builds its rows that way.
func rowsWithoutSoho(rows []any, known []string) []any {
	raw := make([]json.RawMessage, len(rows))
	for i, row := range rows {
		raw[i] = json.RawMessage(jsonjs.Stringify(row))
	}
	kept := []any{}
	for _, row := range rawRowsWithoutSoho(raw, known) {
		value, _ := jsonjs.Parse(row)
		kept = append(kept, value)
	}
	return kept
}

const (
	soh975Shared = ".claude/settings.json"
	soh975Local  = ".claude/settings.local.json"
)

// soh975Head is everything before "hooks": each member is one a parse and
// reprint would change (precision, spelling, order, escapes or repetition).
const soh975Head = `{
  "zeta": 9007199254740993,
  "10": 0.1000000000000000055511151231257827,
  "2": 1e3,
  "negativeZero": -0,
  "unicode": "\u00E9 é \/ <&> \ud800",
  "repeat": 1,
  "repeat": 2,
  "permissions": {
    "10": 12345678901234567890,
    "2": 1.50,
    "allow": [
      "Bash(ls)"
    ]
  },
  "env": {
    "B\u0041R": "\u0031",
    "A": 1E+3
  },
  "list": [
    -0.0,
    9007199254740993,
    {
      "10": 1,
      "2": 2
    }
  ],
`

const soh975Tail = `  "after": 1e400
}
`

// soh975Doc places the hooks object members, written at four spaces, between
// the unusual members.
func soh975Doc(hooks string) string {
	return soh975Head + "  \"hooks\": {\n" + hooks + "\n  },\n" + soh975Tail
}

// soh975Entry is one hook entry at ten spaces; extra is raw members.
func soh975Entry(command string, extra ...string) string {
	members := append([]string{`"type": "command"`, `"command": "` + command + `"`}, extra...)
	return "          {\n            " + strings.Join(members, ",\n            ") + "\n          }"
}

// soh975Row is one row at six spaces.
func soh975Row(matcher string, entries ...string) string {
	row := "      {\n"
	if matcher != "" {
		row += "        \"matcher\": \"" + matcher + "\",\n"
	}
	return row + "        \"hooks\": [\n" + strings.Join(entries, ",\n") + "\n        ]\n      }"
}

func soh975Event(name string, rows ...string) string {
	return "    \"" + name + "\": [\n" + strings.Join(rows, ",\n") + "\n    ]"
}

func soh975Events(events ...string) string { return strings.Join(events, ",\n") }

var (
	soh975Reminder = soh975Event("UserPromptSubmit", soh975Row("", soh975Entry("soho hook reminder")))
	soh975Doctor   = soh975Event("SessionStart", soh975Row("", soh975Entry("soho hook doctor")))
	soh975Stop     = soh975Event("Stop", soh975Row("", soh975Entry("soho hook stop")))
)

// soh975Foreign is another tool's event, with its own unusual values.
var soh975Foreign = soh975Event("PreToolUse", soh975Row("Bash", soh975Entry(`other-tool \u0061\/b`, `"timeout": 9007199254740993`)))

func soh975Setup(t *testing.T, ctx *core.Config, env platform.Env, root string, args ...string) string {
	t.Helper()
	code, out, msg := runSetupWrite(args, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup %v: code=%d out=%s msg=%s", args, code, out, msg)
	}
	return out
}

func soh975Read(t *testing.T, root, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func soh975Want(t *testing.T, root, rel, want string) {
	t.Helper()
	if got := soh975Read(t, root, rel); got != want {
		t.Fatalf("%s differs\n--- got ---\n%s\n--- want ---\n%s", rel, got, want)
	}
}

// soh975Settled is the round trip: after a write, the preview and the decision
// report no change to either Claude file, and a second run changes no byte.
func soh975Settled(t *testing.T, ctx *core.Config, env platform.Env, root string, args ...string) {
	t.Helper()
	local := len(args) > 0 && args[0] == "--local"
	before := claudeDecisionHookSnapshot(t, root)
	for _, decision := range PreviewHooks(env, root, local, &SetupTracking{}) {
		if (decision.Rel == soh975Shared || decision.Rel == soh975Local) && decision.Action != HookFileUnchanged {
			t.Fatalf("preview after the write reports a change: %s action=%d", decision.Rel, decision.Action)
		}
	}
	decision := DecideClaudeHooks(root, local, false, env, &SetupTracking{}, true)
	if decision.Shared.Action != HookFileUnchanged || decision.Local.Action != HookFileUnchanged {
		t.Fatalf("decision after the write reports a change: shared=%d local=%d", decision.Shared.Action, decision.Local.Action)
	}
	soh975Setup(t, ctx, env, root, args...)
	after := claudeDecisionHookSnapshot(t, root)
	for _, rel := range []string{soh975Shared, soh975Local} {
		if before[rel] != after[rel] {
			t.Fatalf("second run changed %s:\n%q\n%q", rel, before[rel], after[rel])
		}
	}
}

// [E1] [E2] [E5]
func TestSoh975SetupKeepsTheTextOfOtherValues(t *testing.T) {
	for _, mode := range []struct {
		name, rel string
		args      []string
	}{{"canonical", soh975Shared, nil}, {"local", soh975Local, []string{"--local"}}} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, mode.rel, soh975Doc(soh975Events("    \"10\": []", "    \"2\": []", soh975Foreign)))
			soh975Setup(t, ctx, env, root, mode.args...)
			soh975Want(t, root, mode.rel, soh975Doc(soh975Events("    \"10\": []", "    \"2\": []", soh975Foreign, soh975Reminder, soh975Doctor, soh975Stop)))
			soh975Settled(t, ctx, env, root, mode.args...)
		})
	}
}

// [E4] another tool's entries stay as written when the soho entry of their
// group is kept, dropped as a repeat or rewritten.
func TestSoh975SetupKeepsForeignEntriesBesideSohoEntries(t *testing.T) {
	other := soh975Entry(`other-tool \u0070rompt`, `"weight": 1.50`, `"10": -0`, `"2": 1e3`)
	wrapped := "command -v soho >/dev/null || exit 0; soho hook doctor"
	seed := soh975Doc(soh975Events(
		soh975Event("UserPromptSubmit", soh975Row("*", other, soh975Entry("soho hook reminder", `"timeout": 1.50`), soh975Entry("soho hook reminder"))),
		soh975Event("SessionStart", soh975Row("startup", soh975Entry(wrapped, `"timeout": 9007199254740993`), other)),
	))
	want := soh975Doc(soh975Events(
		soh975Event("UserPromptSubmit", soh975Row("*", other, soh975Entry("soho hook reminder", `"timeout": 1.50`))),
		soh975Event("SessionStart", soh975Row("startup", soh975Entry("soho hook doctor", `"timeout": 9007199254740993`), other)),
		soh975Stop,
	))
	for _, mode := range []struct {
		name, rel string
		args      []string
	}{{"canonical", soh975Shared, nil}, {"local", soh975Local, []string{"--local"}}} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, mode.rel, seed)
			soh975Setup(t, ctx, env, root, mode.args...)
			soh975Want(t, root, mode.rel, want)
			soh975Settled(t, ctx, env, root, mode.args...)
		})
	}
}

// soh975Feedback is a PostToolUse event with another tool's entry beside the
// old feedback hook, and soh975FeedbackGone what is left of it.
var (
	soh975FeedbackOther = soh975Entry("other-tool post", `"n": 1.50`)
	soh975Feedback      = soh975Event("PostToolUse",
		soh975Row("Edit", soh975FeedbackOther, soh975Entry("soho hook feedback")),
		soh975Row("", soh975Entry("soho hook feedback")))
	soh975FeedbackGone = soh975Event("PostToolUse", soh975Row("Edit", soh975FeedbackOther))
)

// [E3] the old feedback hook goes, in both modes.
func TestSoh975FeedbackRemovalKeepsTheText(t *testing.T) {
	for _, mode := range []struct {
		name, rel string
		args      []string
	}{{"canonical", soh975Shared, nil}, {"local", soh975Local, []string{"--local"}}} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, mode.rel, soh975Doc(soh975Events(soh975Feedback, soh975Reminder, soh975Doctor, soh975Stop)))
			soh975Setup(t, ctx, env, root, mode.args...)
			soh975Want(t, root, mode.rel, soh975Doc(soh975Events(soh975FeedbackGone, soh975Reminder, soh975Doctor, soh975Stop)))
			soh975Settled(t, ctx, env, root, mode.args...)
		})
	}
}

// [E3] a local file that holds soho hooks splits them: the shared Stop hook is
// removed or moved, and both files keep the rest of their text.
func TestSoh975StopSplitKeepsTheText(t *testing.T) {
	stopOther := soh975Entry(`other-tool st\u006fp`, `"n": -0`)
	sharedStop := soh975Event("Stop", soh975Row("", stopOther, soh975Entry("soho hook stop")))
	sharedStopGone := soh975Event("Stop", soh975Row("", stopOther))

	for _, test := range []struct {
		name, shared, local, wantShared, wantLocal string
	}{
		{
			// The local file owns one event: it is not added to the shared
			// file, the others are, and Stop goes to the local file.
			name:       "partial split",
			shared:     soh975Events(soh975Foreign, sharedStop),
			local:      soh975Events(soh975Foreign, soh975Reminder),
			wantShared: soh975Events(soh975Foreign, sharedStopGone, soh975Doctor),
			wantLocal:  soh975Events(soh975Foreign, soh975Reminder, soh975Stop),
		},
		{
			name:       "full split",
			shared:     soh975Events(soh975Feedback, sharedStop),
			local:      soh975Events(soh975Reminder, soh975Doctor, soh975Stop),
			wantShared: soh975Events(soh975FeedbackGone, sharedStopGone),
			wantLocal:  soh975Events(soh975Reminder, soh975Doctor, soh975Stop),
		},
		{
			// Both files own an event: only the shared Stop hook goes.
			name:       "overlapping events",
			shared:     soh975Events(soh975Reminder, sharedStop),
			local:      soh975Events(soh975Reminder),
			wantShared: soh975Events(soh975Reminder, sharedStopGone),
			wantLocal:  soh975Events(soh975Reminder, soh975Stop),
		},
		{
			// The shared Stop event held only soho's hook, so the event goes.
			name:       "stop event removed",
			shared:     soh975Events(soh975Foreign, soh975Stop),
			local:      soh975Events(soh975Reminder, soh975Doctor, soh975Stop),
			wantShared: soh975Foreign,
			wantLocal:  soh975Events(soh975Reminder, soh975Doctor, soh975Stop),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, soh975Shared, soh975Doc(test.shared))
			writeLocalSetupFixtureFile(t, root, soh975Local, soh975Doc(test.local))
			soh975Setup(t, ctx, env, root)
			soh975Want(t, root, soh975Shared, soh975Doc(test.wantShared))
			soh975Want(t, root, soh975Local, soh975Doc(test.wantLocal))
			soh975Settled(t, ctx, env, root)
		})
	}
}

// [E2] [E3] setup --local takes the soho hooks out of the shared file.
func TestSoh975LocalMigrationKeepsTheSharedText(t *testing.T) {
	stopOther := soh975Entry(`other-tool st\u006fp`, `"n": -0`)
	root, env, ctx := setupWriteFixture(t)
	writeLocalSetupFixtureFile(t, root, soh975Shared, soh975Doc(soh975Events(
		soh975Foreign, soh975Reminder, soh975Doctor, soh975Feedback,
		soh975Event("Stop", soh975Row("", stopOther, soh975Entry("soho hook stop"))))))
	soh975Setup(t, ctx, env, root, "--local")
	soh975Want(t, root, soh975Shared, soh975Doc(soh975Events(
		soh975Foreign, soh975FeedbackGone, soh975Event("Stop", soh975Row("", stopOther)))))
	soh975Settled(t, ctx, env, root, "--local")
}

// An escaped name is still "hooks", and keeps its spelling. Of a repeated
// "hooks" member the last one is the one in force, as before: it receives the
// soho rows, and the earlier one stays as written.
func TestSoh975SetupReadsTheHooksMemberInForce(t *testing.T) {
	events := soh975Events(soh975Reminder, soh975Doctor, soh975Stop)
	for _, test := range []struct{ name, seed, want string }{
		{
			name: "escaped key",
			seed: "{\n  \"hoo\\u006bs\": {}\n}\n",
			want: "{\n  \"hoo\\u006bs\": {\n" + events + "\n  }\n}\n",
		},
		{
			name: "repeated key",
			seed: "{\n  \"hooks\": {\n    \"Old\": 1.50\n  },\n  \"hooks\": {}\n}\n",
			want: "{\n  \"hooks\": {\n    \"Old\": 1.50\n  },\n  \"hooks\": {\n" + events + "\n  }\n}\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, soh975Shared, test.seed)
			soh975Setup(t, ctx, env, root)
			soh975Want(t, root, soh975Shared, test.want)
			soh975Settled(t, ctx, env, root)
		})
	}
}

// A repeated member that removal empties goes altogether: keeping the earlier
// one would bring back hooks the file no longer had in force.
func TestSoh975RemovalDoesNotReviveAShadowedMember(t *testing.T) {
	root, env, ctx := setupWriteFixture(t)
	writeLocalSetupFixtureFile(t, root, soh975Shared, `{
  "hooks": {
    "Stop": [
      {"hooks": [{"type": "command", "command": "old-tool stop"}]}
    ],
    "Stop": [
      {"hooks": [{"type": "command", "command": "soho hook stop"}]}
    ]
  }
}
`)
	writeLocalSetupFixtureFile(t, root, soh975Local, soh975Doc(soh975Events(soh975Reminder, soh975Doctor, soh975Stop)))
	soh975Setup(t, ctx, env, root)
	soh975Want(t, root, soh975Shared, "{\n  \"hooks\": {}\n}\n")
}

// soh975Ordinary is what setup has always written into a file with nothing
// unusual in it.
func soh975Ordinary(members string, reminder, doctor, stop string, before ...string) string {
	events := soh975Events(append(before,
		soh975Event("UserPromptSubmit", soh975Row("", soh975Entry(reminder))),
		soh975Event("SessionStart", soh975Row("", soh975Entry(doctor))),
		soh975Event("Stop", soh975Row("", soh975Entry(stop))))...)
	return "{\n" + members + "  \"hooks\": {\n" + events + "\n  }\n}\n"
}

// [E6] the written hooks and their layout, by document shape and by what the
// hooks member held. The expected texts are the baseline's output.
func TestSoh975OrdinaryFilesAreWrittenAsBefore(t *testing.T) {
	plain := soh975Ordinary("", "soho hook reminder", "soho hook doctor", "soho hook stop")
	members := "  \"model\": \"opus\",\n  \"permissions\": {\n    \"allow\": [],\n    \"deny\": [\n      \"Read\"\n    ]\n  },\n  \"env\": {},\n"
	withMembers := soh975Ordinary(members, "soho hook reminder", "soho hook doctor", "soho hook stop")
	foreign := soh975Event("PreToolUse", soh975Row("Bash", soh975Entry("other-tool")))
	mixed := soh975Ordinary("", "soho hook reminder", "soho hook doctor", "soho hook stop")
	mixed = strings.Replace(mixed, soh975Entry("soho hook reminder"), soh975Entry("other-tool")+",\n"+soh975Entry("soho hook reminder"), 1)
	oneLine := `{"model":"opus","permissions":{"allow":[ ],"deny":["Read"]},"env":{ }}`
	tabs := "{\n\t\"model\": \"opus\",\n\t\"permissions\": {\n\t\t\"allow\": [],\n\t\t\"deny\": [\"Read\"]\n\t},\n\t\"env\": {}\n}\n"
	absent := "\x00absent"
	for _, test := range []struct {
		name, seed, want string
		args             []string
	}{
		{name: "absent file", seed: absent, want: plain},
		{name: "empty file", seed: "", want: plain},
		{name: "empty object", seed: "{}", want: plain},
		// A file holding only a byte order mark is a blank file.
		{name: "byte order mark only", seed: "\ufeff", want: plain},
		{name: "one line", seed: oneLine, want: withMembers},
		{name: "tabs", seed: tabs, want: withMembers},
		{name: "no final newline", seed: strings.TrimSuffix(withMembers, "\n"), want: withMembers},
		{name: "CRLF", seed: "{\r\n\"model\":\"opus\",\r\n\"permissions\":{\"allow\":[],\"deny\":[\"Read\"]},\r\n\"env\":{}\r\n}\r\n", want: withMembers},
		{name: "hooks empty", seed: `{"hooks":{}}`, want: plain},
		{name: "hooks null", seed: `{"hooks":null}`, want: plain},
		{name: "only soho", seed: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"soho hook stop"}]}]}}`,
			want: "{\n  \"hooks\": {\n" + soh975Events(
				soh975Stop, soh975Reminder, soh975Doctor) + "\n  }\n}\n"},
		{name: "only foreign", seed: `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"other-tool"}]}]}}`,
			want: soh975Ordinary("", "soho hook reminder", "soho hook doctor", "soho hook stop", foreign)},
		{name: "mixed group", seed: `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"other-tool"},{"type":"command","command":"soho hook reminder"}]}]}}`, want: mixed},
		{name: "guarded", seed: "{}", args: []string{"--guard-hooks"}, want: soh975Ordinary("",
			"sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook reminder'",
			"sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook doctor'",
			"sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook stop'")},
		// The same commands written over the plain ones, in their rows.
		{name: "guarded over plain", seed: plain, args: []string{"--guard-hooks"}, want: soh975Ordinary("",
			"sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook reminder'",
			"sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook doctor'",
			"sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook stop'")},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			if test.seed != absent {
				writeLocalSetupFixtureFile(t, root, soh975Shared, test.seed)
			}
			soh975Setup(t, ctx, env, root, test.args...)
			soh975Want(t, root, soh975Shared, test.want)
		})
	}
}

// Files setup cannot merge are refused and left as they are: a wrong type, a
// byte order mark, invalid JSON and nesting past the parser's limit.
func TestSoh975RefusedFilesStayAsWritten(t *testing.T) {
	// A lone surrogate beside every private-use character leaves the reader
	// that decides ownership no placeholder, so it refuses the file.
	var private strings.Builder
	for r := rune(0xe000); r <= 0xf8ff; r++ {
		private.WriteRune(r)
	}
	for name, seed := range map[string]string{
		"no surrogate placeholder": `{"a":"\ud800","b":"` + private.String() + `"}`,
		"hooks wrong type":         `{"hooks":[]}`,
		"hooks false":              `{"hooks":false}`,
		"event wrong type":         `{"hooks":{"Stop":{}}}`,
		"row wrong type":           `{"hooks":{"Stop":[1]}}`,
		"command type":             `{"hooks":{"Stop":[{"hooks":[{"command":1}]}]}}`,
		"top is array":             `[]`,
		"top is null":              `null`,
		"trailing comma":           `{"a":1,}`,
		"byte order mark":          "\ufeff{}",
		"deep nesting":             `{"a":` + strings.Repeat("[", 100000) + strings.Repeat("]", 100000) + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, soh975Shared, seed)
			code, out, msg := runSetupWrite(nil, ctx, env, root)
			if code != 4 || !strings.HasPrefix(msg, "could not merge hooks into ") || !strings.HasSuffix(msg, "settings.json") {
				t.Fatalf("code=%d msg=%q out=%s", code, msg, out)
			}
			soh975Want(t, root, soh975Shared, seed)
		})
	}
}

// soh975DiffLines are the removed and added lines of a printed plan, between
// the named file's heading and the next section.
func soh975DiffLines(t *testing.T, plan, file string) (removed, added []string) {
	t.Helper()
	_, section, found := strings.Cut(plan, "+++ "+file)
	if !found {
		_, section, found = strings.Cut(plan, "\n"+file+"\n")
	}
	if !found {
		t.Fatalf("no diff for %s in:\n%s", file, plan)
	}
	section, _, _ = strings.Cut(section, "\n\n")
	for _, line := range strings.Split(section, "\n") {
		switch {
		case strings.HasPrefix(line, "---"), strings.HasPrefix(line, "+++"):
		case strings.HasPrefix(line, "-"):
			removed = append(removed, line[1:])
		case strings.HasPrefix(line, "+"):
			added = append(added, line[1:])
		}
	}
	return removed, added
}

// [E7] --plan shows the write and nothing else.
func TestSoh975PlanShowsTheWrite(t *testing.T) {
	for _, mode := range []struct {
		name, rel string
		args      []string
	}{{"canonical", soh975Shared, nil}, {"local", soh975Local, []string{"--local"}}} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			seed := soh975Doc(soh975Events(soh975Foreign, soh975Reminder, soh975Doctor))
			writeLocalSetupFixtureFile(t, root, mode.rel, seed)
			out := soh975Setup(t, ctx, env, root, append([]string{"--plan"}, mode.args...)...)
			soh975Want(t, root, mode.rel, seed)
			// The file's full path comes from the product's own root lookup,
			// which may differ from root by a symbolic link.
			file := claudeSettingsPath(platform.ProjectRoot(env, root), mode.rel == soh975Local)
			removed, added := soh975DiffLines(t, out, file)
			soh975Setup(t, ctx, env, root, mode.args...)
			written := soh975Read(t, root, mode.rel)
			// Only the added Stop event may differ: no line of the seed goes.
			for _, line := range removed {
				if strings.TrimSpace(line) != "]" {
					t.Fatalf("plan removes %q:\n%s", line, out)
				}
			}
			if len(added) == 0 || !strings.Contains(strings.Join(added, "\n"), "soho hook stop") {
				t.Fatalf("plan does not add the Stop hook: %q\n%s", added, out)
			}
			for _, line := range added {
				if !strings.Contains(written, line+"\n") {
					t.Fatalf("plan adds a line the write does not have: %q", line)
				}
			}
		})
	}
}

// [E7] a current file with unusual values: --dry-run, --plan and the decision
// behind update --plan all report no write.
func TestSoh975PreviewsReportNoWriteForACurrentFile(t *testing.T) {
	current := soh975Doc(soh975Events(soh975Foreign, soh975Reminder, soh975Doctor, soh975Stop))
	for _, mode := range []struct {
		name, rel string
		args      []string
	}{{"canonical", soh975Shared, nil}, {"local", soh975Local, []string{"--local"}}} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			writeLocalSetupFixtureFile(t, root, mode.rel, current)
			file := claudeSettingsPath(platform.ProjectRoot(env, root), mode.rel == soh975Local)
			dry := soh975Setup(t, ctx, env, root, append([]string{"--dry-run"}, mode.args...)...)
			for _, line := range strings.Split(dry, "\n") {
				if strings.HasPrefix(line, "# would") && strings.Contains(line, file) {
					t.Fatalf("dry run announces a write: %q", line)
				}
			}
			plan := soh975Setup(t, ctx, env, root, append([]string{"--plan"}, mode.args...)...)
			if !strings.Contains(plan, "# no change: "+file+"\n") || strings.Contains(plan, "+++ "+file) {
				t.Fatalf("plan does not report %s as unchanged:\n%s", file, plan)
			}
			decision := previewDecision(t, PreviewHooks(env, root, mode.rel == soh975Local, &SetupTracking{}), mode.rel)
			if decision.Action != HookFileUnchanged {
				t.Fatalf("preview reports action %d", decision.Action)
			}
			soh975Setup(t, ctx, env, root, mode.args...)
			soh975Want(t, root, mode.rel, current)
		})
	}
}

// A managed event that holds only another tool's rows in the shared file stays
// as written, and gains no soho row, when the local file owns that event.
func TestSoh975ForeignOnlyManagedEventStays(t *testing.T) {
	foreign := soh975Event("UserPromptSubmit",
		"      null", soh975Row("*", soh975Entry(`other-tool \u0061`, `"n": 9007199254740993`)))
	t.Run("local migration", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		writeLocalSetupFixtureFile(t, root, soh975Shared, soh975Doc(soh975Events(foreign, soh975Stop)))
		soh975Setup(t, ctx, env, root, "--local")
		soh975Want(t, root, soh975Shared, soh975Doc(foreign))
	})
	t.Run("canonical partial split", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		writeLocalSetupFixtureFile(t, root, soh975Shared, soh975Doc(foreign))
		writeLocalSetupFixtureFile(t, root, soh975Local, soh975Doc(soh975Reminder))
		soh975Setup(t, ctx, env, root)
		soh975Want(t, root, soh975Shared, soh975Doc(soh975Events(foreign, soh975Doctor)))
	})
	t.Run("null row beside a removed soho row", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		writeLocalSetupFixtureFile(t, root, soh975Shared, soh975Doc(soh975Event("Stop", "      null", soh975Row("", soh975Entry("soho hook stop")))))
		soh975Setup(t, ctx, env, root, "--local")
		soh975Want(t, root, soh975Shared, soh975Doc(soh975Event("Stop", "      null")))
	})
}
