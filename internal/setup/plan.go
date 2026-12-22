package setup

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// UnifiedDiff renders the setup plan's three-context, labeled unified diff.
func UnifiedDiff(before, after, label string) string {
	if before == after {
		return ""
	}
	a, b := diffLines(before), diffLines(after)
	n, m := len(a), len(b)
	// LCS ties prefer insertion, matching the reference's Myers tie rule for the plan fixtures.
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = 1 + dp[i+1][j+1]
			} else if dp[i+1][j] > dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n || j < m {
		if i < n && j < m && a[i] == b[j] {
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		} else if i < n && (j == m || dp[i+1][j] >= dp[i][j+1]) {
			ops = append(ops, diffOp{'-', a[i]})
			i++
		} else {
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	changes := []int{}
	for x, o := range ops {
		if o.kind != ' ' {
			changes = append(changes, x)
		}
	}
	if len(changes) == 0 {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", label, label)
	start := 0
	for start < len(changes) {
		first := changes[start]
		lo := max(0, first-3)
		hi := min(len(ops), first+4)
		end := start + 1
		for end < len(changes) && changes[end]-hi < 3 {
			hi = min(len(ops), changes[end]+4)
			end++
		}
		old0, new0 := 0, 0
		for x := 0; x < lo; x++ {
			if ops[x].kind != '+' {
				old0++
			}
			if ops[x].kind != '-' {
				new0++
			}
		}
		oldCount, newCount := 0, 0
		for x := lo; x < hi; x++ {
			if ops[x].kind != '+' {
				oldCount++
			}
			if ops[x].kind != '-' {
				newCount++
			}
		}
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(old0, oldCount), hunkRange(new0, newCount))
		for _, o := range ops[lo:hi] {
			out.WriteByte(o.kind)
			out.WriteString(o.line.text)
			if o.line.nl {
				out.WriteByte('\n')
			} else {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
		start = end
	}
	return out.String()
}

type diffOp struct {
	kind byte
	line planLine
}

type planLine struct {
	text string
	nl   bool
}

func diffLines(s string) []planLine {
	if s == "" {
		return nil
	}
	ended := strings.HasSuffix(s, "\n")
	if ended {
		s = strings.TrimSuffix(s, "\n")
	}
	parts := strings.Split(s, "\n")
	out := make([]planLine, 0, len(parts))
	for i, p := range parts {
		out = append(out, planLine{text: p, nl: ended || i < len(parts)-1})
	}
	return out
}
func hunkRange(start, count int) string {
	if count == 0 {
		return "0,0"
	}
	if count == 1 {
		return fmt.Sprint(start + 1)
	}
	return fmt.Sprintf("%d,%d", start+1, count)
}

var planCommentRE = regexp.MustCompile(`[ \t]#.*$`)

func confKeys(content string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
		line = planCommentRE.ReplaceAllString(line, "")
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		i := strings.IndexByte(s, '=')
		if i < 0 {
			continue
		}
		k := strings.TrimSpace(s[:i])
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}
func valueFor(content, key string) string {
	v := ""
	for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
		line = planCommentRE.ReplaceAllString(line, "")
		s := strings.TrimSpace(line)
		i := strings.IndexByte(s, '=')
		if i >= 0 && strings.TrimSpace(s[:i]) == key {
			v = strings.TrimSpace(s[i+1:])
		}
	}
	return v
}
func planConfigDiff(before, after string) string {
	keys := append(confKeys(before), confKeys(after)...)
	seen := map[string]bool{}
	var out strings.Builder
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		b, a := valueFor(before, k), valueFor(after, k)
		if b == a {
			continue
		}
		if b == "" {
			b = "(unset)"
		}
		if a == "" {
			a = "(removed)"
		}
		fmt.Fprintf(&out, "  %-20s %s → %s\n", k, b, a)
	}
	return out.String()
}
func planFileDiff(file, before, after string) string {
	d := UnifiedDiff(before, after, file)
	if d == "" {
		d = "  (no change)\n"
	}
	return file + "\n" + d + "\n"
}
func readOrEmpty(file string) string {
	s, e := platform.ReadTextFile(file)
	if e != nil {
		return ""
	}
	return s
}
func writePair(raw, key, value string) string {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	out := make([]string, 0, len(lines)+1)
	found := false
	for _, line := range lines {
		without := planCommentRE.ReplaceAllString(line, "")
		i := strings.IndexByte(strings.TrimSpace(without), '=')
		if i >= 0 && strings.TrimSpace(strings.TrimSpace(without)[:i]) == key {
			if !found {
				comment := ""
				cut := len(without)
				if cut < len(line) {
					comment = line[cut:]
				}
				out = append(out, key+"="+value+comment)
			}
			found = true
		} else {
			out = append(out, line)
		}
	}
	if !found {
		out = append(out, key+"="+value)
	}
	return strings.Join(out, "\n") + "\n"
}

// CmdPlan simulates config/session writes in memory and emits the instruction/hook diffs; it never mutates the checkout.
func CmdPlan(args []string, ctx *core.Config, env platform.Env, cwd string) {
	cache := &setupTracking{}
	// The implicit-local probe asks the root that holds the project config
	// file (ProjectConfigRoot): in a linked worktree that is the main
	// checkout, whose tracked .agents/soho.conf decides the setup mode.
	implicitLocal := implicitLocalSetup(core.ProjectConfigRoot(env, cwd), args, ctx, env, cache)
	cmdPlan(args, ctx, env, cwd, cache, implicitLocal)
}

func cmdPlan(args []string, ctx *core.Config, env platform.Env, cwd string, cache *setupTracking, implicitLocal bool) {
	// The plan shows what the migration would move, without moving it.
	// Inside the skill the previews never run: they would call herdr, and
	// the plan's own writes keep the refusal that follows.
	// The dry migration's moves are captured too (review F2): the block
	// variant below projects the configuration the migration would leave
	// behind, so the preview shows the block the write path assembles after
	// the real migration reloads the context. The config simulation keeps
	// seeding from the real files: the plan's output carries no former-name
	// content (TestPlanIgnoresFormerProjectConfig).
	projectFile := core.ConfigFileFor("project", env, cwd)
	userFile := core.ConfigFileFor("user", env, cwd)
	var migratedProjectSrc, migratedUserSrc string
	// Inside the skill the previews never run: they would call herdr, and
	// the plan's own writes keep the refusal that follows. The gate sees the
	// checkout root and the resolved project-config destination (a config
	// symlink into the skill), the same two targets the write guards check.
	planSkill, _ := core.ProjectConfigSkillRefusal(env, cwd)
	if core.StatePathInSkill(env, platform.ProjectRoot(env, cwd)) == "" && planSkill == "" {
		steps := migrateNameSteps(ctx, env, cwd, true)
		for _, line := range linesOf(steps) {
			_, _ = fmt.Fprintln(platform.Stdout, line)
		}
		for _, line := range migratePlugin(env, BuildVersion, true) {
			_, _ = fmt.Fprintln(platform.Stdout, line)
		}
		for _, step := range steps {
			action := step.action
			if action == nil || action.Kind != FormerNameMove {
				continue
			}
			switch action.To {
			case projectFile:
				migratedProjectSrc = action.Path
			case userFile:
				migratedUserSrc = action.Path
			}
		}
	}
	var panes, target string
	local, hooks, guard := false, true, false
	var proj, user, sess [][2]string
	var laneSpecs, roleSpecs []core.LaneSpec
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--panes", "--lane", "--role", "--target":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				platform.DieFriction("setup --plan: "+a+" expects a value", 2)
			}
			i++
			if a == "--panes" {
				panes = args[i]
			} else if a == "--target" {
				target = args[i]
			} else if a == "--role" {
				spec, err := core.SetupRoleSpec(args[i])
				if err != nil {
					panic(err)
				}
				roleSpecs = append(roleSpecs, spec)
			} else {
				spec, err := core.SetupLaneSpec(args[i])
				if err != nil {
					panic(err)
				}
				laneSpecs = append(laneSpecs, spec)
			}
		case "--set", "--user-set", "--session-set":
			if i+2 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				platform.DieFriction("setup --plan: "+a+" expects a value", 2)
			}
			k, v := args[i+1], args[i+2]
			i += 2
			// SOH-870: a worker.env key spelled outside the family's own
			// spelling is refused with the spawn's fixed message, ahead of the
			// key gate, so it never falls through to an "unknown key"
			// message; the message names the key, never a value.
			if refusal := core.WorkerEnvSpellingRefusal(k); refusal != "" {
				platform.DieFriction("setup --plan: "+refusal, 2)
			}
			if !core.ConfigKeyOk(k) {
				platform.DieFriction(fmt.Sprintf("setup --plan: unknown key '%s'", k), 2)
			}
			if !core.ConfigValueOk(k, v, env, cwd) {
				// SOH-870: the family's refusals carry no value, so an
				// invalid value under a worker.env key names the key only.
				if _, family := core.WorkerEnvNameFromKey(k); family {
					platform.DieFriction(fmt.Sprintf("setup --plan: invalid value for %s", k), 2)
				}
				platform.DieFriction(fmt.Sprintf("setup --plan: invalid value '%s' for %s", v, k), 2)
			}
			switch a {
			case "--set":
				proj = append(proj, [2]string{k, v})
			case "--user-set":
				user = append(user, [2]string{k, v})
			default:
				sess = append(sess, [2]string{k, v})
			}
		case "--guard-hooks":
			guard = true
		case "--no-hooks":
			hooks = false
		case "--local":
			local = true
		default:
			platform.DieFriction(fmt.Sprintf("setup --plan: unknown option '%s'", a), 2)
		}
	}
	if panes != "" && panes != "2" && panes != "3" && panes != "4" {
		platform.DieFriction("setup --plan: --panes must be 2, 3 or 4", 2)
	}
	root := platform.ProjectRoot(env, cwd)
	sessionFile := core.SessionConfPath(ctx, env, cwd)
	if len(sess) > 0 && sessionFile == "" {
		platform.DieFriction("setup --plan: --session-set needs a Herdr workspace (none resolvable here)", 2)
	}
	if implicitLocal {
		_, _ = fmt.Fprintln(platform.Stderr, implicitLocalNotice)
	}
	modeLocal := implicitLocal || resolveSetupMode(local, target, ctx, env, "setup --plan")
	var localPlan *localExcludePlan
	if modeLocal {
		refuseUnignorableStateDir(root, ctx, env, cwd, "setup --plan", false)
		refuseTrackedLocal(root, ctx, env, "setup --plan", cache)
		localPlan = planLocalExcludes(root, ctx, env, cwd, "setup --plan")
	}
	if target == "" && modeLocal {
		target = filepath.Join(root, localInstructionFile)
	}
	if target == "" {
		for _, p := range []string{filepath.Join(root, "AGENTS.md"), filepath.Join(root, "CLAUDE.md")} {
			s := readOrEmpty(p)
			if strings.Contains(s, setuptext.SetupStart) || strings.Contains(s, setuptext.LegacySetupStart) {
				target = p
				break
			}
		}
		if target == "" {
			agents := filepath.Join(root, "AGENTS.md")
			claude := filepath.Join(root, "CLAUDE.md")
			if info, err := os.Stat(agents); err == nil && info.Mode().IsRegular() {
				target = agents
			} else if info, err := os.Stat(claude); err == nil && info.Mode().IsRegular() && !setupIsSymlink(claude) {
				target = claude
			} else {
				target = agents
			}
		}
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	tmpBase := env.Get("TMPDIR")
	if tmpBase == "" {
		tmpBase = os.TempDir()
	}
	tmpd, err := os.MkdirTemp(tmpBase, "soho-plan.")
	if err != nil {
		platform.DieFriction("setup --plan: could not create simulation directory", 4)
	}
	defer os.RemoveAll(tmpd)
	sections := []struct {
		file, source string
		pairs        [][2]string
		touched      bool
	}{{file: projectFile, source: projectFile, pairs: proj, touched: panes != "" || len(laneSpecs) > 0 || len(roleSpecs) > 0 || len(proj) > 0}, {file: userFile, source: userFile, pairs: user, touched: len(user) > 0}, {file: sessionFile, source: sessionFile, pairs: sess, touched: len(sess) > 0}}
	sectionAfter := make([]string, len(sections))
	tempNames := []string{"proj.conf", "user.conf", "session.conf"}
	for i, section := range sections {
		if !section.touched {
			continue
		}
		tmp := filepath.Join(tmpd, tempNames[i])
		before := readOrEmpty(section.source)
		if err = os.WriteFile(tmp, []byte(before), 0600); err != nil {
			platform.DieFriction("setup --plan: could not seed simulation file", 4)
		}
		if i == 0 && panes != "" {
			core.ApplyLaneFile(tmp, panes, env, cwd, laneSpecs...)
		}
		if i == 0 {
			for _, pair := range append(setupAssignmentPairs("lane", laneSpecs), setupAssignmentPairs("role", roleSpecs)...) {
				core.ConfigWritePair(tmp, pair[0], pair[1], env, cwd)
			}
		}
		for _, p := range section.pairs {
			core.ConfigWritePair(tmp, p[0], p[1], env, cwd)
		}
		sectionAfter[i] = readOrEmpty(tmp)
	}
	// The plan previews the block variant the simulated configuration
	// selects (G1, review F2): the simulated assignments apply to the real
	// layers in the write path's load order — defaults, user, project,
	// session — with the environment above every file, exactly as
	// core.LoadConfig and core.Cfg read them, so the preview shows the
	// block the write path assembles after the same config and session
	// writes. A layer the dry migration would move a former-name file onto
	// projects that file's content (review F2, the migration reload), so
	// the preview shows the block the write path assembles after the
	// migration too. An unsupported value in the effective layer refuses
	// with exit 2 before the target is read or shown.
	layers := [][2]string{
		{"defaults", readOrEmpty(filepath.Join(platform.SkillDir(env), "config.defaults"))},
		{"user", planLayerContent(userFile, sections[1].touched, sectionAfter[1], migratedUserSrc)},
		{"project", planLayerContent(projectFile, sections[0].touched, sectionAfter[0], migratedProjectSrc)},
		{"session", planLayerContent(sessionFile, sections[2].touched, sectionAfter[2], "")},
	}
	variant := setupBlockVariantForPlan(layers, env)
	var instrBefore *string
	instrBefore = readOrRefuse(target, true)
	instrAfter := setuptext.SetupBlockResultFor(instrBefore, variant)
	if instrAfter == nil && !(modeLocal && protectedLocalFile(root, localInstructionFile, env, cache)) {
		platform.DieFriction(fmt.Sprintf("setup --plan: %s has an unpaired soho marker (setup would refuse it and leave the file untouched)", target), 4)
	}
	var hookDecision ClaudeHooksDecision
	if hooks {
		hookDecision = DecideClaudeHooks(root, modeLocal, guard, env, cache, true)
	}
	_, _ = io.WriteString(platform.Stdout, "plan (nothing is written):\n\n")
	for i, section := range sections {
		if !section.touched {
			continue
		}
		_, _ = io.WriteString(platform.Stdout, section.file+"\n"+planConfigDiff(readOrEmpty(section.file), sectionAfter[i])+"\n")
	}
	if !modeLocal {
		warnTrackedCanonical(root, target, env, instrBefore, instrAfter, cache)
	}
	_, trackedNote := trackedClaudeBlock(root, ctx, env, cache)
	if modeLocal && trackedNote != "" {
		fmt.Fprintln(platform.Stdout, trackedNote)
	} else if modeLocal && trackedLocalChange(root, localInstructionFile, env, instrBefore, instrAfter, cache) {
	} else if instrBefore != nil && *instrBefore == *instrAfter {
		fmt.Fprintf(platform.Stdout, "# no change: %s\n", target)
	} else {
		_, _ = io.WriteString(platform.Stdout, planFileDiff(target, stringValue(instrBefore), *instrAfter))
	}
	if hooks && !modeLocal {
		shared := hookDecision.Shared
		if hookDecision.Local.Action != HookFileRefused {
			warnTrackedCanonical(root, shared.File, env, shared.Before, shared.After, cache)
		}
		if shared.Action == HookFileRefused {
			if strings.HasPrefix(shared.Reason, "could not read ") {
				platform.DieFriction("setup --plan: "+shared.Reason+" (setup would refuse it and leave the file untouched)", 4)
			} else {
				platform.DieFriction("setup --plan: could not merge hooks into "+shared.File+" (setup would refuse it and leave the file untouched)", 4)
			}
		}
		if hookDecision.Local.Action == HookFileRefused {
			local := hookDecision.Local
			reason := strings.TrimSuffix(local.Reason, ": "+local.File)
			_, _ = fmt.Fprintf(platform.Stdout, "# would refuse %s: %s (setup would leave it untouched)\n", local.File, reason)
		} else {
			if shared.Note != "" {
				_, _ = fmt.Fprintln(platform.Stdout, shared.Note)
			}
			if shared.Action == HookFileWrites {
				_, _ = io.WriteString(platform.Stdout, planFileDiff(shared.File, stringValue(shared.Before), stringValue(shared.After)))
			} else if shared.Before != nil && shared.After != nil && *shared.Before == *shared.After && shared.Note == "" {
				fmt.Fprintf(platform.Stdout, "# no change: %s\n", shared.File)
			}
			local := hookDecision.Local
			if local.Action == HookFileWrites {
				_, _ = io.WriteString(platform.Stdout, planFileDiff(local.File, stringValue(local.Before), stringValue(local.After)))
			}
		}
	} else if hooks {
		if hookDecision.Shared.Action == HookFileRefused {
			shared := hookDecision.Shared
			if strings.HasPrefix(shared.Reason, "could not read ") {
				platform.DieFriction("setup --plan: "+shared.Reason+" (setup would refuse it and leave the file untouched)", 4)
			} else {
				platform.DieFriction("setup --plan: could not merge hooks into "+shared.File+" (setup would refuse it and leave the file untouched)", 4)
			}
		}
		local := hookDecision.Local
		if local.Action == HookFileRefused {
			if strings.HasPrefix(local.Reason, "could not read ") {
				platform.DieFriction("setup --plan: "+local.Reason+" (setup would refuse it and leave the file untouched)", 4)
			} else {
				platform.DieFriction("setup --plan: could not merge hooks into "+local.File+" (setup would refuse it and leave the file untouched)", 4)
			}
		} else if local.Action == HookFileSkipped {
			_, _ = fmt.Fprintln(platform.Stdout, local.Reason)
			if hookDecision.Shared.DestinationSkipNote != "" {
				_, _ = fmt.Fprint(platform.Stdout, hookDecision.Shared.DestinationSkipNote)
			}
		} else {
			if local.Action == HookFileWrites {
				_, _ = io.WriteString(platform.Stdout, planFileDiff(local.File, stringValue(local.Before), stringValue(local.After)))
			} else if local.Before != nil && local.After != nil && *local.Before == *local.After {
				fmt.Fprintf(platform.Stdout, "# no change: %s\n", local.File)
			}
			shared := hookDecision.Shared
			if shared.Note != "" {
				_, _ = fmt.Fprintln(platform.Stdout, "# "+shared.Note)
			} else if shared.Action == HookFileWrites {
				if shared.Remove {
					_, _ = fmt.Fprintf(platform.Stdout, "# would remove %s (it holds only soho-managed hooks)\n", shared.File)
				} else {
					_, _ = io.WriteString(platform.Stdout, planFileDiff(shared.File, stringValue(shared.Before), stringValue(shared.After)))
				}
			}
		}
	}
	if !modeLocal {
		// SOH-255: list the VALIDATION.md creation the canonical setup
		// would do, without doing it (before the ignore block below,
		// whose no-change path returns early).
		planValidationFile(root, env)
	}
	if modeLocal {
		if localPlan != nil && localPlan.path != "" {
			if localPlan.after != localPlan.before {
				_, _ = io.WriteString(platform.Stdout, planFileDiff(localPlan.path, localPlan.before, localPlan.after))
			} else if !hooks {
				if _, err := os.Stat(localPlan.path); err == nil {
					_, _ = fmt.Fprintf(platform.Stdout, "# no change: %s\n", localPlan.path)
				}
			}
		}
	} else {
		root := platform.StateProjectRoot(env, cwd)
		rels := canonicalIgnoreRels(ctx, env, cwd, root)
		if len(rels) > 0 {
			cmd := exec.Command("git", "-C", root, "rev-parse", "--is-inside-work-tree")
			// SOH-879 F1: scrubbed like the root probe — an inherited
			// GIT_WORK_TREE, GIT_DIR, config injection or trace variable
			// must not answer for the caller's repository or write trace
			// output to its file.
			cmd.Env = gitenv.ScrubList(env.List())
			if cmd.Run() == nil {
				file := filepath.Join(root, ".gitignore")
				needed := []string{}
				for _, rel := range rels {
					if core.GitignoreNeeds(root, rel, env) {
						needed = append(needed, rel)
					}
				}
				before := readOrEmpty(file)
				if len(needed) == 0 {
					fmt.Fprintf(platform.Stdout, "# no change: %s%s\n", file, stateIgnoreSuffix(root, env, cwd))
					return
				}
				after := before
				for _, rel := range needed {
					after = core.GitignoreAfter(after, rel)
				}
				warnTrackedCanonical(root, file, env, &before, &after, cache)
				fmt.Fprintf(platform.Stdout, "# would update: %s%s\n", file, stateIgnoreSuffix(root, env, cwd))
				_, _ = io.WriteString(platform.Stdout, planFileDiff(file, before, after))
			}
		}
	}
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// planLayerContent is one configuration layer of the plan simulation: the
// simulated file's content when the simulation touches the layer, the
// content of the former-name file the dry migration would move onto the
// layer when it projects one (migratedSrc, review F2), and the real file's
// content otherwise.
func planLayerContent(file string, touched bool, after, migratedSrc string) string {
	if touched {
		// The write path migrates the former-name file first and then
		// writes the simulated assignments over it (review round 3, F1):
		// its pairs come first, so a simulated key still wins. The shown
		// config diff keeps ignoring the former file.
		if migratedSrc != "" {
			return readOrEmpty(migratedSrc) + "\n" + after
		}
		return after
	}
	if migratedSrc != "" {
		return readOrEmpty(migratedSrc)
	}
	return readOrEmpty(file)
}

// setupBlockVariantForPlan returns the block variant the plan's simulated
// configuration selects (G1, review F2): every layer parsed with the shared
// parser (core.ConfigTextPairs) from its simulated content, applied in the
// order core.LoadConfig loads it — defaults, user, project, session — and
// handed to setupBlockVariant, which reads the environment above every file
// exactly as core.Cfg does. The write path assembles the block from the
// files after the same config and session writes, so the preview and the
// write agree on the variant, and an unsupported value in the effective
// layer refuses with exit 2 before the target is read or shown.
func setupBlockVariantForPlan(layers [][2]string, env platform.Env) string {
	sim := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}, Sources: []string{}}
	for _, layer := range layers {
		sim.Sources = append(sim.Sources, layer[0])
		for _, pair := range core.ConfigTextPairs([]byte(layer[1])) {
			if _, seen := sim.Entries[pair.Key]; !seen {
				sim.Order = append(sim.Order, pair.Key)
			}
			sim.Entries[pair.Key] = core.ConfigEntry{Value: pair.Value, Source: layer[0], Original: pair.Original}
		}
	}
	return setupBlockVariant(sim, env)
}
