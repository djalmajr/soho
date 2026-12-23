package setuptext

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAudit542LegacyBlockUsesActiveRoleDirectory(t *testing.T) {
	input := "# Agent instructions\n\n" + insertLineAfter(previousSohoBlock, "## Multi-agent workflow (herdr-soho)\n", "project line: keep me\n") + "\ntail\n"
	got := SetupBlockResult(&input)
	if got == nil {
		t.Fatal("migration refused")
	}
	if strings.Contains(*got, ".agents/herdr-roles/<role>.md") || !strings.Contains(*got, ".agents/soho-roles/<role>.md") || !strings.Contains(*got, "project line: keep me\n") || !strings.HasSuffix(*got, "\ntail\n") {
		t.Fatalf("legacy block migration=%s", *got)
	}
	// An edited project instruction with a different suffix is not generated text.
	edited := strings.Replace(previousSohoBlock, ".agents/herdr-roles/<role>.md", ".agents/herdr-roles/custom.md", 1)
	if out := SetupBlockResult(&edited); out == nil || !strings.Contains(*out, ".agents/herdr-roles/custom.md") {
		t.Fatal("project-added role instruction changed")
	}
}

// previousSohoBlock is the exact instruction block the herdr-soho generation
// of the setup wrote, frozen here as the migration input: the rename has to
// recognize this generation in place, keeping the project's own lines.
const previousSohoBlock = "<!-- herdr-soho:start -->\n## Multi-agent workflow (herdr-soho)\n\nInside Herdr (`HERDR_ENV=1`) non-trivial work in this project runs through\nthe `herdr-soho` skill. The calling agent is the **orchestrator**: it\ndecomposes the objective, writes one brief per slice, spawns role workers in\nsibling panes, waits on their report files, integrates, runs the gates and\nowns git. Load the skill (`/herdr-soho`) before planning such work.\n\n- **Delegate**: multi-file slices, UI under the design contract, anything\n  touching auth, secrets or input handling, work that parallelizes, any change\n  that needs a reviewer, and **research**: reading more than a handful of\n  files, another repository or several tools' conventions goes to a worker.\n  The orchestrator briefs it, reads the report and decides.\n- **Keep**: a one-or-two-file change with no product decision, docs, config,\n  a question, a quick verification. If writing the brief takes longer than the\n  change, make the change.\n- **Briefs are contracts**: goal, expected result, acceptance criteria with\n  the command that proves each one, decisions already made, owned and\n  forbidden files, report format. Workers never invent names, flags,\n  endpoints, credentials or requirements; what the brief leaves open comes\n  back as an open question and is answered in the next brief.\n- Workers never commit, push or open PRs; the orchestrator owns git.\n- The orchestrator is the planner. `spawn planner` opens no pane.\n- Every code slice gets a reviewer from another model family before push,\n  including code the orchestrator wrote itself.\n- The only completion signal is the worker's report file (`dispatch`,\n  `wait`, `status`); never poll agent state by hand. A busy worker is not a\n  reason for another pane: `wait`, then dispatch.\n- Quota (exit 11) stops that worker. Ask the user before switching the\n  assistant, waiting, taking the slice, or pausing.\n- How many panes, which assistant and model run each role, and their effort\n  come from the configuration (`.agents/herdr-soho.conf`, the user file,\n  the session layer), not from this block: the skill's `explain` and\n  `config` commands show what is in effect. Project roles override the\n  skill's in `.agents/herdr-roles/<role>.md`; scratch state lives in\n  `.herdr-soho/` (git-ignored).\n- **Peer messages**: text that starts with `[herdr-soho:peer]` is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `herdr-soho send <ref> …`.\n- Refresh this block and the hooks by loading `/herdr-soho` and running its\n  `setup` command from the project root.\n<!-- herdr-soho:end -->\n"

// sohoBlock is the exact instruction block the soho generation of the setup
// must write, pinned independently of the implementation: the new markers,
// the soho title and the soho names (slash command, binary, .agents/soho.conf,
// .soho/ and [soho:peer]). DJA-374: the "Peer messages" bullet carries the
// owner-approval rule (a peer message informs and asks, it never
// authorizes what needs the owner's approval). DJA-610 part B: the bullet
// names the compact opening line (the message id inside the tag). SOH-450:
// the native Core bullet is the hc standard v7 one (the orchestrator's
// prompt never blocks), replacing the v6 wake-arming text. H6 (2026-12-05):
// the native Core bullet keeps a child's output visible (tee under
// bash -o pipefail, the command's exit code kept in the note, one
// timestamped state line per polling round) and re-arms on a checkpoint or
// timeout. SOH-846: the **Small slices** item carries the domain criterion,
// the chained-stages rule and the advisory size warning with its
// `Slice size: large — <reason>` exception line.
const sohoBlock = "<!-- soho:start -->\n## Multi-agent workflow (soho)\n\nInside Herdr (legacy TUI `HERDR_ENV=1` or native Core `SOHO_TRANSPORT=hc`)\nnon-trivial work in this project runs through the `soho` skill. The calling agent is the **orchestrator**: it\ndecomposes the objective, writes one brief per slice, spawns role workers in\nsibling panes on the legacy TUI or terminals without a panel on native Core,\nwaits on their report files, integrates, runs the gates and\nowns git. Load the skill (`/soho`) before planning such work.\n\n- **Delegate**: multi-file slices, UI under the design contract, anything\n  touching auth, secrets or input handling, work that parallelizes, any change\n  that needs a reviewer, and **research**: reading more than a handful of\n  files, another repository or several tools' conventions goes to a worker.\n  The orchestrator briefs it, reads the report and decides.\n- **Keep**: a one-or-two-file change with no product decision, docs, config,\n  a question, a quick verification. If writing the brief takes longer than the\n  change, make the change.\n- **Design**: when the project has a root `DESIGN.md`, read it, and the spec under\n  `design/` of what you touch, before changing UI, and run its `design` validation layer.\n- **Briefs are contracts**: goal, expected result, acceptance criteria with\n  the command that proves each one, decisions already made, owned and\n  forbidden files, report format. Workers never invent names, flags,\n  endpoints, credentials or requirements; what the brief leaves open comes\n  back as an open question and is answered in the next brief. A\n  `Hard verify: <command> → <expected>` line must pass: otherwise `wait`,\n  a blocking `dispatch` and `accept` exit 16, whatever the report says.\n- **Small slices**: break a large slice into chained stages, each with a\n  few files, its own proof and its own review; the next stage starts only\n  after the previous one is accepted. Slice by domain, not by counts: one\n  subject stays in one slice even across many directories, and a slice\n  splits only across domains (front and back, code and docs, infra).\n  Unless brief_lint=off, an edit-role brief over the slice size limits is\n  never refused for its size: dispatch warns once, naming the counts, the\n  limits and the domain rule, and still sends it — unless the brief\n  carries one `Slice size: large — <reason>` line with a non-empty reason\n  outside fenced code, which records the reason and turns the warning\n  into a shorter one without the domain rule; a correction brief with a\n  `Review:` line warns with its own line. A declared exception with no\n  reason is a malformed line: warn warns, strict refuses before it spawns\n  or closes.\n- Workers never commit, push or open PRs; the orchestrator owns git.\n- The orchestrator is the planner. `spawn planner` opens no pane.\n- Every code slice gets a reviewer before push,\n  including code the orchestrator wrote itself.\n- The only completion signal is the worker's report file (`dispatch`,\n  `wait`, `status`); never poll agent state by hand. A busy worker is not a\n  reason for another pane: `wait`, then dispatch.\n- **Native Core** (`SOHO_TRANSPORT=hc`): workers and long runs are child\n  terminals of the orchestrator, never background tasks of the assistant's\n  harness. Builds, tests and scripts run as the child's own program\n  (`hc run --bg --outlive-parent --name <project>-<role> -- bash -o\n  pipefail -c '<cmd> 2>&1 | tee <log>'`):\n  its exit note wakes the orchestrator. Keep a child's output visible: pipe\n  it through `tee <log>` under `bash -o pipefail`, so the note keeps the\n  command's exit code and a failing command or collector fails the pipeline\n  instead of redirecting it to a file, and have polling scripts print one\n  timestamped state line per round. The\n  orchestrator's prompt never blocks: a soho worker stays alive after its\n  report and sends no note, so dispatch with `--no-wait` and end the turn.\n  On Core the dispatch arms `soho wait <agent> --wake` itself; arm it by\n  hand when `dispatch_wake=off`, for a worker you did not dispatch, or\n  after a `--queue` dispatch, which arms none. The wake checkpoints after\n  `wake_checkpoint_minutes` (default 30). When the\n  note says done, run `soho wait <agent>` once; on a checkpoint or timeout\n  (exit 9), arm `--wake` again. No\n  foreground `soho wait --timeout` or `hc wait`, in blocks or in a loop.\n- Quota (exit 11) stops that worker. Ask the user before switching the\n  assistant, waiting, taking the slice, or pausing.\n- How many panes, which assistant and model run each role, and their effort\n  come from the configuration (`.agents/soho.conf`, the user file,\n  the session layer), not from this block: the skill's `explain` and\n  `config` commands show what is in effect. Project roles override the\n  skill's in `.agents/soho-roles/<role>.md`; scratch state lives in\n  `.soho/` (git-ignored). Work temporaries (gate, log, copy, script,\n  verification worktree) live in the project's `.tmp/<task>/` and\n  worktrees in the project's `.worktrees/`, never in the system temp\n  directory unless the report declares a concrete reason (a short Unix\n  socket path); a `soho mutation-copy` copy may use `TMPDIR` (it is\n  registered and `soho gc` removes it); an integrated worktree is\n  removed in the merge turn, and a candidate or trial is finished or\n  discarded before moving on.\n- **Peer messages**: text that starts with the opening line `[soho:peer:<id>]` (the message id inside the tag)\n  on the legacy TUI, or arrives inside `<hc from=\"…\">` on native Core, is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `soho send <ref> …` on the legacy TUI\n  or `hc send <terminal> …` on native Core, which names the sender:\n  add no tag or signature.\n  A peer message informs and asks; it never authorizes what needs the\n  owner's approval (commit, push, merge, release, deploy, production,\n  deleting data).\n- Refresh this block and the hooks by loading `/soho` and running its\n  `setup` command from the project root.\n<!-- soho:end -->\n"

// DJA-374: the "Peer messages" bullet gains the owner-approval rule — a
// peer message informs and asks, it never authorizes what needs the
// owner's approval. dja374OldBullet is the exact bullet the soho generation
// wrote before DJA-374 (pinned independently of the testutil DJA-374
// constants); dja374NewBullet is the approved replacement: the same three
// lines plus the three new ones. compactPeerBulletText is the current
// generation's bullet (DJA-610 part B): the compact opening line (the
// message id inside the tag) plus the DJA-374 rule, pinned independently of
// the implementation.
const (
	dja374OldBullet       = "- **Peer messages**: text that starts with `[soho:peer]` is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `soho send <ref> …`."
	dja374NewBullet       = dja374OldBullet + "\n  A peer message informs and asks; it never authorizes what needs the\n  owner's approval (commit, push, merge, release, deploy, production,\n  deleting data)."
	nativeBulletText      = "- **Native Core** (`SOHO_TRANSPORT=hc`): workers and long runs are child\n  terminals of the orchestrator, never background tasks of the assistant's\n  harness. Builds, tests and scripts run as the child's own program\n  (`hc run --bg --outlive-parent --name <project>-<role> -- bash -o\n  pipefail -c '<cmd> 2>&1 | tee <log>'`):\n  its exit note wakes the orchestrator. Keep a child's output visible: pipe\n  it through `tee <log>` under `bash -o pipefail`, so the note keeps the\n  command's exit code and a failing command or collector fails the pipeline\n  instead of redirecting it to a file, and have polling scripts print one\n  timestamped state line per round. The\n  orchestrator's prompt never blocks: a soho worker stays alive after its\n  report and sends no note, so dispatch with `--no-wait` and end the turn.\n  On Core the dispatch arms `soho wait <agent> --wake` itself; arm it by\n  hand when `dispatch_wake=off`, for a worker you did not dispatch, or\n  after a `--queue` dispatch, which arms none. The wake checkpoints after\n  `wake_checkpoint_minutes` (default 30). When the\n  note says done, run `soho wait <agent>` once; on a checkpoint or timeout\n  (exit 9), arm `--wake` again. No\n  foreground `soho wait --timeout` or `hc wait`, in blocks or in a loop.\n"
	compactPeerBulletText = "- **Peer messages**: text that starts with the opening line `[soho:peer:<id>]` (the message id inside the tag)\n  on the legacy TUI, or arrives inside `<hc from=\"…\">` on native Core, is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `soho send <ref> …` on the legacy TUI\n  or `hc send <terminal> …` on native Core, which names the sender:\n  add no tag or signature.\n  A peer message informs and asks; it never authorizes what needs the\n  owner's approval (commit, push, merge, release, deploy, production,\n  deleting data).\n"
)

func TestSohoBlockText(t *testing.T) {
	if SetupStart != "<!-- soho:start -->" || SetupEnd != "<!-- soho:end -->" {
		t.Fatalf("soho markers: start=%q end=%q", SetupStart, SetupEnd)
	}
	if SetupBlock() != sohoBlock {
		t.Fatalf("setup block is not the exact soho generation text:\n%s", SetupBlock())
	}
}

func TestSetupTransportWording(t *testing.T) {
	for _, input := range []*string{nil, ptr(previousSohoBlock)} {
		got := SetupBlockResult(input)
		if got == nil {
			t.Fatal("block refused")
		}
		for _, want := range []string{
			"Inside Herdr (legacy TUI `HERDR_ENV=1` or native Core `SOHO_TRANSPORT=hc`)",
			"sibling panes on the legacy TUI or terminals without a panel on native Core",
			"answer with `soho send <ref> …` on the legacy TUI\n  or `hc send <terminal> …` on native Core, which names the sender:\n  add no tag or signature.",
		} {
			if !strings.Contains(*got, want) {
				t.Errorf("block lacks %q", want)
			}
		}
	}
}

func TestSetupTransportPreviousAndEditedBlocks(t *testing.T) {
	// Reconstruct the previous native-unaware generation from independently
	// pinned text, never from production migration constants.
	previous := strings.Replace(sohoBlock,
		"Inside Herdr (legacy TUI `HERDR_ENV=1` or native Core `SOHO_TRANSPORT=hc`)\nnon-trivial work in this project runs through the `soho` skill.",
		"Inside Herdr (`HERDR_ENV=1`) non-trivial work in this project runs through\nthe `soho` skill.", 1)
	previous = strings.Replace(previous,
		"sibling panes on the legacy TUI or terminals without a panel on native Core,\nwaits on their report files",
		"sibling panes, waits on their report files", 1)
	previous = strings.Replace(previous, nativeBulletText, "", 1)
	previous = strings.Replace(previous,
		"(the message id inside the tag)\n  on the legacy TUI, or arrives inside `<hc from=\"…\">` on native Core, is a message\n",
		"(the message id inside the tag) is a message\n", 1)
	previous = strings.Replace(previous,
		"answer with `soho send <ref> …` on the legacy TUI\n  or `hc send <terminal> …` on native Core, which names the sender:\n  add no tag or signature.",
		"answer with `soho send <ref> …`.", 1)
	if previous == sohoBlock || strings.Contains(previous, "native Core") {
		t.Fatal("previous fixture was not reverted")
	}
	for _, legacy := range []bool{false, true} {
		input := previous
		if legacy {
			input = strings.ReplaceAll(input, "soho", "herdr-soho")
		}
		in := "before\n" + input + "after\n"
		got := SetupBlockResult(&in)
		if got == nil || *got != "before\n"+sohoBlock+"after\n" {
			t.Fatalf("legacy=%v upgrade: %v", legacy, got)
		}
		if second := SetupBlockResult(got); second == nil || *second != *got {
			t.Fatal("upgrade not idempotent")
		}
	}
	for _, edit := range []struct{ old, new string }{
		{"Inside Herdr (`HERDR_ENV=1`)", "Inside our custom Herdr session"},
		{"its limits, and answer", "its limits and house rules, and answer"},
		{"  deleting data).\n", "  deleting data).\n  Follow our escalation rule.\n"},
		// The whole generated opening is still there, inside a paragraph the
		// project extended: it stays as written.
		{"Inside Herdr (`HERDR_ENV=1`)", "Historical policy: Inside Herdr (`HERDR_ENV=1`)"},
		{"before planning such work.\n", "before planning such work.\nOur teams also read the house guide.\n"},
	} {
		input := strings.Replace(previous, edit.old, edit.new, 1)
		if input == previous {
			t.Fatal("edit not applied")
		}
		legacy := strings.ReplaceAll(input, "soho", "herdr-soho")
		got := SetupBlockResult(&legacy)
		if got == nil || !strings.Contains(*got, edit.new) {
			t.Fatalf("legacy edit lost: %v", got)
		}
		if strings.Contains(edit.new, "Historical policy") || strings.Contains(edit.new, "house guide") {
			if !strings.Contains(*got, "sibling panes, waits on their report files") || strings.Contains(*got, "terminals without a panel") {
				t.Fatalf("an edited opening paragraph was rewritten:\n%s", *got)
			}
		}
		// As before, current markers are managed text, replaced on the next run.
		second := SetupBlockResult(got)
		if second == nil || *second != sohoBlock {
			t.Fatal("current-marker replacement policy changed")
		}
	}
}

// TestSohoPeerBlockDJA374 pins the DJA-374 owner-approval rule: the
// generated block carries the exact new "Peer messages" bullet, and a setup
// over a file holding the pre-DJA-374 block replaces the whole block with
// the new one, keeping the rest of the file byte-identical.
func TestSohoPeerBlockDJA374(t *testing.T) {
	t.Run("the generated block carries the exact DJA-374 peer bullet", func(t *testing.T) {
		block := SetupBlock()
		if strings.Count(block, compactPeerBulletText) != 1 {
			t.Fatalf("the current peer bullet (compact opening line plus the DJA-374 rule) is not exactly once in the generated block:\n%s", block)
		}
		// The new lines end the bullet: the Refresh line follows directly.
		if !strings.Contains(block, "deleting data).\n- Refresh this block and the hooks by loading `/soho`") {
			t.Fatalf("the DJA-374 bullet is not followed by the Refresh line:\n%s", block)
		}
	})
	t.Run("setup over a file with the pre-DJA-374 block replaces the whole block and keeps the rest", func(t *testing.T) {
		// The pre-DJA-374 block: the soho-generation block with the previous
		// bullet (no owner-approval rule), built by reverting the current
		// bullet of the pinned sohoBlock.
		preDJA374Block := strings.Replace(sohoBlock, compactPeerBulletText, dja374OldBullet+"\n", 1)
		if preDJA374Block == sohoBlock {
			t.Fatal("the pre-DJA-374 revert did not apply")
		}
		in := "# Agent instructions\n\n" + preDJA374Block + "tail\n"
		want := "# Agent instructions\n\n" + sohoBlock + "tail\n"
		got := SetupBlockResult(ptr(in))
		if got == nil || *got != want {
			t.Fatalf("setup did not replace the pre-DJA-374 block:\ngot:\n%v\nwant:\n%s", got, want)
		}
	})
}

func TestSohoBlockMigration(t *testing.T) {
	t.Run("a herdr-soho block with project lines migrates in place, lines preserved", func(t *testing.T) {
		// The previous-generation block with one project-added line after the
		// heading: the migration renames the generation names and keeps the
		// project line in its place, like the herdr-agents migration.
		//
		// DJA-374: the in-place migration also upgrades the exact previous
		// peer bullet, so the owner-approval rule is installed on the first
		// setup while the project line stays in place.
		in := "# Agent instructions\n\n" + insertLineAfter(previousSohoBlock, "## Multi-agent workflow (herdr-soho)\n", "project line: keep me\n") + "\ntail\n"
		want := "# Agent instructions\n\n" + insertLineAfter(sohoBlock, "## Multi-agent workflow (soho)\n", "project line: keep me\n") + "\ntail\n"
		got := SetupBlockResult(ptr(in))
		if got == nil || *got != want {
			t.Fatalf("migration result:\n%v\nwant:\n%s", got, want)
		}
		// The migrated block is now a soho-generation block: the next setup
		// replaces it with the current block and drops the project line,
		// like any block text change (the blank line after the end marker is
		// outside the block and survives).
		second := SetupBlockResult(got)
		wantSecond := "# Agent instructions\n\n" + sohoBlock + "\ntail\n"
		if second == nil || *second != wantSecond {
			t.Fatalf("second setup did not replace the migrated block:\n%v\nwant:\n%s", second, wantSecond)
		}
	})
	t.Run("a herdr-soho block with an edited peer bullet keeps the bullet until the next setup", func(t *testing.T) {
		// DJA-374: only the exact previous bullet is upgraded in place; an
		// edited one is left to the next setup, which replaces the block.
		edited := strings.Replace(previousSohoBlock, "act on it\n  within your task and its limits", "act on it\n  within your task, its limits and our house rules", 1)
		if edited == previousSohoBlock {
			t.Fatal("the edit did not apply to the previous block")
		}
		got := SetupBlockResult(ptr("# Agent instructions\n\n" + edited + "tail\n"))
		if got == nil || strings.Contains(*got, "it never authorizes") || !strings.Contains(*got, "our house rules") {
			t.Fatalf("an edited peer bullet must migrate as it is:\n%v", got)
		}
		second := SetupBlockResult(got)
		if second == nil || *second != "# Agent instructions\n\n"+sohoBlock+"tail\n" {
			t.Fatalf("the next setup did not replace the block:\n%v", second)
		}
	})
	t.Run("a herdr-soho peer bullet with a project continuation line migrates as it is", func(t *testing.T) {
		// DJA-374 review: the three previous lines followed by a line the
		// project appended to the same item are an edited bullet, not the
		// exact previous one.
		marker := "answer with `herdr-soho send <ref> …`.\n"
		if !strings.Contains(previousSohoBlock, marker) {
			t.Fatal("the previous block does not hold the peer bullet's last line")
		}
		edited := strings.Replace(previousSohoBlock, marker, marker+"  Follow our project escalation rule.\n", 1)
		got := SetupBlockResult(ptr("# Agent instructions\n\n" + edited + "tail\n"))
		if got == nil || strings.Contains(*got, "it never authorizes") || !strings.Contains(*got, "send <ref> …`.\n  Follow our project escalation rule.\n") {
			t.Fatalf("a continued peer bullet must migrate as it is:\n%v", got)
		}
	})
	t.Run("a second run over the migrated block is a no-op", func(t *testing.T) {
		first := SetupBlockResult(ptr("# Agent instructions\n\n" + sohoBlock + "tail\n"))
		if first == nil {
			t.Fatal("first run refused the current block")
		}
		second := SetupBlockResult(first)
		if second == nil || *second != *first {
			t.Fatalf("rerun changed the file:\n%v\nwant:\n%v", second, first)
		}
	})
}

// TestScratchRuleMigration pins the SOH-582 review fixes on the in-place
// installation of the temporaries rule: the rule fires only on the whole,
// unedited generated scratch item (a project continuation leaves the item as
// it is), and the "already carries the rule" check stays inside the
// marker-delimited block, so a copy of the sentence elsewhere in the file
// never suppresses the installation. Both cases fail on b93c3583, where the
// installation appended after the item's tail anchor and the check scanned
// the whole file.
func TestScratchRuleMigration(t *testing.T) {
	t.Run("an edited scratch item stays as it is", func(t *testing.T) {
		marker := "; scratch state lives in\n  `.soho/` (git-ignored)."
		old := strings.Replace(marker, ".soho/", ".herdr-soho/", 1)
		in := strings.Replace(previousSohoBlock, old, old+"\n  Follow the project scratch policy.", 1)
		if in == previousSohoBlock {
			t.Fatal("fixture unchanged")
		}
		got := SetupBlockResult(&in)
		if got == nil {
			t.Fatal("migration refused")
		}
		if !strings.Contains(*got, marker+"\n  Follow the project scratch policy.") {
			t.Fatalf("the rule was split into the edited item:\n%s", *got)
		}
		if strings.Contains(*got, ".soho/` (git-ignored)."+tmpWorktreeRule) {
			t.Fatal("the rule was installed on an edited item")
		}
	})
	t.Run("a copy of the rule outside the block does not suppress the installation", func(t *testing.T) {
		in := tmpWorktreeRule + "\n" + previousSohoBlock
		got := SetupBlockResult(&in)
		if got == nil {
			t.Fatal("migration refused")
		}
		i := strings.Index(*got, SetupStart)
		if i < 0 || !strings.Contains((*got)[i:], tmpWorktreeRule) {
			t.Fatal("a rule outside the block suppressed the migration inside it")
		}
	})
}

func TestSohoHooksMigration(t *testing.T) {
	t.Run("the herdr-soho native hooks and the previous shell hooks are replaced by the soho hooks", func(t *testing.T) {
		seed, err := json.Marshal(map[string]any{"hooks": map[string]any{
			"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "herdr-soho hook reminder"}}}, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "echo my own reminder"}}}},
			"SessionStart":     []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "herdr-soho hook doctor"}}}, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": PreviousHookDoctor()}}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		first := SettingsHooksResult(ptr(string(seed)))
		if first == nil {
			t.Fatal("merge refused the herdr-soho hooks")
		}
		second := SettingsHooksResult(first)
		if second == nil || *second != *first {
			t.Fatalf("rerun not stable: %v / %v", first, second)
		}
		var doc struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal([]byte(*first), &doc); err != nil {
			t.Fatal(err)
		}
		up := doc.Hooks["UserPromptSubmit"]
		ss := doc.Hooks["SessionStart"]
		// Both the herdr-soho native hook entry and the previous shell hook
		// entry are dropped: the merged UserPromptSubmit keeps the foreign
		// command in order plus the soho hook, and the SessionStart carries
		// exactly the soho hook.
		if len(up) != 2 || len(ss) != 1 {
			t.Fatalf("entries: UPS=%d SS=%d: %s", len(up), len(ss), *first)
		}
		if up[0].Hooks[0].Command != "echo my own reminder" || up[1].Hooks[0].Command != "soho hook reminder" {
			t.Fatalf("UserPromptSubmit order=%v: %s", up, *first)
		}
		if len(ss[0].Hooks) != 1 || ss[0].Hooks[0].Command != "soho hook doctor" {
			t.Fatalf("SessionStart=%v: %s", ss, *first)
		}
		if strings.Contains(*first, "herdr-soho hook reminder") || strings.Contains(*first, "herdr-soho hook doctor") || strings.Contains(*first, PreviousHookDoctor()) {
			t.Fatalf("previous herdr-soho hooks survived the merge: %s", *first)
		}
	})
	t.Run("the generated hooks are the soho PATH commands", func(t *testing.T) {
		if SetupHookReminder() != "soho hook reminder" || SetupHookDoctor() != "soho hook doctor" {
			t.Fatalf("hook literals: reminder=%q doctor=%q", SetupHookReminder(), SetupHookDoctor())
		}
	})
}

func insertLineAfter(block, anchor, line string) string {
	i := strings.Index(block, anchor)
	if i < 0 {
		return block
	}
	return block[:i+len(anchor)] + line + block[i+len(anchor):]
}

// shortSohoBlock is the exact short instruction block (setup.block=short),
// pinned independently of the implementation: the repository AGENTS.md
// section the short variant condenses, with the settled corrections — the
// full block's title, `soho explain` and `soho config get <key>` instead of
// the retired `soho config show`, the generator's
// `-- bash -o pipefail -c '<cmd> 2>&1 | tee <log>'` form, the checkpoint or
// timeout re-arm, and the H6 visible-output rule. SOH-846: the
// chained-stages item, the domain criterion and the advisory size warning
// with its `Slice size: large — <reason>` exception line. One physical line
// per paragraph or item.
const shortSohoBlock = "<!-- soho:start -->\n## Multi-agent workflow (soho)\n\n" +
	"Load `/soho` before planning non-trivial work inside Herdr (`HERDR_ENV=1` on legacy TUI, `SOHO_TRANSPORT=hc` on native Core). The calling agent plans, briefs, dispatches, collects reports, integrates, runs gates and owns Git. Workers never commit, push or open PRs. `spawn planner` opens no pane.\n" +
	"\n" +
	"- Delegate research spanning several files, repositories or tools, parallel or multi-file slices, UI under a design contract, auth, secrets, input handling and work requiring review. Handle questions, quick checks and small docs or config changes directly. Every code slice, including the orchestrator's, gets review before push. For UI, read root `DESIGN.md` and the affected spec under `design/` when present, then run its design validation.\n" +
	"- Write one brief per slice with its goal, result, acceptance commands, settled decisions, owned and forbidden files, and report format. Workers report open questions for the next brief and may not invent names, flags, endpoints, credentials or requirements. A `Hard verify: <command> → <expected>` line must pass: otherwise `wait`, a blocking `dispatch` and `accept` exit 16, whatever the report says.\n" +
	"- Break a large slice into chained stages, each with a few files, its own proof and its own review; the next stage starts only after the previous one is accepted. Slice by domain, not by counts: one subject stays in one slice even across many directories, and a slice splits only across domains (front and back, code and docs, infra). Unless brief_lint=off, an edit-role brief over the slice size limits is never refused for its size: dispatch warns once, naming the counts, the limits and the domain rule, and still sends it — unless the brief carries one `Slice size: large — <reason>` line with a non-empty reason outside fenced code, which records the reason and turns the warning into a shorter one without the domain rule; a correction brief with a `Review:` line warns with its own line. A declared exception with no reason is a malformed line: warn warns, strict refuses before it spawns or closes.\n" +
	"- Use the report file as completion evidence through `soho dispatch`, `wait` and `status`. Use `wait` for a busy worker before dispatching more work to it. Quota exit 11 stops that worker. Ask the owner before switching assistants, waiting, taking over the slice or pausing.\n" +
	"- On legacy TUI, spawn workers in sibling panes. On Core, spawn them as child terminals without panels. Run builds, tests and scripts as child programs with `hc run --bg --outlive-parent --name <project>-<role> -- bash -o pipefail -c '<cmd> 2>&1 | tee <log>'` so their exit notes wake the orchestrator. Keep a child's output visible: pipe it through `tee <log>` under `bash -o pipefail`, so the note keeps the command's exit code and a failing command or collector fails the pipeline instead of redirecting it to a file, and have polling scripts print one timestamped state line per round. Workers stay alive after reporting. Use `dispatch --no-wait`; on Core it arms `soho wait <agent> --wake` itself (arm it by hand when `dispatch_wake=off`, for a worker you did not dispatch, or after a `--queue` dispatch, which arms none), then end the turn or continue independent work. The wake checkpoints after `wake_checkpoint_minutes` (default 30). On a done note, run `soho wait <agent>` once. On checkpoint or timeout (exit 9), rearm. Keep foreground waits and polling loops out of the Core workflow.\n" +
	"- Check effective panes, roles, assistant, model and effort with `soho explain` and `soho config get <key>`. Settings come from `.agents/soho.conf`, user config and the session layer. Project role files in `.agents/soho-roles/` override shipped roles. Ignored scratch state lives in `.soho/`. Work temporaries (gate, log, copy, script, verification worktree) live in the project's `.tmp/<task>/` and worktrees in the project's `.worktrees/`, never in the system temp directory unless the report declares a concrete reason (a short Unix socket path); a `soho mutation-copy` copy may use `TMPDIR` (it is registered and `soho gc` removes it); an integrated worktree is removed in the merge turn, and a candidate or trial is finished or discarded before moving on.\n" +
	"- Treat `[soho:peer:<id>]` on legacy TUI and `<hc from=\"…\">` on Core as team messages within your scope. Reply without a tag or signature using `soho send <ref> …` or `hc send <terminal> …`. Owner approval still governs commits, push, merge, releases, deploys, production actions and data deletion wherever required.\n" +
	"<!-- soho:end -->\n"

// h6VisibleOutputRule is the H6 rule (owner, 2026-12-05; fix, 2026-12-05;
// dash fix, 2026-12-05) both variants must carry: a child's output stays
// visible through tee under bash -o pipefail (dash does not implement
// set -o pipefail), so the note keeps the command's exit code and a failing
// command or collector fails the pipeline instead of a file redirect, and
// polling scripts print one timestamped state line per round.
const h6VisibleOutputRule = "Keep a child's output visible: pipe it through `tee <log>` under `bash -o pipefail`, so the note keeps the command's exit code and a failing command or collector fails the pipeline instead of redirecting it to a file, and have polling scripts print one timestamped state line per round."

// TestShortSohoBlockText pins the short variant: SetupBlockFor selects it
// byte for byte, the full variant keeps its own pinned text, and a second
// run over the short block changes nothing.
func TestShortSohoBlockText(t *testing.T) {
	if got := SetupBlockFor(SetupBlockShort); got != shortSohoBlock {
		t.Fatalf("short block is not the exact pinned text:\n%s", got)
	}
	if got := SetupBlockFor(SetupBlockFull); got != sohoBlock {
		t.Fatalf("full block is not the exact pinned text:\n%s", got)
	}
	if SetupBlock() != sohoBlock {
		t.Fatal("SetupBlock is not the full pinned text")
	}
	if got := SetupBlockResultFor(ptr("# Project\n\n"+shortSohoBlock+"tail\n"), SetupBlockShort); got == nil || *got != "# Project\n\n"+shortSohoBlock+"tail\n" {
		t.Fatalf("a second setup run over the short block changed the file:\n%v", got)
	}
}

// TestSetupBlockVariantCoverage is the drift guard between the two
// variants: the rules that must never be missing are present, in the same
// wording, in both (G1 decision 4). A phrase dropped from one variant fails
// here, not in a project that loses the rule.
func TestSetupBlockVariantCoverage(t *testing.T) {
	// Normalized so a bullet wrapped over several lines (the full variant)
	// matches the same one-line sentence (the short variant).
	flat := func(block string) string { return strings.Join(strings.Fields(block), " ") }
	phrases := []string{
		"never commit, push or open PRs",
		"spawn planner",
		"--no-wait",
		"--wake",
		"exit 9",
		"exit 11",
		".agents/soho.conf",
		"<hc from=",
		"[soho:peer:",
		h6VisibleOutputRule,
		// The rule's form (review F1, dash fix): the child program runs
		// under bash -o pipefail — dash does not implement set -o
		// pipefail — with the output through tee.
		"bash -o pipefail -c '<cmd> 2>&1 | tee <log>'",
	}
	for _, variant := range []string{SetupBlockFull, SetupBlockShort} {
		text := flat(SetupBlockFor(variant))
		for _, phrase := range phrases {
			if !strings.Contains(text, phrase) {
				t.Errorf("variant %q lacks %q", variant, phrase)
			}
		}
	}
	// The checkpoint or timeout re-arm is stated in both variants.
	for _, variant := range []string{SetupBlockFull, SetupBlockShort} {
		if !strings.Contains(flat(SetupBlockFor(variant)), "checkpoint or timeout (exit 9)") {
			t.Errorf("variant %q lacks the checkpoint or timeout re-arm", variant)
		}
	}
}

// TestSliceSizeRuleText pins the SOH-846 small-slice text both variants
// carry: the domain criterion (slice by domain, not by counts), the
// chained-stages sentence (each stage with a few files, its own proof and
// review, the next starting only after the previous one is accepted), the
// advisory size warning — never a refusal for the size — and the
// 'Slice size: large' exception line outside fenced code, whose empty
// reason is a malformed line.
func TestSliceSizeRuleText(t *testing.T) {
	flat := func(block string) string { return strings.Join(strings.Fields(block), " ") }
	phrases := []string{
		"a large slice into chained stages, each with a few files, its own proof and its own review; the next stage starts only after the previous one is accepted",
		"Slice by domain, not by counts: one subject stays in one slice even across many directories, and a slice splits only across domains (front and back, code and docs, infra)",
		"Unless brief_lint=off, an edit-role brief over the slice size limits is never refused for its size: dispatch warns once, naming the counts, the limits and the domain rule, and still sends it — unless the brief carries one `Slice size: large — <reason>` line with a non-empty reason outside fenced code, which records the reason and turns the warning into a shorter one without the domain rule",
		"A declared exception with no reason is a malformed line: warn warns, strict refuses before it spawns or closes",
	}
	for _, variant := range []string{SetupBlockFull, SetupBlockShort} {
		text := flat(SetupBlockFor(variant))
		for _, phrase := range phrases {
			if !strings.Contains(text, phrase) {
				t.Errorf("variant %q lacks %q", variant, phrase)
			}
		}
	}
}

// TestTmpAndWorktreeRule pins the owner's temporaries and worktrees rule
// (SOH-582): both variants place work temporaries (gate, log, copy, script,
// verification worktree) in the project's `.tmp/<task>/` and worktrees in
// the project's `.worktrees/`, never in the system temp directory unless the
// report declares a concrete reason, remove an integrated worktree in the
// merge turn, and finish or discard a candidate or trial before moving on.
func TestTmpAndWorktreeRule(t *testing.T) {
	// Normalized like TestSetupBlockVariantCoverage so a bullet wrapped over
	// several lines (the full variant) matches the one-line sentence (the
	// short variant).
	flat := func(block string) string { return strings.Join(strings.Fields(block), " ") }
	for _, variant := range []string{SetupBlockFull, SetupBlockShort} {
		text := flat(SetupBlockFor(variant))
		for _, phrase := range []string{
			".tmp/<task>/",
			".worktrees/",
			"never in the system temp directory",
			"removed in the merge turn",
			"finished or discarded before moving on",
			"`soho mutation-copy` copy may use `TMPDIR`",
		} {
			if !strings.Contains(text, phrase) {
				t.Errorf("variant %q lacks %q", variant, phrase)
			}
		}
	}
}

// TestSetupBlockResultForVariant: the configured variant replaces the block
// between the markers and is the block appended to a marker-less file; the
// legacy-marker recognition is variant-independent; SetupBlockResult keeps
// the full-variant behavior.
func TestSetupBlockResultForVariant(t *testing.T) {
	if got := SetupBlockResultFor(nil, SetupBlockShort); got == nil || *got != shortSohoBlock {
		t.Fatalf("nil content with the short variant: %v", got)
	}
	in := "before\n" + SetupStart + "\nold text\n" + SetupEnd + "\nafter\n"
	want := "before\n" + shortSohoBlock + "after\n"
	if got := SetupBlockResultFor(ptr(in), SetupBlockShort); got == nil || *got != want {
		t.Fatalf("short replacement: %v, want %q", got, want)
	}
	plain := "plain\n"
	if got := SetupBlockResultFor(ptr(plain), SetupBlockShort); got == nil || *got != plain+"\n"+shortSohoBlock {
		t.Fatalf("short append to a marker-less file: %v", got)
	}
	// The full variant keeps replacing with the full block.
	if got := SetupBlockResultFor(ptr(in), SetupBlockFull); got == nil || *got != "before\n"+sohoBlock+"after\n" {
		t.Fatalf("full replacement: %v", got)
	}
	// SetupBlockResult is the full-variant entry point.
	if got := SetupBlockResult(ptr(in)); got == nil || *got != "before\n"+sohoBlock+"after\n" {
		t.Fatalf("SetupBlockResult: %v", got)
	}
	// A legacy herdr-soho block takes the in-place rename path, which is
	// variant-independent: both variants produce the same migrated text.
	legacy := "before\n" + previousSohoBlock + "after\n"
	shortOut := SetupBlockResultFor(ptr(legacy), SetupBlockShort)
	fullOut := SetupBlockResultFor(ptr(legacy), SetupBlockFull)
	if shortOut == nil || fullOut == nil || *shortOut != *fullOut {
		t.Fatalf("the legacy rename must not depend on the variant: %v vs %v", shortOut, fullOut)
	}
	if strings.Contains(*shortOut, "herdr-soho") {
		t.Fatalf("the legacy block was not renamed: %v", shortOut)
	}
	// An unpaired marker still refuses under either variant.
	for _, variant := range []string{SetupBlockFull, SetupBlockShort} {
		if SetupBlockResultFor(ptr("x\n"+SetupStart+"\ny\n"), variant) != nil {
			t.Fatalf("variant %q accepted an unpaired marker", variant)
		}
	}
}
