package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/install"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setup"
	"github.com/djalmajr/soho/internal/update"
)

// updateInstallTimeout bounds the install half of soho update (both downloads
// and the local replacement), on top of the core's per-request timeout.
const updateInstallTimeout = 10 * time.Minute

// skillReexecTimeout bounds the re-exec of the installed binary that writes
// the home skill. The refresh is local and bounded by the embedded bundle.
const skillReexecTimeout = 30 * time.Second

// skillReexecOutputLimit caps the captured re-exec output.
const skillReexecOutputLimit = 4096

// selfExecutable resolves the running binary: update installs into its
// directory, the same destination `soho install` uses by default. Tests
// replace it with a path inside their fixture.
var selfExecutable = os.Executable

// humanStdout is where the update flow's human lines go: platform.Stdout
// normally, platform.Stderr under --json, so stdout carries exactly one
// JSON object.
func humanStdout(jsonOut bool) io.Writer {
	if jsonOut {
		return platform.Stderr
	}
	return platform.Stdout
}

// runWithHumanStderr runs fn with platform.Stdout pointed at stderr: the
// setup writers and the home-skill step print through platform.Stdout and
// must not pollute the --json document on stdout. Without jsonOut it just
// runs fn.
func runWithHumanStderr(jsonOut bool, fn func()) {
	if !jsonOut {
		fn()
		return
	}
	saved := platform.Stdout
	platform.Stdout = platform.Stderr
	defer func() { platform.Stdout = saved }()
	fn()
}

// formerNamesReason is the one reason the former-name refusal gives: the
// files the migration would change, and the one-time migration command
// that fixes them.
func formerNamesReason(paths []string) string {
	return fmt.Sprintf("former-name configuration or state is present (%s); run 'soho setup' once to migrate them (no files were changed)", strings.Join(paths, ", "))
}

// splitFormerNames runs the migration's own read-only plan for this
// project and user configuration and splits it into the paths a refresh
// must refuse on (the moves and removals the migration would perform) and
// the artifacts the migration deliberately keeps, each with setup's own
// keep reason. The printed migration text is never parsed: the plan is the
// same decision `soho setup` prints.
func splitFormerNames(env platform.Env, cwd string) (movable, kept []setup.FormerNameAction) {
	for _, action := range setup.FormerNamePlan(env, cwd) {
		switch action.Kind {
		case setup.FormerNameMove, setup.FormerNameRemove:
			movable = append(movable, action)
		default:
			kept = append(kept, action)
		}
	}
	return movable, kept
}

// warnFormerNames refuses with exit 2, before any write, when the planned
// former-name migration would move or remove anything; with only kept
// artifacts it proceeds and prints one stderr warning per kept artifact,
// using setup's own keep reason.
func warnFormerNames(env platform.Env) {
	cwd, _ := os.Getwd()
	movable, kept := splitFormerNames(env, cwd)
	if len(movable) > 0 {
		paths := make([]string, 0, len(movable))
		for _, action := range movable {
			paths = append(paths, action.Path)
		}
		platform.DieFriction("update: "+formerNamesReason(paths), 2)
	}
	for _, action := range kept {
		fmt.Fprintf(platform.Stderr, "update: warning: kept %s: %s\n", action.Path, action.Reason)
	}
}

// cmdUpdate checks for and installs the newest release of the running
// binary's channel. The channel comes from the binary's own version string
// (a pre-release suffix follows rc, everything else stable) unless --channel
// says otherwise; the resolver and its tests live in internal/update.
//
// --check installs nothing and prints one text line (or one JSON object with
// --json), exiting 0 when the check completed and 1 when it could not.
// Without --check it installs the newest of the channel through the reviewed
// install core (SHA256SUMS verified, into the running binary's directory),
// refusing a version lower than the running one unless --version names it.
// The running executable must be the canonical destination install writes:
// a renamed binary is refused before any request or download.
//
// --plan prints one row per stack part (binary, home skill, marked block,
// hooks, plugin) without writing anything and exits 0 when the plan was
// produced. --all additionally refreshes the home skill (the running binary
// when the binary did not change, the newly installed binary otherwise,
// through an internal --skill step), and with --project refreshes the
// project's marked block and hooks through the existing setup writers.
func cmdUpdate(args []string, env platform.Env) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "check for a newer release and install nothing")
	plan := fs.Bool("plan", false, "print the per-part update plan and write nothing")
	all := fs.Bool("all", false, "install the binary and refresh the home skill (and, with --project, the project's block and hooks)")
	project := fs.Bool("project", false, "with --all: refresh the project's marked block and hooks through the setup writers")
	skillOnly := fs.Bool("skill", false, "refresh the home skill from this binary's embedded bundle (internal step)")
	jsonOut := fs.Bool("json", false, "print the companion document as one JSON object (with --check, --plan or --all)")
	channel := fs.String("channel", "", "release channel: stable or rc (default: the running version's)")
	versionFlag := fs.String("version", "", "install this release tag (v-prefixed) instead of the channel's newest")
	if err := fs.Parse(args); err != nil {
		platform.Die("update: "+err.Error(), 2)
	}
	if fs.NArg() > 0 {
		platform.Die(fmt.Sprintf("update: unexpected arguments: %v", fs.Args()), 2)
	}
	if *skillOnly {
		if *plan || *all || *project || *check || *jsonOut || *channel != "" || *versionFlag != "" {
			platform.Die("update: --skill is a standalone internal step", 2)
		}
		return cmdUpdateSkill(env)
	}
	if *plan && *check {
		platform.Die("update: --plan and --check are exclusive; --plan prints the whole stack", 2)
	}
	if *plan && *all {
		platform.Die("update: --plan and --all are exclusive", 2)
	}
	if *plan && *project {
		platform.Die("update: --project applies with --all", 2)
	}
	if *all && *check {
		platform.Die("update: --check installs nothing; drop --all", 2)
	}
	if *project && !*all {
		platform.Die("update: --project applies with --all", 2)
	}
	if *jsonOut && !*check && !*plan && !*all {
		platform.Die("update: --json applies to --check, --plan or --all", 2)
	}
	if *check && *versionFlag != "" {
		platform.Die("update: --check installs nothing; drop --version", 2)
	}
	if *versionFlag != "" && *channel != "" {
		platform.Die("update: --version names the release; --channel applies to the channel check", 2)
	}
	selected, err := update.ParseChannel(*channel)
	if err != nil {
		platform.Die(err.Error(), 2)
	}
	effective := selected
	if effective == "" {
		effective = update.ChannelFor(version)
	}

	if *plan {
		return cmdUpdatePlan(env, *versionFlag, *jsonOut, effective)
	}

	if *check {
		return updateCheck(effective, *jsonOut, env)
	}

	// A project refresh on former-name configuration or state refuses before
	// any write: the plan, the install, the home skill refresh and the
	// project refresh all follow, so nothing touches the tree.
	if *project {
		warnFormerNames(env)
	}

	// The update replaces the running binary in its own directory, so the
	// running executable must be the canonical name install writes there: a
	// renamed sibling would otherwise replace a different installation.
	// Refused before the release list and before any download.
	running, err := selfExecutable()
	if err != nil {
		platform.Die("update: cannot resolve the running binary: "+err.Error(), 1)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(running); resolveErr == nil {
		running = resolved
	}
	dir := filepath.Dir(running)
	if canonical := install.BinaryName(); filepath.Base(running) != canonical {
		platform.Die(fmt.Sprintf("update: the running binary is %s, not %s; run soho install --dir %s or rename it", running, filepath.Join(dir, canonical), dir), 2)
	}

	tag := *versionFlag
	if tag == "" {
		ctx, cancel := context.WithTimeout(context.Background(), update.RequestTimeout)
		res, err := update.CheckChannel(ctx, update.CheckOptions{Current: version, Channel: effective, API: env.Get(install.EnvReleasesAPI)})
		cancel()
		if err != nil {
			platform.Die("update: could not check for updates: "+err.Error(), 1)
		}
		tag = res.Newest.Tag
		if update.Same(tag, version) {
			fmt.Fprintf(humanStdout(*jsonOut), "soho %s · already up to date (%s)\n", version, res.Channel)
			if *all {
				return cmdUpdateApplyAfterSame(env, effective, tag, *project, *jsonOut)
			}
			return 0
		}
		if update.Lower(tag, version) {
			platform.Die(fmt.Sprintf("update: the newest %s release %s is lower than the running %s; install it with: soho update --version %s", res.Channel, tag, version, tag), 2)
		}
	} else if err := install.ValidateVersion(tag); err != nil {
		platform.Die(err.Error(), 2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), updateInstallTimeout)
	res, err := install.Run(ctx, install.Options{
		Version:     tag,
		InstallDir:  dir,
		ReleaseBase: env.Get(install.EnvReleaseBase),
	})
	cancel()
	if err != nil {
		platform.Die(err.Error(), 1)
	}
	// Under --all --json these human lines go to stderr: stdout carries the
	// one JSON table. Without --json the writer is platform.Stdout, exactly
	// as before.
	human := humanStdout(*jsonOut)
	fmt.Fprintf(human, "installed %s\n", res.Destination)
	if line := movedAsideLine(res); line != "" {
		fmt.Fprintln(human, line)
	}
	for _, line := range strandedLines(res) {
		fmt.Fprintln(human, line)
	}
	fmt.Fprintf(human, "sha256 %s\n", res.Digest)
	fmt.Fprintf(human, "release %s\n", res.ReleaseURL)
	if !*all {
		fmt.Fprintln(human, "next: run 'soho setup --local' in each project to refresh the instruction block")
		if line := skillUpdateAdvice(env, tag); line != "" {
			fmt.Fprintln(human, line)
		}
		return 0
	}
	return cmdUpdateApplyAfterInstall(env, res, effective, tag, *project, *jsonOut)
}

// cmdUpdateSkill is the dedicated internal step: refresh the home skill from
// the running binary's embedded bundle. It is what `--all` re-execs through
// the newly installed binary when the binary changed.
func cmdUpdateSkill(env platform.Env) int {
	res := update.RefreshHomeSkill(env, version)
	switch res.State {
	case update.RefreshStateMissing:
		fmt.Fprintf(platform.Stdout, "home skill: missing (%s)\n", res.Dir)
		fmt.Fprintln(platform.Stdout, update.NpxAdviceLine(version))
		return 0
	case update.RefreshStateSkipped:
		fmt.Fprintf(platform.Stdout, "home skill: skipped (%s): %s\n", res.Dir, res.Reason)
		return 0
	case update.RefreshStateRefused:
		fmt.Fprintf(platform.Stdout, "home skill: refused (%s): %s\n", res.Dir, res.Reason)
		return 1
	case update.RefreshStateVerified:
		fmt.Fprintf(platform.Stdout, "home skill: verified (%s)\n", res.Dir)
		return 0
	case update.RefreshStateRefreshed:
		fmt.Fprintf(platform.Stdout, "home skill: refreshed (%s)\n", res.Dir)
		return 0
	}
	fmt.Fprintf(platform.Stdout, "home skill: unexpected state %q (%s)\n", res.State, res.Dir)
	return 1
}

// cmdUpdatePlan prints the per-part plan without writing or installing
// anything. The binary row may resolve the newest release (existing 5 s
// bound); a resolution failure is reported on the binary row only, and the
// local rows are never blocked.
func cmdUpdatePlan(env platform.Env, versionFlag string, jsonOut bool, effective string) int {
	cwd, _ := os.Getwd()
	current := version
	named := versionFlag != ""
	var tag string
	var res update.Check
	var checkErr error
	if named {
		tag = versionFlag
		if err := install.ValidateVersion(tag); err != nil {
			platform.Die(err.Error(), 2)
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), update.RequestTimeout)
		res, checkErr = update.CheckChannel(ctx, update.CheckOptions{Current: version, Channel: effective, API: env.Get(install.EnvReleasesAPI)})
		cancel()
		if checkErr == nil {
			tag = res.Newest.Tag
		}
	}
	target := setup.RefreshTargetFor(env, cwd)
	// The plan rows are refused only for artifacts the migration would move
	// or remove: kept artifacts do not refuse a row (the refusal of
	// --all --project proceeds with one warning each).
	movable, _ := splitFormerNames(env, cwd)
	var former []string
	for _, action := range movable {
		former = append(former, action.Path)
	}
	channel := effective
	if !named && checkErr == nil {
		channel = res.Channel
	}
	parts := []update.Part{
		update.BinaryPart(tag, channel, current, checkErr, named),
		update.HomeSkillPart(env, version),
		blockPart(env, target, former),
		hooksPart(env, target, former),
		update.PluginPart(tag),
	}
	updateAvailable := false
	if named {
		updateAvailable = tag != current
	} else if checkErr == nil {
		updateAvailable = res.UpdateAvailable
	}
	p := &update.Plan{
		Mode:            "plan",
		Current:         current,
		Channel:         channel,
		Tag:             tag,
		UpdateAvailable: updateAvailable,
		Parts:           parts,
	}
	if jsonOut {
		if err := update.RenderJSON(platform.Stdout, p); err != nil {
			platform.Die("update: encoding the plan: "+err.Error(), 1)
		}
	} else {
		update.RenderText(platform.Stdout, p)
	}
	return 0
}

// cmdUpdateApplyAfterSame handles --all when the running binary is already
// the newest release (unchanged): the running process refreshes the home
// skill itself, then the project files (with --project) and the table.
// Under --json the skill step's and the writers' lines go to stderr: the
// table is the only stdout document.
func cmdUpdateApplyAfterSame(env platform.Env, channel, tag string, project, jsonOut bool) int {
	cwd, _ := os.Getwd()
	code := 0
	runWithHumanStderr(jsonOut, func() { code = cmdUpdateSkill(env) })
	if code != 0 {
		return code
	}
	if project {
		runWithHumanStderr(jsonOut, func() { cmdUpdateProject(env, cwd) })
	}
	printApplyTable(env, cwd, channel, tag, project, jsonOut, "same", "", nil)
	return 0
}

// cmdUpdateApplyAfterInstall handles --all once the binary was installed:
// the home skill is refreshed by the newly installed binary (an internal
// --skill re-exec, never by the running process), then the project files
// (with --project) and the table.
func cmdUpdateApplyAfterInstall(env platform.Env, res install.Result, channel, tag string, project, jsonOut bool) int {
	cwd, _ := os.Getwd()
	if res.Destination == "" {
		platform.Die("update: the install reported no destination", 1)
	}
	skillLine, err := reexecSkill(res.Destination, env, jsonOut)
	if err != nil {
		platform.Die("update: re-exec of the installed binary failed: "+err.Error(), 1)
	}
	if project {
		runWithHumanStderr(jsonOut, func() { cmdUpdateProject(env, cwd) })
	}
	printApplyTable(env, cwd, channel, tag, project, jsonOut, "installed", res.Destination, &skillLine)
	return 0
}

// homeSkillLinePattern is the child's one status line: "home skill: <state> (<dir>)",
// with an optional ": reason" tail on the skipped and refused states. The
// directory may contain anything a path holds — parentheses and colons
// included — so the capture is greedy and the closing parenthesis is the
// last one before the optional ": reason" tail at the end of the line;
// only a reason that itself ends in a parenthesis reads back as part of
// the directory.
var homeSkillLinePattern = regexp.MustCompile(`^home skill: (\S+) \((.*)\)(: .*)?$`)

// homeSkillStatus is the parsed form of the installed binary's status line:
// the state it printed, the directory it names, and -- only when the line
// does not parse -- the raw line that could not be read.
type homeSkillStatus struct {
	state string
	dir   string
	raw   string
}

// parseHomeSkillStatus reads the installed binary's home-skill status line
// out of the captured output, so the table carries the child's own result
// instead of recomputing the comparison with the running process's bundle.
// A line that does not parse yields the unknown state and the raw line.
func parseHomeSkillStatus(out string) homeSkillStatus {
	first := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if first == "" {
			first = line
		}
		if !strings.HasPrefix(line, "home skill: ") {
			continue
		}
		if m := homeSkillLinePattern.FindStringSubmatch(line); m != nil {
			return homeSkillStatus{state: m[1], dir: m[2]}
		}
		return homeSkillStatus{state: update.StateUnknown, raw: line}
	}
	return homeSkillStatus{state: update.StateUnknown, raw: first}
}

// reexecSkill re-execs the installed binary with the internal --skill step,
// which writes its own embedded bundle. The child's captured output is
// printed verbatim. Under --json the echo goes to stderr: stdout carries
// only the table. A bounded timeout and bounded output keep it a step,
// never a hang.
func reexecSkill(dest string, env platform.Env, jsonOut bool) (homeSkillStatus, error) {
	childEnv := env.Clone()
	childEnv["SOHO_BIN"] = dest
	argv := make([]string, 0, len(childEnv))
	for k, v := range childEnv {
		argv = append(argv, k+"="+v)
	}
	sort.Strings(argv)
	ctx, cancel := context.WithTimeout(context.Background(), skillReexecTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, dest, "update", "--skill")
	cmd.Env = argv
	cmd.WaitDelay = 5 * time.Second
	var out boundedOutput
	out.limit = skillReexecOutputLimit
	var errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &limitedWriter{w: &errOut, n: skillReexecOutputLimit}
	if err := cmd.Start(); err != nil {
		return homeSkillStatus{}, fmt.Errorf("start: %w", err)
	}
	runErr := cmd.Wait()
	if out.String() != "" {
		fmt.Fprint(humanStdout(jsonOut), out.String())
	}
	if runErr != nil {
		if s := strings.TrimSpace(errOut.String()); s != "" {
			fmt.Fprintln(humanStdout(jsonOut), s)
		}
		if ctx.Err() == context.DeadlineExceeded {
			return homeSkillStatus{}, fmt.Errorf("timed out after %s", skillReexecTimeout)
		}
		return homeSkillStatus{}, fmt.Errorf("exited: %w", runErr)
	}
	return parseHomeSkillStatus(out.String()), nil
}

// cmdUpdateProject refreshes the project's marked block and hooks through
// the no-migration entry point: the same setup writers and the same target
// decision, without any migration. The writers write their own lines and
// refuse with setup's own semantics. The former-plugin migration, the
// former-name migration, the presets, the assignments and the state-dir
// ignore stay with `soho setup`; a project refresh must never install,
// unlink or reload a Herdr plugin.
func cmdUpdateProject(env platform.Env, cwd string) {
	setup.CmdSetupNoMigration(env, cwd)
}

// printApplyTable re-reads the state after the apply and prints the
// per-part table (text or --json).
func printApplyTable(env platform.Env, cwd, channel, tag string, project, jsonOut bool, binaryState, binaryDetail string, skillStatus *homeSkillStatus) {
	cwd2 := cwd
	if cwd2 == "" {
		cwd2, _ = os.Getwd()
	}
	detail := binaryDetail
	if binaryState == "same" {
		detail = "already up to date"
	} else if detail == "" {
		detail = "installed " + tag
	}
	target := setup.RefreshTargetFor(env, cwd2)
	var skillPart update.Part
	if skillStatus != nil {
		if skillStatus.raw != "" {
			skillPart = update.Part{Name: update.PartHomeSkill, State: skillStatus.state, Detail: skillStatus.raw}
		} else {
			skillPart = update.Part{Name: update.PartHomeSkill, State: skillStatus.state, Detail: skillStatus.dir}
		}
	} else {
		skillPart = update.HomeSkillPart(env, version)
	}
	parts := []update.Part{
		{Name: update.PartBinary, State: binaryState, Detail: detail},
		skillPart,
		projectPart(env, project, target),
		projectHooksPart(env, project, target),
		update.PluginPart(tag),
	}
	p := &update.Plan{
		Mode:            "all",
		Current:         version,
		Channel:         channel,
		Tag:             tag,
		UpdateAvailable: binaryState == "installed",
		Parts:           parts,
	}
	if jsonOut {
		if err := update.RenderJSON(platform.Stdout, p); err != nil {
			platform.Die("update: encoding the table: "+err.Error(), 1)
		}
		return
	}
	update.RenderText(platform.Stdout, p)
}

// projectPart reports the block row: skipped when --project was not asked
// for, otherwise the selected target's post-apply state.
func projectPart(env platform.Env, project bool, target setup.RefreshTarget) update.Part {
	if !project {
		return update.Part{Name: update.PartBlock, State: update.StateSkipped, Detail: "no --project"}
	}
	return blockPart(env, target, nil)
}

// projectHooksPart reports the hooks row: skipped when --project was not
// asked for, otherwise the selected target's post-apply state.
func projectHooksPart(env platform.Env, project bool, target setup.RefreshTarget) update.Part {
	if !project {
		return update.Part{Name: update.PartHooks, State: update.StateSkipped, Detail: "no --project"}
	}
	return hooksPart(env, target, nil)
}

// blockPart reports the marked block row for the selected target: refused
// with the former-names reason when the migration would move or remove a
// former-name artifact, else the target file's post-apply state under the
// configured setup.block variant.
func blockPart(env platform.Env, target setup.RefreshTarget, former []string) update.Part {
	if len(former) > 0 {
		return update.Part{Name: update.PartBlock, State: update.StateRefused, Detail: formerNamesReason(former)}
	}
	return update.MarkedBlockPartFor(target.Dest, target.Ctx, env)
}

// hooksPart reports the hooks row for the selected target: refused with the
// former-names reason when the migration would move or remove a former-name
// artifact, else the selected settings, codex and pi files' post-apply
// state, computed from the hooks writer's own decisions over the target's
// tracking cache.
func hooksPart(env platform.Env, target setup.RefreshTarget, former []string) update.Part {
	if len(former) > 0 {
		return update.Part{Name: update.PartHooks, State: update.StateRefused, Detail: formerNamesReason(former)}
	}
	return update.HooksPartFor(env, target.Root, target.Local, target.Cache)
}

// skillUpdateAdvice is the one-line instruction to update the home skill to
// the release just installed. It prints the command and never runs it, and it
// makes no comparison: the still-running process carries the old embedded
// skill, so only the freshly installed tag can be named truthfully. A missing
// home skill is not this line's business (setup creates it).
func skillUpdateAdvice(env platform.Env, tag string) string {
	home := platform.HomeDir(platform.Current(), env)
	if home == "" {
		return ""
	}
	dir := filepath.Join(home, ".agents", "skills", "soho")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return update.NpxAdviceLine(tag)
}

// updateCheckJSON is the --check --json document. Newest, Published and Error
// are null when they do not apply (a failed check, or no release of the
// channel).
type updateCheckJSON struct {
	Schema          int     `json:"schema"`
	Current         string  `json:"current"`
	Channel         string  `json:"channel"`
	Newest          *string `json:"newest"`
	Published       *string `json:"published"`
	UpdateAvailable bool    `json:"update_available"`
	Checked         bool    `json:"checked"`
	Error           *string `json:"error"`
}

// updateCheck prints the check in text or JSON. It installs nothing and writes
// nothing: exit 0 when the check completed (with or without an update), 1 when
// it could not run.
func updateCheck(channel string, jsonOut bool, env platform.Env) int {
	ctx, cancel := context.WithTimeout(context.Background(), update.RequestTimeout)
	res, err := update.CheckChannel(ctx, update.CheckOptions{Current: version, Channel: channel, API: env.Get(install.EnvReleasesAPI)})
	cancel()
	if jsonOut {
		doc := updateCheckJSON{Schema: 1, Current: version, Channel: channel}
		if err != nil {
			reason := err.Error()
			doc.Error = &reason
		} else {
			tag := res.Newest.Tag
			doc.Newest = &tag
			doc.UpdateAvailable = res.UpdateAvailable
			doc.Checked = true
			if date := res.Newest.PublishedDate(); date != "" {
				doc.Published = &date
			}
		}
		out, marshalErr := json.Marshal(doc)
		if marshalErr != nil {
			platform.Die("update: encoding the check: "+marshalErr.Error(), 1)
		}
		fmt.Fprintf(platform.Stdout, "%s\n", out)
		if err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintf(platform.Stdout, "soho %s · could not check for updates: %s\n", version, err)
		return 1
	}
	if res.UpdateAvailable {
		when := ""
		if date := res.Newest.PublishedDate(); date != "" {
			when = " (" + date + ")"
		}
		// The advice must re-select the channel the check used: on the
		// binary's own channel the bare command says the same thing.
		advice := "soho update"
		if res.Channel != update.ChannelFor(version) {
			advice = "soho update --channel " + res.Channel
		}
		fmt.Fprintf(platform.Stdout, "soho %s · newest %s: %s%s · run: %s\n", version, res.Channel, res.Newest.Tag, when, advice)
		return 0
	}
	fmt.Fprintf(platform.Stdout, "soho %s · up to date (%s)\n", version, res.Channel)
	return 0
}
