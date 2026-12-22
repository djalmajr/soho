package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
	textutil "github.com/djalmajr/soho/internal/text"
)

var inlineConfigComment = regexp.MustCompile(`[ \t]#.*$`)
var setupPromptConfig = regexp.MustCompile(`^(multi_role=|role\.[A-Za-z0-9_-]+\.kind=|lane\.[A-Za-z0-9_-]+\.kind=)`)
var userTeamKey = regexp.MustCompile(`^(multi_role|role_[A-Za-z0-9_]+_kind|lane_[A-Za-z0-9_]+_kind)$`)

// readOrRefuse reads a project instruction or Claude settings file for the
// setup writers: only a missing file counts as absent. Any other error (an
// unreadable file, a directory in place of the file, ENOTDIR above it)
// refuses with exit 4 before any write, because a merge that could not read
// the file would overwrite what it could not see.
// ReadTextFile normalizes CRLF, so CRLF-only differences are unchanged by design.
func readOrRefuse(file string, plan bool) *string {
	raw, err := platform.ReadTextFile(file)
	if err == nil {
		return &raw
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	reason := err.Error()
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		reason = pathErr.Err.Error()
	}
	prefix, suffix := "setup: ", " (file left untouched)"
	if plan {
		prefix, suffix = "setup --plan: ", " (setup would refuse it and leave the file untouched)"
	}
	platform.DieFriction(fmt.Sprintf("%scould not read %s: %s%s", prefix, file, reason, suffix), 4)
	return nil
}

// setupBlockVariant reads the setup.block configuration key (G1) and
// returns the instruction-block variant the setup assembles: full (the
// default) or short. The key is read through the usual layers (defaults,
// user, project, session and SOHO_*); its file spelling is setup.block and
// its normalized key setup_block. An unsupported value refuses with exit 2
// before any write and names the accepted values: the setup never guesses a
// variant and never writes a block the configuration did not select.
func setupBlockVariant(ctx *core.Config, env platform.Env) string {
	value := core.Cfg(ctx, "setup_block", setuptext.SetupBlockFull, env)
	switch value {
	case setuptext.SetupBlockFull, setuptext.SetupBlockShort:
		return value
	}
	platform.DieFriction(fmt.Sprintf("setup: setup.block has unsupported value %q; accepted values: %s, %s (no files were changed)", value, setuptext.SetupBlockFull, setuptext.SetupBlockShort), 2)
	return setuptext.SetupBlockFull
}

// refuseUnsupportedMigratedBlock refuses an unsupported setup.block value
// the former-name migration would bring into the configuration, before the
// migration renames anything (review F2): the refusal keeps promising that
// no files were changed. It projects the post-migration project and user
// layers from the migration's own dry decision — the same decision the real
// run acts on — and validates the projected value through
// setupBlockVariantForPlan, with the environment above every file exactly
// as the write path reads it. A former-name file the migration would keep
// in place (its soho name already exists) never reaches the configuration
// and is not projected: an unsupported value sitting in a kept file is not
// this project's configuration.
func refuseUnsupportedMigratedBlock(ctx *core.Config, env platform.Env, cwd string) string {
	userFile := core.ConfigFileFor("user", env, cwd)
	projectFile := core.ConfigFileFor("project", env, cwd)
	user, project := readOrEmpty(userFile), readOrEmpty(projectFile)
	for _, step := range migrateNameSteps(ctx, env, cwd, true) {
		action := step.action
		if action == nil || action.Kind != FormerNameMove {
			continue
		}
		switch action.To {
		case userFile:
			user = readOrEmpty(action.Path)
		case projectFile:
			project = readOrEmpty(action.Path)
		}
	}
	return setupBlockVariantForPlan([][2]string{
		{"defaults", readOrEmpty(filepath.Join(platform.SkillDir(env), "config.defaults"))},
		{"user", user},
		{"project", project},
		{"session", readOrEmpty(core.SessionConfPath(ctx, env, cwd))},
	}, env)
}

func setupWriteBlock(file, variant string) string {
	content := readOrRefuse(file, false)
	result := setuptext.SetupBlockResultFor(content, variant)
	if result == nil {
		platform.DieFriction(fmt.Sprintf("setup: %s has an unpaired soho marker; fix it by hand and run setup again (file left untouched)", file), 4)
	}
	if content != nil && *content == *result {
		return "unchanged"
	}
	had := content != nil && (strings.Contains(*content, setuptext.SetupStart) || strings.Contains(*content, setuptext.LegacySetupStart))
	if err := platform.AtomicWrite(file, *result); err != nil {
		platform.DieFriction(fmt.Sprintf("setup: could not write %s (file left untouched)", file), 4)
	}
	if had {
		return "updated"
	}
	return "written"
}

func setupWriteHooks(file string, guards ...bool) bool {
	content := readOrRefuse(file, false)
	merged := setuptext.SettingsHooksResult(content)
	if len(guards) > 0 && guards[0] {
		merged = setuptext.SettingsHooksGuardedResult(content)
	}
	if merged == nil {
		platform.DieFriction("could not merge hooks into "+file, 4)
	}
	if content != nil && *content == *merged {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		platform.DieFriction("could not merge hooks into "+file, 4)
	}
	if err := platform.AtomicWrite(file, *merged); err != nil {
		platform.DieFriction("could not merge hooks into "+file, 4)
	}
	return true
}

func printBlockResult(file, variant string) {
	result := setupWriteBlock(file, variant)
	if result == "unchanged" {
		_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s\n", file)
		return
	}
	_, _ = fmt.Fprintf(platform.Stdout, "block %s: %s\n", result, file)
}

func projectNeedsConfigPrompt(file string) bool {
	raw, err := platform.ReadTextFile(file)
	if err != nil {
		return true
	}
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(inlineConfigComment.ReplaceAllString(rawLine, ""))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if setupPromptConfig.MatchString(line) {
			return false
		}
	}
	return true
}

func setupTargetExisting(root string) string {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		file := filepath.Join(root, name)
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		text, err := platform.ReadTextFile(file)
		if err == nil && (strings.Contains(text, setuptext.SetupStart) || strings.Contains(text, setuptext.LegacySetupStart)) {
			return file
		}
	}
	return ""
}

func setupIsSymlink(file string) bool {
	info, err := os.Lstat(file)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func markedLines(text string) string {
	var out []string
	inside := false
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, setuptext.SetupStart) {
			inside = true
		}
		if inside {
			out = append(out, line)
		}
		if strings.Contains(line, setuptext.SetupEnd) {
			inside = false
		}
	}
	return strings.Join(out, "\n") + "\n"
}

// feedbackRemovalOnly reports whether after is the result of removing feedback
// from before. An empty hooks object and an absent hooks object are equivalent
// for this comparison, which covers a partial split that leaves an empty
// object without hiding a guarded or other managed-hook rewrite.
func feedbackRemovalOnly(before, after *string) bool {
	if before == nil || after == nil || *before == *after || !setuptext.FeedbackHookPresent(before) || setuptext.FeedbackHookPresent(after) {
		return false
	}
	cleaned := setuptext.RemoveFeedbackHook(before)
	if cleaned == nil {
		return false
	}
	if *cleaned == *after {
		return true
	}
	left, leftErr := jsonjs.Parse([]byte(*cleaned))
	right, rightErr := jsonjs.Parse([]byte(*after))
	if leftErr != nil || rightErr != nil {
		return false
	}
	leftDoc, leftOK := left.(*jsonjs.Object)
	rightDoc, rightOK := right.(*jsonjs.Object)
	if !leftOK || !rightOK {
		return false
	}
	for _, document := range []*jsonjs.Object{leftDoc, rightDoc} {
		value, _ := document.Get("hooks")
		hooks, ok := value.(*jsonjs.Object)
		if ok && len(hooks.Keys()) == 0 {
			document.Delete("hooks")
		}
	}
	return jsonjs.StringifyIndent(leftDoc, 2) == jsonjs.StringifyIndent(rightDoc, 2)
}

// SharedHooksTrackingWarning returns the warning setup uses when local mode
// cannot migrate the tracked shared settings file. Doctor uses the same
// tracking cache and wording instead of promising a command that would leave
// the feedback entry behind.
func SharedHooksTrackingWarning(root string, env platform.Env) string {
	cache := &SetupTracking{}
	return sharedHooksTrackingWarning(cache.status(root, ".claude/settings.json", env))
}

func refuseLocalClaudeHookWrite(decision HookFileDecision) {
	if strings.HasPrefix(decision.Reason, "could not read ") {
		platform.DieFriction("setup: "+decision.Reason+" (file left untouched)", 4)
	}
	platform.DieFriction("could not merge hooks into "+decision.File, 4)
}

func refuseLocalStopClaudeHookWrite(decision HookFileDecision) {
	if strings.HasPrefix(decision.Reason, "could not read ") {
		platform.DieFriction("setup: "+decision.Reason+" (file left untouched)", 4)
	}
	platform.DieFriction("could not merge Stop hook into "+decision.File, 4)
}

func refuseSharedClaudeHookWrite(decision HookFileDecision) {
	if strings.HasPrefix(decision.Reason, "could not read ") {
		platform.DieFriction("setup: "+decision.Reason+" (file left untouched)", 4)
	}
	platform.DieFriction("could not merge hooks into "+decision.File, 4)
}

func writeSharedClaudeMigration(decision HookFileDecision) {
	if decision.Remove {
		if err := os.Remove(decision.File); err != nil && !os.IsNotExist(err) {
			platform.DieFriction("could not remove "+decision.File, 4)
		}
		return
	}
	if err := platform.AtomicWrite(decision.File, *decision.After); err != nil {
		platform.DieFriction("could not migrate hooks from "+decision.File, 4)
	}
}

// Managed hook comparisons use ReadTextFile: CRLF-only differences are unchanged by design.
// The migrate flag gates the shared .claude/settings.json migration: `soho
// setup --local` migrates the shared file's soho hooks into the local one; a
// project refresh (CmdSetupNoMigration) leaves the shared file alone.
func writeHooksSection(root string, env platform.Env, local, guard, migrate bool, cache *setupTracking) []string {
	var ready []string
	settings := claudeSettingsPath(root, local)
	decision := DecideClaudeHooks(root, local, guard, env, cache, migrate)
	if local {
		if decision.Shared.Action == HookFileRefused {
			refuseSharedClaudeHookWrite(decision.Shared)
		}
		old := decision.Local
		skipped := old.Action == HookFileSkipped
		changed := old.Action == HookFileWrites
		if old.Action == HookFileRefused {
			refuseLocalClaudeHookWrite(old)
		}
		if changed {
			if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
				platform.DieFriction("could not merge hooks into "+settings, 4)
			}
			if err := platform.AtomicWrite(settings, *old.After); err != nil {
				platform.DieFriction("could not merge hooks into "+settings, 4)
			}
		}
		ready = append(ready, claudeLocalHookRel)
		if skipped {
			_, _ = fmt.Fprintln(platform.Stdout, old.Reason)
			if decision.Shared.DestinationSkipNote != "" {
				_, _ = fmt.Fprint(platform.Stdout, decision.Shared.DestinationSkipNote)
			}
		} else {
			if migrate && decision.Shared.Action == HookFileWrites {
				writeSharedClaudeMigration(decision.Shared)
			} else if migrate && decision.Shared.Note != "" {
				core.Warn(decision.Shared.Note, "", "setup")
			}
			if changed {
				if old.FeedbackRemoved && old.FeedbackOnly {
					_, _ = fmt.Fprintf(platform.Stdout, "removed soho feedback hook from %s\n", settings)
				} else {
					_, _ = fmt.Fprintf(platform.Stdout, "hooks written: %s (%s)\n", settings, strings.Join(old.EventNames, ", "))
				}
			} else {
				_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s\n", settings)
			}
		}
	} else {
		shared := decision.Shared
		if shared.Action == HookFileRefused {
			refuseSharedClaudeHookWrite(shared)
		}
		if decision.Local.Action == HookFileRefused {
			refuseLocalStopClaudeHookWrite(decision.Local)
		}
		warnTrackedCanonical(root, settings, env, shared.Before, shared.After, cache)
		if shared.Note != "" {
			_, _ = fmt.Fprintln(platform.Stdout, shared.Note)
		}
		if shared.Action == HookFileWrites {
			if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
				platform.DieFriction("could not merge hooks into "+settings, 4)
			}
			if err := platform.AtomicWrite(settings, *shared.After); err != nil {
				platform.DieFriction("could not merge hooks into "+settings, 4)
			}
			if shared.FeedbackRemoved && shared.FeedbackOnly {
				_, _ = fmt.Fprintf(platform.Stdout, "removed soho feedback hook from %s\n", settings)
			} else if len(shared.EventNames) == 0 {
				_, _ = fmt.Fprintf(platform.Stdout, "removed soho hooks from %s\n", settings)
			} else {
				_, _ = fmt.Fprintf(platform.Stdout, "hooks written: %s (%s)\n", settings, strings.Join(shared.EventNames, ", "))
			}
			noteUntrackedHookFile(settings, env, false)
		} else if shared.Action == HookFileUnchanged && shared.Before != nil && shared.After != nil && *shared.Before == *shared.After && shared.Note == "" {
			_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s\n", settings)
		}
		if decision.Local.Action == HookFileWrites {
			file := claudeSettingsPath(root, true)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				platform.DieFriction("could not merge Stop hook into "+file, 4)
			}
			if err := platform.AtomicWrite(file, *decision.Local.After); err != nil {
				platform.DieFriction("could not merge Stop hook into "+file, 4)
			}
			_, _ = fmt.Fprintf(platform.Stdout, "hooks written: %s (Stop)\n", file)
		}
	}
	if !local {
		file := filepath.Join(root, filepath.FromSlash(piInboundRel))
		var before *string
		if raw, err := platform.ReadTextFile(file); err == nil {
			before = &raw
		} else if !os.IsNotExist(err) {
			before = nil
			file = ""
		}
		if file != "" {
			warnTrackedCanonical(root, file, env, before, setuptext.PiInboundResult(before), cache)
		}
	}
	if writePiInboundExtension(root, env, local, cache) {
		ready = append(ready, piInboundRel)
	}
	codex := filepath.Join(root, filepath.FromSlash(codexHookRel))
	var content *string
	if raw, err := platform.ReadTextFile(codex); err == nil {
		content = &raw
	} else if !os.IsNotExist(err) {
		core.Warn("could not read hooks from "+codex+"; file left untouched", "", "setup")
		return ready
	}
	merged := setuptext.CodexHooksResult(content)
	if guard {
		merged = setuptext.CodexHooksGuardedResult(content)
	}
	if !local {
		warnTrackedCanonical(root, codex, env, content, merged, cache)
	}
	if local && trackedLocalChange(root, codexHookRel, env, content, merged, cache) {
		ready = append(ready, codexHookRel)
	} else if merged == nil {
		core.Warn("could not merge hooks into "+codex+"; file left untouched", "", "setup")
	} else if content != nil && *content == *merged {
		_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s\n", codex)
		ready = append(ready, codexHookRel)
	} else {
		if err := os.MkdirAll(filepath.Dir(codex), 0o755); err != nil {
			platform.DieFriction("could not merge hooks into "+codex, 4)
		}
		if err := platform.AtomicWrite(codex, *merged); err != nil {
			platform.DieFriction("could not merge hooks into "+codex, 4)
		}
		_, _ = fmt.Fprintf(platform.Stdout, "hooks written: %s (UserPromptSubmit reminder + SessionStart doctor, codex)\n", codex)
		noteUntrackedHookFile(codex, env, local)
		ready = append(ready, codexHookRel)
	}
	// The generated hooks are the portable PATH commands 'soho hook
	// reminder' / 'soho hook doctor': they resolve the native binary
	// through PATH at hook time. Check that PATH with the shared platform
	// resolution over the explicit env (never the deleted skill scripts
	// paths, never the process-global HOME). Resolution only: the binary
	// is not executed here and PATH is not modified.
	if _, found := platform.FindExecutable("soho", env, platform.Current()); !found {
		core.Warn("SessionStart hook cannot resolve soho in PATH; add the native soho binary to PATH so the generated hooks ('soho hook reminder', 'soho hook doctor' and 'soho hook stop') can run", "", "setup")
	}
	return ready
}

// hookEventKeys lists the generated event keys present in a settings document.
func hookEventKeys(content *string) []string {
	mask := claudeHookMask(content)
	var keys []string
	for i, event := range claudeHookEvents {
		if mask&(1<<i) != 0 {
			keys = append(keys, event)
		}
	}
	return keys
}

// hookEventNames lists the generated events present in a settings document,
// in canonical event order. It keeps output truthful when a split leaves only
// a subset of the managed hooks in the shared file.
func hookEventNames(content *string) []string {
	mask := claudeHookMask(content)
	var names []string
	for i, event := range claudeHookEvents {
		if mask&(1<<i) == 0 {
			continue
		}
		switch event {
		case "UserPromptSubmit":
			names = append(names, "UserPromptSubmit reminder")
		case "SessionStart":
			names = append(names, "SessionStart doctor")
		case "Stop":
			names = append(names, "Stop")
		}
	}
	return names
}

// noteUntrackedHookFile tells a shared (non --local) setup that a hook file it
// just wrote is not shared yet: it prints one line when Git, queried through
// the shared reference runner (cleaned GIT_* environment, 5 s bound), lists the
// file as untracked and not ignored. A file that is tracked, ignored or outside
// a work tree, and any Git failure (missing git, timeout, non-zero status),
// print nothing: the note is advisory and never fails setup.
func noteUntrackedHookFile(file string, env platform.Env, local bool) {
	if local {
		return
	}
	res := dispatch.ReferenceGit(env, "-C", filepath.Dir(file), "ls-files", "--others", "--exclude-standard", "--", filepath.Base(file))
	if res.NotFound || res.TimedOut || res.Error != "" || res.Status == nil || *res.Status != 0 || strings.TrimSpace(res.Stdout) == "" {
		return
	}
	_, _ = fmt.Fprintf(platform.Stdout, "note: %s is untracked; commit it to share the hooks, or run 'setup --local' to keep them out of the repository\n", file)
}

// ReadTextFile makes CRLF-only differences unchanged by design.
func writePiInboundExtension(root string, env platform.Env, local bool, cache *setupTracking) bool {
	file := filepath.Join(root, filepath.FromSlash(piInboundRel))
	var content *string
	if raw, err := platform.ReadTextFile(file); err == nil {
		content = &raw
	} else if !os.IsNotExist(err) {
		core.Warn("could not read extension from "+file+"; file left untouched", "", "setup")
		return false
	}
	next := setuptext.PiInboundResult(content)
	if local && trackedLocalChange(root, piInboundRel, env, content, next, cache) {
		return true
	}
	if next == nil {
		core.Warn("could not install extension into "+file+"; file has no soho marker and was left untouched", "", "setup")
		return false
	}
	if content != nil && *content == *next {
		_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s\n", file)
		return true
	}
	if content == nil || *content != *next {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			platform.DieFriction("could not install extension into "+file, 4)
		}
		if err := platform.AtomicWrite(file, *next); err != nil {
			platform.DieFriction("could not install extension into "+file, 4)
		}
	}
	_, _ = fmt.Fprintf(platform.Stdout, "extension ready: %s (input + session, pi)\n", file)
	return true
}

func planExtraHooks(root string, guard, local bool, env platform.Env, cache *setupTracking) {
	codex := filepath.Join(root, filepath.FromSlash(codexHookRel))
	var before *string
	raw, err := platform.ReadTextFile(codex)
	if err == nil {
		before = &raw
	} else if !os.IsNotExist(err) {
		core.Warn("could not read hooks from "+codex+"; file left untouched", "", "setup")
	}
	if err == nil || os.IsNotExist(err) {
		after := setuptext.CodexHooksResult(before)
		if guard {
			after = setuptext.CodexHooksGuardedResult(before)
		}
		if !local {
			warnTrackedCanonical(root, codex, env, before, after, cache)
		}
		if local && trackedLocalChange(root, codexHookRel, env, before, after, cache) {
		} else if after == nil {
			core.Warn("could not merge hooks into "+codex+"; file left untouched", "", "setup")
		} else if before != nil && *before == *after {
			fmt.Fprintf(platform.Stdout, "# no change: %s\n", codex)
		} else {
			fmt.Fprintf(platform.Stdout, "# would merge into %s/.codex/hooks.json: UserPromptSubmit reminder + SessionStart doctor (codex)\n", root)
		}
	}
	pi := filepath.Join(root, filepath.FromSlash(piInboundRel))
	var old *string
	raw, err = platform.ReadTextFile(pi)
	if err == nil {
		old = &raw
	} else if !os.IsNotExist(err) {
		core.Warn("could not read extension from "+pi+"; file left untouched", "", "setup")
		return
	}
	next := setuptext.PiInboundResult(old)
	if !local {
		warnTrackedCanonical(root, pi, env, old, next, cache)
	}
	if local && trackedLocalChange(root, piInboundRel, env, old, next, cache) {
	} else if next == nil {
		core.Warn("could not install extension into "+pi+"; file has no soho marker and was left untouched", "", "setup")
	} else if old != nil && *old == *next {
		fmt.Fprintf(platform.Stdout, "# no change: %s\n", pi)
	} else {
		fmt.Fprintf(platform.Stdout, "# would write %s/.pi/extensions/soho-inbound.ts: input + session extension (pi)\n", root)
	}
}

// BuildVersion is the version the CLI was built with ("dev" outside a
// release). The plugin migration installs the soho plugin at this tag.
var BuildVersion = "dev"

// CmdSetupNoMigration writes only the marked instruction block and the hooks,
// using the same writers and the same read-only refusals as CmdSetup, for
// the target setup itself would choose, and performs none of the setup steps
// beyond them: no former-name migration (no config or state-dir renames, no
// role moves, no ignore-rule extension), no former-plugin migration (no
// herdr plugin install/config-dir/reload-config/unlink), no preset or
// lane/role assignments, no state-dir ignore, no local excludes, no shared
// hook migration, no config notice. The target decision is setup's own: the
// configured setup_target, the implicit-local choice and the canonical
// refusal that would collide with a local block are computed with the same
// functions and the same inputs as CmdSetup, with no copy of their logic.
// It is the entry point `update --project` uses: a project refresh must
// never install, unlink or reload a Herdr plugin, and must never rewrite
// files outside the block, the hooks and the local block.
// RefreshTarget is the no-migration refresh target: the project root, the
// configuration and tracking the decision used, whether the target is local
// (implicit-local or configured local), and the instruction file the
// refresh would write.
type RefreshTarget struct {
	Root     string
	Ctx      *core.Config
	Cache    *setupTracking
	Implicit bool
	Local    bool
	Dest     string
}

// RefreshTargetFor resolves the no-migration refresh target: the same
// read-only decision CmdSetupNoMigration uses, without any write or refusal.
// The configuration is read read-only: the refresh must not require the
// skill or write a cache, and a broken layer is recorded in the same way
// setup's load records it (an empty layer contributes nothing), exactly as
// the setup command's own ctx behaves. The caller performs the refusals and
// the notices; the returned Ctx, Cache, Root, Implicit, Local and Dest name
// the decision itself.
func RefreshTargetFor(env platform.Env, cwd string) RefreshTarget {
	root := platform.ProjectRoot(env, cwd)
	cache := &setupTracking{}
	ctx, _ := core.LoadLocalConfigReadOnly(env, cwd)
	// The implicit-local probe asks the root that holds the project config
	// file (ProjectConfigRoot): in a linked worktree that is the main
	// checkout, whose tracked .agents/soho.conf decides the setup mode. The
	// refresh's own instruction target stays this checkout's root: the block
	// it writes belongs to the checkout being refreshed.
	implicitLocal := implicitLocalSetup(core.ProjectConfigRoot(env, cwd), nil, &ctx, env, cache)
	modeLocal := implicitLocal || resolveSetupMode(false, "", &ctx, env, "setup")
	var dest string
	if modeLocal {
		dest = localTarget(root)
	} else {
		dest = setupTargetPath(root, canonicalInstructionTarget(root))
	}
	return RefreshTarget{Root: root, Ctx: &ctx, Cache: cache, Implicit: implicitLocal, Local: modeLocal, Dest: dest}
}

// canonicalInstructionTarget picks the canonical instruction file the setup
// refresh would write: the file that already carries a soho block when one
// exists, else AGENTS.md, with CLAUDE.md as the fallback when AGENTS.md is
// absent and CLAUDE.md is a regular non-symlink file.
func canonicalInstructionTarget(root string) string {
	if existing := setupTargetExisting(root); existing != "" {
		return existing
	}
	agents, claude := filepath.Join(root, "AGENTS.md"), filepath.Join(root, "CLAUDE.md")
	if info, err := os.Stat(agents); err == nil && info.Mode().IsRegular() {
		return agents
	}
	if info, err := os.Stat(claude); err == nil && info.Mode().IsRegular() && !setupIsSymlink(claude) {
		return claude
	}
	return agents
}

func CmdSetupNoMigration(env platform.Env, cwd string) {
	root := platform.ProjectRoot(env, cwd)
	if skill := core.StatePathInSkill(env, root); skill != "" {
		platform.DieFriction(core.StateInSkillMessage("setup", root, skill), 2)
	}
	target := RefreshTargetFor(env, cwd)
	// The variant refusal must precede any write, the same as the preflight.
	variant := setupBlockVariant(target.Ctx, env)
	// The refusal must precede any write, the same as CmdSetup.
	refuseImplicitCanonicalSetup(nil, target.Ctx, env, cwd, target.Implicit)
	if target.Implicit {
		_, _ = fmt.Fprintln(platform.Stderr, implicitLocalNotice)
	}
	modeLocal := target.Local
	dest := target.Dest
	// The same read-only preflight the canonical path runs (the local path
	// runs the local one): an unreadable destination or settings file, or an
	// unpaired marker, refuses before anything is written. With no migrations
	// it can never be preceded by a change.
	before, preview := setupPreflight(target.Root, target.Ctx, env, cwd, modeLocal, dest, true, false, false, target.Cache, false, false, false)
	if modeLocal {
		if _, note := trackedClaudeBlock(target.Root, target.Ctx, env, target.Cache); note != "" {
			_, _ = fmt.Fprintln(platform.Stdout, note)
		} else if !trackedLocalChange(target.Root, localInstructionFile, env, before, preview, target.Cache) {
			printBlockResult(dest, variant)
		}
		writeHooksSection(target.Root, env, true, false, false, target.Cache)
		_, _ = fmt.Fprintln(platform.Stdout, "note: Claude Code reads CLAUDE.local.md; Claude Code, Codex and pi run the peer checks. Codex, pi, Grok and agy need a separate local instruction route.")
		return
	}
	warnTrackedCanonical(target.Root, dest, env, before, preview, target.Cache)
	printBlockResult(dest, variant)
	claude := filepath.Join(target.Root, "CLAUDE.md")
	if info, err := os.Stat(claude); err == nil && info.Mode().IsRegular() && !setupIsSymlink(claude) && dest != claude {
		text, readErr := platform.ReadTextFile(claude)
		if readErr == nil && strings.Contains(text, setuptext.LegacySetupStart) && !strings.Contains(text, setuptext.SetupStart) {
			core.Warn("CLAUDE.md exists separately and still has the legacy herdr-soho block: run 'setup --target CLAUDE.md' too", "", "setup")
		} else if readErr == nil && !strings.Contains(text, setuptext.SetupStart) {
			core.Warn("CLAUDE.md exists separately and has no block: run 'setup --target CLAUDE.md' too, or make CLAUDE.md a symlink to AGENTS.md", "", "setup")
		}
	}
	writeHooksSection(target.Root, env, false, false, false, target.Cache)
}

func CmdSetup(args []string, ctx *core.Config, env platform.Env, cwd string) {
	cache := &setupTracking{}
	if containsSetupArg(args, "--roles") {
		cmdSetupRoles(args, env, cwd)
		return
	}
	// The preview and the write must agree before the migration chooses
	// which role pins to fold, so the predecessor's lane names are rewritten
	// once, here, for every path below.
	args = normalizePredecessorLaneArgs(args, ctx, env, cwd)
	wantPlan, wantProbe := false, false
	for _, arg := range args {
		wantPlan = wantPlan || arg == "--plan"
		wantProbe = wantProbe || arg == "--probe"
	}
	if wantPlan && wantProbe {
		platform.DieFriction("setup: --probe and --plan are exclusive", 2)
	}
	if !wantProbe && !containsSetupArg(args, "--detect") && !containsSetupArg(args, "--roles") && kinds.GrokClaudeHooksRisk(env, platform.ProjectRoot(env, cwd)) == kinds.GrokHooksWarn {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: %s\n", kinds.GrokClaudeHooksWarningText)
	}
	implicitLocal := false
	if !wantProbe && !containsSetupArg(args, "--detect") {
		// The implicit-local probe asks the root that holds the project config
		// file (ProjectConfigRoot): in a linked worktree that is the main
		// checkout, whose tracked .agents/soho.conf decides the setup mode.
		implicitLocal = implicitLocalSetup(core.ProjectConfigRoot(env, cwd), args, ctx, env, cache)
		// This refusal must precede migrations, presets and hook writes.
		refuseImplicitCanonicalSetup(args, ctx, env, cwd, implicitLocal)
	}
	if wantPlan {
		cmdPlan(withoutSetupArg(args, "--plan"), ctx, env, cwd, cache, implicitLocal)
		planLocal := containsSetupArg(args, "--local") || (!containsSetupArg(args, "--target") && (core.Cfg(ctx, "setup_target", "canonical", env) == "local" || implicitLocal))
		if !containsSetupArg(args, "--no-hooks") {
			planExtraHooks(platform.ProjectRoot(env, cwd), containsSetupArg(args, "--guard-hooks"), planLocal, env, cache)
			if containsSetupArg(args, "--guard-hooks") {
				_, _ = fmt.Fprintln(platform.Stdout, "# guarded Codex hooks: "+setuptext.GuardedHookCodexReminder()+"; "+setuptext.GuardedHookCodexDoctor())
			}
			if planLocal {
				root := platform.ProjectRoot(env, cwd)
				rels := append(localRels(root, ctx, env, cwd), localHookRels(root, env, cache)...)
				if plan := preflightLocalExcludes(root, rels, env, "setup", false, false); plan != nil && plan.path != "" {
					if added := missingExcludeEntries(plan.before, plan.needed); len(added) > 0 {
						_, _ = fmt.Fprintf(platform.Stdout, "# would ensure %s ignores: %s\n", plan.path, strings.Join(added, ", "))
					} else {
						_, _ = fmt.Fprintf(platform.Stdout, "# no change: %s\n", plan.path)
					}
				}
			}
		}
		return
	}
	if wantProbe {
		CmdProbe(withoutSetupArg(args, "--probe"), ctx, env, cwd)
		return
	}
	var target, panes, argTarget string
	var lanes, roles []string
	local, hooks, dry, detect, guard := false, true, false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--target", "--panes", "--lane", "--role":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				platform.DieFriction("setup: "+a+" expects a value", 2)
			}
			i++
			v := args[i]
			if a == "--target" {
				target = v
				argTarget = v
			} else if a == "--panes" {
				panes = v
			} else if a == "--role" {
				roles = append(roles, v)
			} else {
				lanes = append(lanes, v)
			}
		case "--set", "--user-set", "--session-set":
			hint := "soho config set <key> <value>"
			if a == "--user-set" {
				hint += " --user"
			} else if a == "--session-set" {
				hint = "soho session set <key> <value>"
			}
			platform.DieFriction(fmt.Sprintf("setup: %s is a --plan option (it previews a value without writing); to write it, run '%s'", a, hint), 2)
		case "--guard-hooks":
			guard = true
		case "--no-hooks":
			hooks = false
		case "--dry-run":
			dry = true
		case "--local":
			local = true
		case "--detect":
			detect = true
		default:
			platform.DieFriction(fmt.Sprintf("setup: unknown option '%s'", a), 2)
		}
	}
	if detect {
		CmdDetect(ctx, env, cwd)
		return
	}
	root := platform.ProjectRoot(env, cwd)
	// The block, hooks, excludes and preset all land under the project root;
	// refuse them inside the skill before anything is written. The project
	// config write carries the same refusal against its resolved destination
	// (a config symlink into the skill), before anything is written either.
	if skill := core.StatePathInSkill(env, root); skill != "" {
		platform.DieFriction(core.StateInSkillMessage("setup", root, skill), 2)
	}
	if skill, path := core.ProjectConfigSkillRefusal(env, cwd); skill != "" {
		platform.DieFriction(core.StateInSkillMessage("setup", path, skill), 2)
	}
	// The argument-only checks come first: --local with --target, --panes,
	// --lane and --role. Nothing on disk may change before they can refuse.
	// The check reads the raw --target argument (argTarget): the target
	// defaulting below gives target a value in every run, and that is not
	// a conflict with --local.
	if implicitLocal {
		_, _ = fmt.Fprintln(platform.Stderr, implicitLocalNotice)
	}
	modeLocal := implicitLocal || resolveSetupMode(local, argTarget, ctx, env, "setup")
	if panes != "" && panes != "2" && panes != "3" && panes != "4" {
		platform.DieFriction("setup: --panes must be 2, 3 or 4", 2)
	}
	parsed := make([]core.LaneSpec, 0, len(lanes))
	for _, spec := range lanes {
		lane, err := core.SetupLaneSpec(spec)
		if err != nil {
			platform.DieFriction(err.Error(), 2)
		}
		parsed = append(parsed, lane)
	}
	roleSpecs := make([]core.LaneSpec, 0, len(roles))
	for _, spec := range roles {
		role, err := core.SetupRoleSpec(spec)
		if err != nil {
			platform.DieFriction(err.Error(), 2)
		}
		roleSpecs = append(roleSpecs, role)
	}
	if target == "" {
		target = setupTargetExisting(root)
		if target == "" {
			agents, claude := filepath.Join(root, "AGENTS.md"), filepath.Join(root, "CLAUDE.md")
			if info, err := os.Stat(agents); err == nil && info.Mode().IsRegular() {
				target = agents
			} else if info, err := os.Stat(claude); err == nil && info.Mode().IsRegular() && !setupIsSymlink(claude) {
				target = claude
			} else {
				target = agents
			}
		}
	}
	target = setupTargetPath(root, target)
	conf := core.ConfigFileFor("project", env, cwd) // Every no-effect refusal (an unwritable state dir or exclude file, a
	// tracked local instruction file, an unreadable or marker-broken
	// destination, an unmergeable settings file) runs before the name
	// migrations can rename anything, and again after them: the migration
	// can change the answer (setup_target=local in an old-named config).
	dest := target
	if modeLocal {
		dest = localTarget(root)
	}
	// The variant refusal precedes every write of this pass and the
	// preflight below re-validates it on both passes.
	variant := setupBlockVariant(ctx, env)
	// The first pass is strictly read-only (active=false): it never probes
	// the git exclude directory, so a refusal there precedes no write at
	// all. The second pass may probe (active=!dry), and only as the last
	// preflight step, after the destination and settings are validated.
	before, preview := setupPreflight(root, ctx, env, cwd, modeLocal, dest, hooks, false, false, cache, guard, dry, true)
	// The former-name migration may bring a new setup.block value from a
	// legacy config (review F2): refuse an unsupported one before the
	// migration renames anything, so this refusal keeps promising that no
	// files were changed.
	projectedVariant := refuseUnsupportedMigratedBlock(ctx, env, cwd)
	// Migrate the herdr-soho and herdr-agents names. Everything after reads
	// and writes only the soho names.
	for _, line := range migrateNames(ctx, env, cwd, dry) {
		_, _ = fmt.Fprintln(platform.Stdout, line)
	}
	// The config migration reloads the context (migrateNameSteps): the
	// block variant is recomputed after the migration and before any write,
	// so the write assembles the block the migrated configuration selects
	// (review F2). A dry run moved nothing and reloads nothing, so it shows
	// the variant projected over the migration instead (review round 3,
	// F1).
	variant = setupBlockVariant(ctx, env)
	if dry {
		variant = projectedVariant
	}
	for _, line := range migratePlugin(env, BuildVersion, dry) {
		_, _ = fmt.Fprintln(platform.Stdout, line)
	}
	modeLocal = implicitLocal || resolveSetupMode(local, argTarget, ctx, env, "setup")
	dest = target
	if modeLocal {
		dest = localTarget(root)
	}
	before, preview = setupPreflight(root, ctx, env, cwd, modeLocal, dest, hooks, !dry, true, cache, guard, dry, true)
	if dry {
		if panes != "" {
			_, _ = fmt.Fprintf(platform.Stdout, "# would set panes=%s and the preset lanes in %s\n", panes, conf)
		}
		for _, spec := range lanes {
			_, _ = fmt.Fprintf(platform.Stdout, "# would apply --lane %s\n", textutil.QuoteControls(spec))
		}
		for _, spec := range roles {
			_, _ = fmt.Fprintf(platform.Stdout, "# would apply --role %s\n", textutil.QuoteControls(spec))
		}
	}
	if dry {
		_, _ = fmt.Fprintf(platform.Stdout, "# would write to %s\n", dest)
		legacyOnly := before != nil && strings.Contains(*before, setuptext.LegacySetupStart) && !strings.Contains(*before, setuptext.SetupStart)
		if legacyOnly {
			_, _ = fmt.Fprint(platform.Stdout, markedLines(*preview))
		} else {
			_, _ = fmt.Fprint(platform.Stdout, setuptext.SetupBlockFor(variant))
		}
		if hooks {
			if guard {
				_, _ = fmt.Fprintln(platform.Stdout, "# guarded hooks: "+setuptext.GuardedHookReminder()+"; "+setuptext.GuardedHookDoctor()+"; "+setuptext.GuardedHookStop()+"; "+setuptext.GuardedHookCodexReminder()+"; "+setuptext.GuardedHookCodexDoctor())
			}
			decision := DecideClaudeHooks(root, modeLocal, guard, env, cache, true)
			if !modeLocal {
				shared := decision.Shared
				if shared.Action == HookFileRefused {
					refuseSharedClaudeHookWrite(shared)
				}
				if decision.Local.Action == HookFileRefused {
					refuseLocalStopClaudeHookWrite(decision.Local)
				}
				if shared.Note != "" {
					_, _ = fmt.Fprintln(platform.Stdout, shared.Note)
				}
				if shared.Action == HookFileWrites {
					if shared.FeedbackOnly {
						_, _ = fmt.Fprintf(platform.Stdout, "\n# would remove soho feedback hook from %s\n", shared.File)
					} else if len(shared.EventNames) == 0 {
						_, _ = fmt.Fprintf(platform.Stdout, "\n# would remove soho hooks from %s\n", shared.File)
					} else {
						_, _ = fmt.Fprintf(platform.Stdout, "\n# would merge into %s: %s hooks\n", shared.File, strings.Join(shared.EventKeys, " + "))
					}
				}
				if decision.Local.Action == HookFileWrites {
					_, _ = fmt.Fprintf(platform.Stdout, "\n# would merge into %s: Stop hook\n", decision.Local.File)
				}
			} else {
				if decision.Shared.Action == HookFileRefused {
					refuseSharedClaudeHookWrite(decision.Shared)
				}
				local := decision.Local
				skippedLocalHooks := local.Action == HookFileSkipped
				if local.Action == HookFileRefused && strings.HasPrefix(local.Reason, "could not read ") {
					refuseLocalClaudeHookWrite(local)
				}
				if skippedLocalHooks {
					_, _ = fmt.Fprintln(platform.Stdout, local.Reason)
					if decision.Shared.DestinationSkipNote != "" {
						_, _ = fmt.Fprint(platform.Stdout, decision.Shared.DestinationSkipNote)
					}
				} else if local.Action == HookFileWrites {
					if local.FeedbackOnly {
						_, _ = fmt.Fprintf(platform.Stdout, "\n# would remove soho feedback hook from %s\n", local.File)
					} else if len(local.EventNames) == 0 {
						_, _ = fmt.Fprintf(platform.Stdout, "\n# would remove soho hooks from %s\n", local.File)
					} else {
						_, _ = fmt.Fprintf(platform.Stdout, "\n# would merge into %s: %s hooks\n", local.File, strings.Join(local.EventKeys, " + "))
					}
				}
				if !skippedLocalHooks {
					shared := decision.Shared
					if shared.Note != "" {
						_, _ = fmt.Fprintln(platform.Stdout, "# "+shared.Note)
					} else if shared.Action == HookFileWrites {
						if shared.Remove {
							_, _ = fmt.Fprintf(platform.Stdout, "# would remove %s (it holds only soho-managed hooks)\n", shared.File)
						} else {
							_, _ = fmt.Fprintf(platform.Stdout, "# would remove soho-managed hooks from %s\n", shared.File)
						}
					}
				}
			}
			_, _ = fmt.Fprintf(platform.Stdout, "# would merge into %s/.codex/hooks.json: UserPromptSubmit reminder + SessionStart doctor (codex)\n", root)
			_, _ = fmt.Fprintf(platform.Stdout, "# would write %s/.pi/extensions/soho-inbound.ts: input + session extension (pi)\n", root)
		}
		if modeLocal {
			rels := localRels(root, ctx, env, cwd)
			if hooks {
				rels = append(rels, localHookRels(root, env, cache)...)
			}
			rels = append(rels, resourceExcludeRels()...)
			if plan := preflightLocalExcludes(root, rels, env, "setup", false, false); plan != nil && plan.path != "" {
				added := missingExcludeEntries(plan.before, plan.needed)
				if len(added) > 0 {
					_, _ = fmt.Fprintf(platform.Stdout, "# would ensure %s ignores: %s\n", plan.path, strings.Join(added, ", "))
				}
			}
		}
		if !modeLocal && validationWouldCreate(root, env) {
			_, _ = fmt.Fprintf(platform.Stdout, "# would create: %s\n", validationFilePath(root))
		}
		return
	}
	if !modeLocal {
		if panes != "" {
			applySetupPreset(conf, panes, parsed, env, cwd)
		} else if len(parsed) > 0 {
			// --lane without --panes applies the lanes on their own.
			writeSetupAssignments(conf, "lane", parsed, env, cwd)
		}
		writeSetupAssignments(conf, "role", roleSpecs, env, cwd)
	}
	if modeLocal {
		rels := localRels(root, ctx, env, cwd)
		ensureRels := append(append([]string{}, rels...), resourceExcludeRels()...)
		path, added := ensureLocalExcludes(root, ensureRels, env, "setup")
		if _, note := trackedClaudeBlock(root, ctx, env, cache); note != "" {
			fmt.Fprintln(platform.Stdout, note)
		} else if !trackedLocalChange(root, localInstructionFile, env, before, preview, cache) {
			printBlockResult(dest, variant)
		}
		if len(added) > 0 {
			_, _ = fmt.Fprintf(platform.Stdout, "local excludes updated: %s (%s)\n", path, strings.Join(added, ", "))
		}
		excludeChanged := len(added) > 0
		if hooks {
			ready := writeHooksSection(root, env, true, guard, true, cache)
			hookPath, hookAdded := ensureLocalExcludes(root, untrackedLocalHooks(root, ready, env, cache), env, "setup")
			if len(hookAdded) > 0 {
				excludeChanged = true
				_, _ = fmt.Fprintf(platform.Stdout, "local excludes updated: %s (%s)\n", hookPath, strings.Join(hookAdded, ", "))
			}
		}
		if path != "" && !excludeChanged {
			_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s\n", path)
		}
		if panes != "" {
			applySetupPreset(conf, panes, parsed, env, cwd)
		} else if len(parsed) > 0 {
			writeSetupAssignments(conf, "lane", parsed, env, cwd)
		}
		writeSetupAssignments(conf, "role", roleSpecs, env, cwd)
		stateShown := classifyLocalState(root, ctx, env, cwd).shown
		if path == "" {
			_, _ = fmt.Fprintf(platform.Stdout, "state dir not ignored: outside a git work tree, no git exclusion was installed for %s\n", stateShown)
		} else if len(rels) > 1 {
			_, _ = fmt.Fprintf(platform.Stdout, "state dir ignored: %s\n", stateShown)
		} else {
			_, _ = fmt.Fprintf(platform.Stdout, "state dir outside the repository: %s (no repository Git exclusion is needed)\n", stateShown)
		}
		_, _ = fmt.Fprintln(platform.Stdout, "note: Claude Code reads CLAUDE.local.md; Claude Code, Codex and pi run the peer checks. Codex, pi, Grok and agy need a separate local instruction route.")
		promptConfigNotice(ctx, conf, true)
		return
	}
	warnTrackedCanonical(root, dest, env, before, preview, cache)
	printBlockResult(dest, variant)
	claude := filepath.Join(root, "CLAUDE.md")
	if info, err := os.Stat(claude); err == nil && info.Mode().IsRegular() && !setupIsSymlink(claude) && dest != claude {
		text, readErr := platform.ReadTextFile(claude)
		if readErr == nil && strings.Contains(text, setuptext.LegacySetupStart) && !strings.Contains(text, setuptext.SetupStart) {
			core.Warn("CLAUDE.md exists separately and still has the legacy herdr-soho block: run 'setup --target CLAUDE.md' too", "", "setup")
		} else if readErr == nil && !strings.Contains(text, setuptext.SetupStart) {
			core.Warn("CLAUDE.md exists separately and has no block: run 'setup --target CLAUDE.md' too, or make CLAUDE.md a symlink to AGENTS.md", "", "setup")
		}
	}
	if hooks {
		writeHooksSection(root, env, false, guard, false, cache)
		if !guard {
			_, _ = fmt.Fprintln(platform.Stdout, "soho: setup: the versioned Claude Code and Codex hooks call soho; anyone who opens a clone in those assistants without soho installed (a teammate, a contributor, an assistant run in CI) sees a hook error on every prompt; 'soho setup --guard-hooks' (needs sh) keeps those hooks quiet there, and 'soho setup --local' keeps them out of the repository")
		}
	}
	// SOH-255: after the block and hooks, the canonical setup creates a
	// missing VALIDATION.md from the template; --local never reaches here.
	ensureValidationFile(root, env)
	writeCanonicalStateIgnore(ctx, env, cwd, cache)
	_, _ = fmt.Fprintf(platform.Stdout, "state dir ignored: %s/\n", core.StateDirSetting(ctx, env, cwd))
	_, _ = fmt.Fprintln(platform.Stdout, "note: Claude Code, Codex and pi run the peer checks; Grok and agy only read the instruction file.")
	promptConfigNotice(ctx, conf, false)
}

func containsSetupArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func withoutSetupArg(args []string, remove string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != remove {
			out = append(out, a)
		}
	}
	return out
}

// setupPreflight runs every setup refusal that cannot change the disk:
// the local state dir, the tracked-file check, the destination read and
// marker check, and the settings read and merge check. The git exclude
// check comes last, and only probes the exclude directory when active
// (the second pass, non-dry runs): a read or marker refusal is never
// preceded by a write, in either pass. It prints nothing, so it can run
// twice around the name migrations without duplicating output.
// postMigration marks the pass that runs after the migrations: its
// refusals may not promise that nothing changed.
func setupPreflight(root string, ctx *core.Config, env platform.Env, cwd string, modeLocal bool, dest string, hooks, active, postMigration bool, cache *setupTracking, guards ...bool) (before, preview *string) {
	// The variant refusal is the first preflight step: it reads only the
	// configuration and precedes every disk write of the run.
	variant := setupBlockVariant(ctx, env)
	if modeLocal {
		refuseUnignorableStateDir(root, ctx, env, cwd, "setup", postMigration)
		refuseTrackedLocal(root, ctx, env, "setup", cache)
	}
	before = readOrRefuse(dest, false)
	preview = setuptext.SetupBlockResultFor(before, variant)
	if preview == nil && !(modeLocal && protectedLocalFile(root, localInstructionFile, env, cache)) {
		markerNote := "file left untouched"
		if postMigration {
			markerNote += ", but files may already have changed"
		}
		platform.DieFriction(fmt.Sprintf("setup: %s has an unpaired soho marker; fix it by hand and run setup again (%s)", dest, markerNote), 4)
	}
	if hooks {
		guard := false
		if len(guards) > 0 {
			guard = guards[0]
		}
		dryRun := len(guards) > 1 && guards[1]
		migrate := true
		if len(guards) > 2 {
			migrate = guards[2]
		}
		decision := DecideClaudeHooks(root, modeLocal, guard, env, cache, migrate)
		if decision.Shared.Action == HookFileRefused {
			refuseSharedClaudeHookWrite(decision.Shared)
		}
		if decision.Local.Action == HookFileRefused {
			mergeRefusal := !decision.Local.ReadFailure && !decision.Local.ParseFailure
			if !(modeLocal && dryRun && mergeRefusal) {
				if modeLocal {
					refuseLocalClaudeHookWrite(decision.Local)
				} else {
					refuseLocalStopClaudeHookWrite(decision.Local)
				}
			}
		}
	}
	// The exclude check is the final preflight step: its write probe
	// (second pass only) and its refusals follow, never precede, the
	// destination and settings validation.
	if modeLocal {
		rels := localRels(root, ctx, env, cwd)
		if hooks {
			rels = append(rels, localHookRels(root, env, cache)...)
		}
		preflightLocalExcludes(root, rels, env, "setup", active, postMigration)
	}
	return before, preview
}

// predecessorLaneAliases maps the immediate predecessor's lane names onto the
// shipped preset's names. They are the only names rewritten here.
var predecessorLaneAliases = map[string]string{"builders": "build", "reviewers": "review"}

// normalizePredecessorLaneArgs rewrites --lane builders=… and --lane
// reviewers=… onto the canonical build/review keys, but only where the name
// is not a live lane. A lane that is live after the run keeps its name and
// the argument lands on it. Without --panes nothing is repaired, so the
// effective lane names answer. With --panes the reset only rewrites the
// project file (core.ApplyLaneFileThrough, whose own preset decision over
// that file's signature under the project layer's pane mode is the one used
// here), so roles inherited from the user or session layer, or set in the
// environment, survive the reset and keep their lane alive: the view is the
// loaded layers in their current order minus the project layer for exactly
// the normalized core.LaneKey(name, "roles") key, resolved through
// core.Cfg with the original env, which keeps the layer precedence, the
// session blanking and the environment without a second resolver. A lane
// whose only roles sat in the project file dies with the reset and the
// rewrite proceeds when the project context is a stock preset (empty,
// current or known legacy).
// The rewrite is read-only and precedes every write, so the plan, the dry
// preview and the write all show and apply the same assignment before the
// migration decides which role pins to fold.
func normalizePredecessorLaneArgs(args []string, ctx *core.Config, env platform.Env, cwd string) []string {
	panes := containsSetupArg(args, "--panes")
	stock := func() bool {
		ctx := core.LoadConfigThrough(env, cwd, "project")
		return core.IsPresetLaneSignature(core.FileLaneSignature(core.ConfigFileFor("project", env, cwd)), core.PaneMode(&ctx, env))
	}
	active := func(name string) bool {
		for _, lane := range core.LaneNames(ctx, env) {
			if lane == name {
				return true
			}
		}
		return false
	}
	survives := func(name string) bool {
		key := core.LaneKey(name, "roles")
		view := core.Config{Entries: map[string]core.ConfigEntry{}}
		for _, layer := range ctx.Layers {
			if layer.Source == "project" || layer.ReadError != nil {
				continue
			}
			if entry, ok := layer.Entries[key]; ok {
				view.Entries[key] = entry
			}
		}
		return core.Cfg(&view, key, "", env) != ""
	}
	asked := false
	stockPreset := false
	out := make([]string, len(args))
	copy(out, args)
	for i, a := range out {
		if a != "--lane" || i+1 >= len(out) || strings.HasPrefix(out[i+1], "--") {
			continue
		}
		name, rest, found := strings.Cut(out[i+1], "=")
		if !found {
			continue
		}
		canonical, aliased := predecessorLaneAliases[name]
		if !aliased {
			continue
		}
		if survives(name) || (!panes && active(name)) {
			continue
		}
		if !asked {
			stockPreset, asked = stock(), true
		}
		if stockPreset {
			out[i+1] = canonical + "=" + rest
		}
	}
	return out
}

func applySetupPreset(conf, panes string, lanes []core.LaneSpec, env platform.Env, cwd string) {
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		platform.DieFriction(fmt.Sprintf("config set: could not rewrite %s (file left untouched)", conf), 4)
	}
	for _, line := range core.ApplyLaneFile(conf, panes, env, cwd, lanes...) {
		_, _ = fmt.Fprintln(platform.Stdout, line)
	}
	writeSetupAssignments(conf, "lane", lanes, env, cwd)
}

func setupAssignmentPairs(scope string, specs []core.LaneSpec) [][2]string {
	var pairs [][2]string
	for _, spec := range specs {
		prefix := scope + "." + spec.Name + "."
		pairs = append(pairs, [2]string{prefix + "kind", spec.Kind})
		if spec.Model != "" {
			pairs = append(pairs, [2]string{prefix + "model", spec.Model})
		}
		if spec.Effort != "" {
			pairs = append(pairs, [2]string{prefix + "effort", spec.Effort})
		}
	}
	return pairs
}

func writeSetupAssignments(conf, scope string, specs []core.LaneSpec, env platform.Env, cwd string) {
	if len(specs) == 0 {
		return
	}
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		platform.DieFriction(fmt.Sprintf("config set: could not rewrite %s (file left untouched)", conf), 4)
	}
	for _, pair := range setupAssignmentPairs(scope, specs) {
		core.ConfigWritePair(conf, pair[0], pair[1], env, cwd)
		_, _ = fmt.Fprintf(platform.Stdout, "set %s=%s\n", pair[0], textutil.QuoteControls(pair[1]))
	}
}

// UserLayerChoosesTeam reports whether the user's own configuration file
// already holds a team choice (the same keys projectNeedsConfigPrompt looks
// for in the project file). That choice is in effect in every project that
// does not override it, so setup has nothing to ask and a project is not
// on its first run (doctor.ProjectIsFirstRun calls this same function).
func UserLayerChoosesTeam(ctx *core.Config) bool {
	if ctx == nil {
		return false
	}
	for _, layer := range ctx.Layers {
		if layer.Source != "user" || layer.ReadError != nil {
			continue
		}
		// Entries holds the keys as the loader normalized them, so every
		// spelling the loader accepts (lane.build.kind, lane_build_kind,
		// multi-role) counts, and a commented-out line does not.
		for key := range layer.Entries {
			if userTeamKey.MatchString(key) {
				return true
			}
		}
	}
	return false
}

func promptConfigNotice(ctx *core.Config, conf string, local bool) {
	path := conf
	if !projectNeedsConfigPrompt(path) || UserLayerChoosesTeam(ctx) {
		return
	}
	flag := ""
	if local {
		flag = "--local "
	}
	subject := "project config " + path
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		subject = "this project has no config file (" + path + " does not exist), so it"
	}
	core.Warn(fmt.Sprintf("%s sets neither multi_role, any lane.<name>.kind, nor any role.<role>.kind. max_workers alone is not that choice. Run 'setup --detect', ask the user how many panels (4 recommended, 3, or 2) and which assistants should build, review and scout, then run 'setup %s--panes 2|3|4 [--lane build=kind:model:effort] [--lane review=kind:model:effort] [--role scouter=kind:model:effort]'. For a high-risk slice, use 'spawn implementer --effort xhigh'. If doctor reports a missing or legacy config, finish with 'doctor --fix --panes 2|3|4'.", subject, flag), "", "setup")
}

func writeCanonicalStateIgnore(ctx *core.Config, env platform.Env, cwd string, cache *setupTracking) {
	stateRoot := platform.StateProjectRoot(env, cwd)
	rels := canonicalIgnoreRels(ctx, env, cwd, stateRoot)
	if len(rels) == 0 {
		return
	}
	// SOH-879 F1: scrubbed like the root probe — an inherited GIT_WORK_TREE,
	// GIT_DIR, config injection or trace variable must not answer for the
	// caller's repository or write trace output to its file.
	result := platform.RunCli("git", []string{"-C", stateRoot, "rev-parse", "--is-inside-work-tree"}, platform.RunOptions{Env: gitenv.Scrub(env), Cwd: stateRoot})
	if result.Status == nil || *result.Status != 0 {
		return
	}
	needed := []string{}
	for _, rel := range rels {
		if core.GitignoreNeeds(stateRoot, rel, env) {
			needed = append(needed, rel)
		}
	}
	file := filepath.Join(stateRoot, ".gitignore")
	if len(needed) == 0 {
		_, _ = fmt.Fprintf(platform.Stdout, "unchanged: %s%s\n", file, stateIgnoreSuffix(stateRoot, env, cwd))
		return
	}
	text, err := platform.ReadTextFile(file)
	if err != nil {
		text = ""
	}
	after := text
	for _, rel := range needed {
		after = core.GitignoreAfter(after, rel)
	}
	warnTrackedCanonical(stateRoot, file, env, &text, &after, cache)
	appendText := after[len(text):]
	if appendText != "" {
		f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
		if err != nil {
			platform.DieFriction(fmt.Sprintf("setup: could not write %s (file left untouched)", file), 4)
		}
		if _, err := f.WriteString(appendText); err != nil {
			_ = f.Close()
			platform.DieFriction(fmt.Sprintf("setup: could not write %s (file left untouched)", file), 4)
		}
		if err := f.Close(); err != nil {
			platform.DieFriction(fmt.Sprintf("setup: could not write %s (file left untouched)", file), 4)
		}
		_, _ = fmt.Fprintf(platform.Stdout, "added: %s%s\n", file, stateIgnoreSuffix(stateRoot, env, cwd))
	}
}

func stateIgnoreSuffix(stateRoot string, env platform.Env, cwd string) string {
	if filepath.Clean(stateRoot) != filepath.Clean(platform.ProjectRoot(env, cwd)) {
		return " (the state directory is shared by this repository's worktrees and lives in the main checkout)"
	}
	return ""
}

// canonicalIgnoreRels are the relative paths the canonical setup keeps
// ignored in the root .gitignore (SOH-581, decision 6): the state dir when
// it lives inside the root, and the soho resource directories .tmp/ and
// .worktrees/, always.
func canonicalIgnoreRels(ctx *core.Config, env platform.Env, cwd, stateRoot string) []string {
	rels := []string{}
	if rel := core.StateGitignoreRel(stateRoot, core.StateRootPath(ctx, env, cwd)); rel != "" {
		rels = append(rels, rel)
	}
	return append(rels, ".tmp", ".worktrees")
}
