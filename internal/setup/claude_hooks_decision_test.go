package setup

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// seedClaudeDecisionVariant creates one of the class-variant fixtures. V2 and
// V10 have a form suffix so each boundary gets its own named subtest.
func seedClaudeDecisionVariant(t *testing.T, root string, variant string) {
	t.Helper()
	switch variant {
	case "V1":
	case "V2-missing", "V2-empty", "V2-permissions":
		writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder", "SessionStart": "soho hook doctor"})
		switch variant {
		case "V2-empty":
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{}`)
		case "V2-permissions":
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"permissions":{"allow":["Bash(ls)"]}}`)
		}
	case "V3":
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
	case "V4":
		writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder", "SessionStart": "soho hook doctor", "Stop": "soho hook stop"})
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo user stop"},{"type":"command","command":"soho hook stop"}]}]},"custom":true}`)
	case "V5":
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"soho hook feedback"}]}]}}`)
	case "V6":
		if err := os.MkdirAll(filepath.Join(root, ".claude", "settings.local.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{}`)
	case "V7":
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"soho hook reminder"}]}],"Stop":{}}}`)
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{}`)
	case "V8":
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo user"}]}]},"custom":true}`)
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{}`)
	case "V9":
		if err := os.MkdirAll(filepath.Join(root, ".claude", "settings.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder"})
	case "V10-missing":
	case "V10-current":
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, *setuptext.SettingsHooksResult(nil))
	case "V10-stale":
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, `{"hooks":{}}`)
	case "V11":
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, `{"hooks":{}}`)
		cmd := exec.Command("git", "-C", root, "add", "-f", "--", claudeLocalHookRel)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git add: %s %v", out, err)
		}
	case "V12":
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, "{ broken\n")
	}
}

func claudeDecisionHookSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := setupFilesystemSnapshot(t, root)
	out := make(map[string]string, 2)
	for _, rel := range []string{".claude/settings.json", claudeLocalHookRel} {
		if value, ok := snapshot[filepath.FromSlash(rel)]; ok {
			out[rel] = value
		}
	}
	return out
}

// TestClaudeHooksDecisionTable is the class-variant table for the pure
// decision and the write/preview paths. Plan and dry-run have their own
// focused assertions below; the same fixtures exercise their boundaries.
func TestClaudeHooksDecisionTable(t *testing.T) {
	variants := []string{"V1", "V2-missing", "V2-empty", "V2-permissions", "V3", "V4", "V5", "V6", "V7", "V8", "V9", "V10-missing", "V10-current", "V10-stale", "V11", "V12"}
	for _, variant := range variants {
		for _, localMode := range []bool{false, true} {
			for _, guard := range []bool{false, true} {
				name := fmt.Sprintf("%s/local=%v/guard=%v", variant, localMode, guard)
				t.Run(name, func(t *testing.T) {
					root, env, ctx := tm5LocalFixture(t)
					seedClaudeDecisionVariant(t, root, variant)
					before := claudeDecisionHookSnapshot(t, root)
					decision := DecideClaudeHooks(root, localMode, guard, env, &SetupTracking{})
					if after := claudeDecisionHookSnapshot(t, root); !reflect.DeepEqual(before, after) {
						t.Fatalf("decision changed the files: before=%v after=%v", before, after)
					}
					if strings.HasPrefix(variant, "V2") && !localMode && decision.Shared.Action != HookFileUnchanged {
						t.Fatalf("empty shared removal was not suppressed: %+v", decision.Shared)
					}
					if strings.HasPrefix(variant, "V6") || strings.HasPrefix(variant, "V7") || (localMode && strings.HasPrefix(variant, "V12")) {
						if decision.Local.Action != HookFileRefused {
							t.Fatalf("local refusal missing: %+v", decision.Local)
						}
					}
					if strings.HasPrefix(variant, "V9") && !localMode && decision.Shared.Action != HookFileRefused {
						t.Fatalf("shared refusal missing: %+v", decision.Shared)
					}
					// --local never refuses because of the shared file: it leaves that
					// file alone and goes on, so the write below must exit 0.
					if variant == "V9" && localMode && (decision.Shared.Action != HookFileUnchanged || decision.Shared.Reason != "" || decision.Shared.ReadFailure) {
						t.Fatalf("--local did not ignore the unreadable shared file: %+v", decision.Shared)
					}
					if !localMode && decision.Local.Action == HookFileRefused && decision.Shared.Action != HookFileRefused {
						kept := HookFileDecision{Rel: decision.Shared.Rel, File: decision.Shared.File, Before: decision.Shared.Before, After: decision.Shared.Before, Action: HookFileUnchanged, Note: decision.Shared.Note}
						if !reflect.DeepEqual(decision.Shared, kept) {
							t.Fatalf("a local refusal did not keep the shared file: %+v", decision.Shared)
						}
					}
					if localMode && strings.HasPrefix(variant, "V11") && decision.Local.Action != HookFileSkipped {
						t.Fatalf("tracked local skip missing: %+v", decision.Local)
					}
					previews := PreviewHooks(env, root, localMode, &SetupTracking{})
					previewBase := DecideClaudeHooks(root, localMode, false, env, &SetupTracking{})
					if localMode {
						if got := previewDecision(t, previews, claudeLocalHookRel); got.Action != previewBase.Local.Action {
							t.Fatalf("preview/write decision mismatch: preview=%+v decision=%+v", got, decision.Local)
						}
					} else {
						if got := previewDecision(t, previews, ".claude/settings.json"); got.Action != previewBase.Shared.Action {
							t.Fatalf("shared preview mismatch: preview=%+v decision=%+v", got, decision.Shared)
						}
						if got := previewDecision(t, previews, claudeLocalHookRel); got.Action != previewBase.Local.Action {
							t.Fatalf("local preview mismatch: preview=%+v decision=%+v", got, decision.Local)
						}
					}
					args := []string{}
					if localMode {
						args = append(args, "--local")
					}
					if guard {
						args = append(args, "--guard-hooks")
					}
					code, out, msg := runSetupWrite(args, ctx, env, root)
					if decision.Shared.Action == HookFileRefused || decision.Local.Action == HookFileRefused {
						if code != 4 {
							t.Fatalf("refusal was not enforced: code=%d out=%s msg=%q", code, out, msg)
						}
					} else if code != 0 {
						t.Fatalf("write failed: code=%d out=%s msg=%q", code, out, msg)
					}
					after := claudeDecisionHookSnapshot(t, root)
					for rel, decision := range map[string]HookFileDecision{".claude/settings.json": decision.Shared, claudeLocalHookRel: decision.Local} {
						beforeValue, hadBefore := before[rel]
						afterValue, hadAfter := after[rel]
						changed := hadBefore != hadAfter || beforeValue != afterValue
						if decision.Action == HookFileWrites && !decision.Remove && changed != true {
							t.Fatalf("%s did not change although preview said write: before=%v after=%v", rel, before, after)
						}
						if decision.Action != HookFileWrites && changed {
							t.Fatalf("%s changed although action was %d: before=%v after=%v", rel, decision.Action, before, after)
						}
					}
				})
			}
		}
	}
	t.Run("write-order", func(t *testing.T) { TestClaudeHooksWriteRefusalOrder(t) })
}

func TestClaudeHooksPlanRefusalAndDryRunGuard(t *testing.T) {
	for _, variant := range []string{"V6", "V7"} {
		t.Run(variant, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			seedClaudeDecisionVariant(t, root, variant)
			before := claudeDecisionHookSnapshot(t, root)
			code, out, msg := runSetupWrite([]string{"--plan"}, ctx, env, root)
			if code != 0 || !strings.Contains(out, "# would refuse ") || !strings.Contains(out, "(setup would leave it untouched)") {
				t.Fatalf("plan refusal: code=%d out=%q msg=%q", code, out, msg)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "# would refuse ") && strings.Count(line, "settings.local.json") != 1 {
					t.Fatalf("the refusal line repeats the path: %q", line)
				}
			}
			if after := claudeDecisionHookSnapshot(t, root); !reflect.DeepEqual(before, after) {
				t.Fatalf("plan changed hooks: before=%v after=%v", before, after)
			}
		})
	}
	t.Run("local dry-run refuses like the write", func(t *testing.T) {
		root, env, ctx := tm5LocalFixture(t)
		seedClaudeDecisionVariant(t, root, "V7")
		code, out, msg := runSetupWrite([]string{"--local", "--dry-run"}, ctx, env, root)
		if code != 4 || !strings.Contains(msg, "could not merge hooks into ") || !strings.HasSuffix(strings.TrimSpace(msg), filepath.FromSlash("/.claude/settings.local.json")) || out != "" {
			t.Fatalf("local dry-run refusal: code=%d out=%q msg=%q", code, out, msg)
		}
	})
}

// TestClaudeHooksSameFileUnderBothNames covers a project whose two Claude
// settings names reach one file. Both modes keep every soho hook and the
// user's keys, and a second run changes nothing.
func TestClaudeHooksSameFileUnderBothNames(t *testing.T) {
	const seed = `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"soho hook reminder"}]}]},"custom":true}`
	links := map[string]map[string]string{
		"shared links to local": {".claude/settings.json": "settings.local.json"},
		"local links to shared": {claudeLocalHookRel: "settings.json"},
		"both link to a third":  {".claude/settings.json": "team.json", claudeLocalHookRel: "team.json"},
	}
	for name, byRel := range links {
		for _, args := range [][]string{nil, {"--local"}} {
			t.Run(fmt.Sprintf("%s/args=%v", name, args), func(t *testing.T) {
				root, env, ctx := tm5LocalFixture(t)
				for rel, target := range byRel {
					writeLocalSetupFixtureFile(t, root, ".claude/"+target, seed)
					if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(rel))); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				}
				var first string
				for run := 1; run <= 2; run++ {
					if code, out, msg := runSetupWrite(args, ctx, env, root); code != 0 {
						t.Fatalf("run %d: code=%d out=%s msg=%q", run, code, out, msg)
					}
					got := string(stopHookFixtureRead(t, root, ".claude/settings.json"))
					for _, want := range []string{"soho hook reminder", "soho hook doctor", "soho hook stop", `"custom": true`} {
						if !strings.Contains(got, want) {
							t.Fatalf("run %d lost %q: %s", run, want, got)
						}
					}
					if run == 1 {
						first = got
					} else if got != first {
						t.Fatalf("the second run changed the file: %s", got)
					}
				}
			})
		}
	}
}

func TestClaudeHooksWriteRefusalOrder(t *testing.T) {
	root, env, _ := tm5LocalFixture(t)
	seedClaudeDecisionVariant(t, root, "V7")
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"soho hook stop"}]}]},"custom":true}`)
	before := claudeDecisionHookSnapshot(t, root)
	oldOut := platform.Stdout
	var out bytes.Buffer
	platform.Stdout = &out
	defer func() { platform.Stdout = oldOut }()
	code := 0
	func() {
		defer func() {
			if value := recover(); value != nil {
				if exit, ok := value.(*platform.ExitError); ok {
					code = exit.Code
					return
				}
				panic(value)
			}
		}()
		writeHooksSection(root, env, false, false, false, &SetupTracking{})
	}()
	if code != 4 {
		t.Fatalf("write refusal order: code=%d out=%q", code, out.String())
	}
	if after := claudeDecisionHookSnapshot(t, root); !reflect.DeepEqual(before, after) {
		t.Fatalf("shared file was written before the local refusal: before=%v after=%v", before, after)
	}
}

func TestClaudeHooksDecisionPreviewKeepsSharedRefusal(t *testing.T) {
	root, env, _ := tm5LocalFixture(t)
	for _, rel := range []string{".claude/settings.json", claudeLocalHookRel} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	decisions := PreviewHooks(env, root, false, &SetupTracking{})
	if got := previewDecision(t, decisions, ".claude/settings.json"); got.Action != HookFileRefused {
		t.Fatalf("shared refusal was hidden by the local refusal: %+v", got)
	}
}

func TestClaudeHooksDecisionFeedbackRemoval(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder", "SessionStart": "soho hook doctor"})
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"soho hook feedback"}]}]},"custom":true}`)
	decision := DecideClaudeHooks(root, false, false, env, &SetupTracking{})
	if decision.Shared.Action != HookFileWrites || !decision.Shared.FeedbackRemoved || !decision.Shared.FeedbackOnly {
		t.Fatalf("feedback-only removal was not preserved: %+v", decision.Shared)
	}
	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("write failed: code=%d out=%s msg=%q", code, out, msg)
	}
	shared := stopHookFixtureRead(t, root, ".claude/settings.json")
	if strings.Contains(string(shared), "soho hook feedback") || !strings.Contains(string(shared), `"custom": true`) {
		t.Fatalf("feedback removal lost foreign settings: %s", shared)
	}
	if !strings.Contains(out, "removed soho feedback hook") {
		t.Fatalf("feedback removal line missing: %s", out)
	}
}

func TestClaudeHooksDecisionEmptySharedFullLocal(t *testing.T) {
	for _, content := range []string{"", " \n\t"} {
		root, env, ctx := tm5LocalFixture(t)
		writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder", "SessionStart": "soho hook doctor", "Stop": "soho hook stop"})
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", content)
		decision := DecideClaudeHooks(root, false, false, env, &SetupTracking{})
		if decision.Shared.Action == HookFileRefused {
			t.Fatalf("empty shared file was refused: %+v", decision.Shared)
		}
		beforeShared := stopHookFixtureRead(t, root, ".claude/settings.json")
		code, out, msg := runSetupWrite(nil, ctx, env, root)
		if code != 0 {
			t.Fatalf("write failed: code=%d out=%s msg=%q", code, out, msg)
		}
		if afterShared := stopHookFixtureRead(t, root, ".claude/settings.json"); !reflect.DeepEqual(beforeShared, afterShared) {
			t.Fatalf("empty shared file changed: before=%q after=%q", beforeShared, afterShared)
		}
	}
}

func TestClaudeHooksPlanSkipsWarningForRefusedSharedWrite(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	seedClaudeDecisionVariant(t, root, "V7")
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"soho hook stop"}]}]},"custom":true}`)
	cmd := exec.Command("git", "-C", root, "add", "-f", "--", ".claude/settings.json")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %s %v", out, err)
	}
	code, out, msg := runSetupWrite([]string{"--plan"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("plan failed: code=%d out=%s msg=%q", code, out, msg)
	}
	if strings.Contains(out, "is tracked; commit .claude/settings.json") {
		t.Fatalf("plan warned about a shared write that is refused: %s", out)
	}
}
