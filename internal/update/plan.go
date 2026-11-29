package update

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
	skillassets "github.com/djalmajr/soho/skills"
)

// Part names of the plan table (fixed order).
const (
	PartBinary    = "binary"
	PartHomeSkill = "home_skill"
	PartBlock     = "marked_block"
	PartHooks     = "hooks"
	PartPlugin    = "plugin"
)

// Part states.
const (
	StateNamed        = "named"
	StateNewer        = "newer"
	StateSame         = "same"
	StateLower        = "lower"
	StateUnresolvable = "could-not-resolve"
	StateVerified     = "verified"
	StateDiffers      = "differs"
	StateMissing      = "missing"
	StateSkipped      = "skipped"
	StateRefused      = "refused"
	StateUnchanged    = "unchanged"
	StateUnknown      = "unknown"
)

// Part is one row of the plan table: a part, its state and a compact detail.
type Part struct {
	Name   string `json:"part"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

// Plan is the per-part table the CLI prints for --plan and after --all.
type Plan struct {
	Mode            string `json:"mode"`
	Current         string `json:"current"`
	Channel         string `json:"channel"`
	Tag             string `json:"tag"`
	UpdateAvailable bool   `json:"update_available"`
	Parts           []Part `json:"parts"`
}

// partLabel is the text-table display name of each part.
func partLabel(name string) string {
	switch name {
	case PartBinary:
		return "binary"
	case PartHomeSkill:
		return "home skill"
	case PartBlock:
		return "marked block"
	case PartHooks:
		return "hooks"
	case PartPlugin:
		return "plugin"
	}
	return name
}

// HomeSkillPart computes the home skill row without any network access:
// skipped for a dev build, missing when the directory does not exist,
// refused when it is not a plain directory (or a link sits anywhere in the
// path), verified when it already matches the embedded bundle, and differs
// when it needs the refresh.
func HomeSkillPart(env platform.Env, version string) Part {
	dir := HomeSkillDir(env)
	if !ReleaseVersion(version) {
		return Part{Name: PartHomeSkill, State: StateSkipped, Detail: "dev build — the home skill refresh is release-only"}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return Part{Name: PartHomeSkill, State: StateMissing, Detail: dir}
		}
		return Part{Name: PartHomeSkill, State: StateRefused, Detail: err.Error()}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Part{Name: PartHomeSkill, State: StateRefused, Detail: "the home skill directory is a symlink; refusing to write through it"}
	}
	if !info.IsDir() {
		return Part{Name: PartHomeSkill, State: StateRefused, Detail: "the home skill path is not a directory"}
	}
	if err := checkHomeAncestors(platform.HomeDir(platform.Current(), env), dir); err != nil {
		return Part{Name: PartHomeSkill, State: StateRefused, Detail: err.Error()}
	}
	same, err := skillassets.MatchesEmbedded(dir)
	if err != nil {
		return Part{Name: PartHomeSkill, State: StateRefused, Detail: err.Error()}
	}
	if same {
		return Part{Name: PartHomeSkill, State: StateVerified, Detail: dir}
	}
	return Part{Name: PartHomeSkill, State: StateDiffers, Detail: dir}
}

// MarkedBlockPart computes the marked block row: the target file's block is
// compared against the current setup text, read-only.
func MarkedBlockPart(root string) Part {
	raw, target := setupInstructionFile(root)
	if target == "" {
		return Part{Name: PartBlock, State: StateMissing, Detail: filepath.Join(root, "AGENTS.md")}
	}
	return markedBlockPart(target, &raw)
}

// MarkedBlockPartFor computes the marked block row for the one file the
// no-migration setup refresh would write: that file's block is compared
// against the current setup text, read-only. A missing file counts as
// missing, never as the canonical default.
func MarkedBlockPartFor(file string) Part {
	raw, err := platform.ReadTextFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return Part{Name: PartBlock, State: StateMissing, Detail: file}
		}
		return Part{Name: PartBlock, State: StateRefused, Detail: err.Error()}
	}
	return markedBlockPart(file, &raw)
}

// markedBlockPart compares the raw text of one file against the current
// setup text and names it in the row, read-only.
func markedBlockPart(file string, raw *string) Part {
	result := setuptext.SetupBlockResult(raw)
	if result == nil {
		return Part{Name: PartBlock, State: StateRefused, Detail: "the marked block is unpaired in " + file}
	}
	if *result == *raw {
		return Part{Name: PartBlock, State: StateUnchanged, Detail: file}
	}
	return Part{Name: PartBlock, State: StateDiffers, Detail: file}
}

// HooksPart computes the hooks row: the canonical Claude settings file and
// the codex hooks file are compared against the current setup text,
// read-only. The state names the worst of the files present.
func HooksPart(root string) Part {
	settings := filepath.Join(root, ".claude", "settings.json")
	localSettings := filepath.Join(root, ".claude", "settings.local.json")
	codex := filepath.Join(root, ".codex", "hooks.json")
	// Only the files that exist take a part: a missing settings file is the
	// existing setup checks' business, not this row's. The state names the
	// worst of the files present, and the detail names the differing files.
	worst := StateUnchanged
	present := 0
	first := ""
	var differing []string
	for _, path := range []string{settings, localSettings, codex} {
		raw, err := platform.ReadTextFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return Part{Name: PartHooks, State: StateRefused, Detail: err.Error()}
		}
		if present == 0 {
			first = path
		}
		present++
		var merged *string
		if strings.HasSuffix(path, "hooks.json") {
			merged = setuptext.CodexHooksResult(&raw)
		} else {
			merged = setuptext.SettingsHooksResult(&raw)
		}
		if merged == nil {
			return Part{Name: PartHooks, State: StateRefused, Detail: "the hooks file is unreadable or unpaired: " + path}
		}
		if *merged != raw {
			worst = StateDiffers
			differing = append(differing, path)
		}
	}
	if present == 0 {
		return Part{Name: PartHooks, State: StateMissing, Detail: settings}
	}
	if len(differing) > 0 {
		return Part{Name: PartHooks, State: worst, Detail: strings.Join(differing, ", ")}
	}
	return Part{Name: PartHooks, State: worst, Detail: first}
}

// HooksPartFor computes the hooks row for the selected target: the Claude
// settings file the refresh would write (the local settings file in local
// mode, the canonical one otherwise), the codex hooks file and the pi
// extension are compared against the current setup text, read-only. A
// missing pi extension counts as differs because the refresh writes it; a
// stale one does too. An unmarked pi extension leaves the refresh untouched
// by the writer's own warning, so it counts as unchanged. The state names
// the worst of the files present, and the detail names the differing files.
func HooksPartFor(root string, local bool) Part {
	settingsRel := ".claude/settings.json"
	if local {
		settingsRel = ".claude/settings.local.json"
	}
	settings := filepath.Join(root, filepath.FromSlash(settingsRel))
	codex := filepath.Join(root, filepath.FromSlash(".codex/hooks.json"))
	pi := filepath.Join(root, filepath.FromSlash(".pi/extensions/soho-inbound.ts"))
	// Only the settings and codex files that exist take a part: a missing
	// settings file is the existing setup checks' business, not this row's.
	worst := StateUnchanged
	present := 0
	first := ""
	var differing []string
	for _, path := range []string{settings, codex} {
		raw, err := platform.ReadTextFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return Part{Name: PartHooks, State: StateRefused, Detail: err.Error()}
		}
		if present == 0 {
			first = path
		}
		present++
		var merged *string
		if strings.HasSuffix(path, "hooks.json") {
			merged = setuptext.CodexHooksResult(&raw)
		} else {
			merged = setuptext.SettingsHooksResult(&raw)
		}
		if merged == nil {
			return Part{Name: PartHooks, State: StateRefused, Detail: "the hooks file is unreadable or unpaired: " + path}
		}
		if *merged != raw {
			worst = StateDiffers
			differing = append(differing, path)
		}
	}
	piRaw, err := platform.ReadTextFile(pi)
	switch {
	case err == nil:
		present++
		if first == "" {
			first = pi
		}
		merged := setuptext.PiInboundResult(&piRaw)
		if merged == nil {
			// An unmarked extension is left untouched by the writer's own
			// warning: the refresh changes nothing about it.
			break
		}
		if *merged != piRaw {
			worst = StateDiffers
			differing = append(differing, pi)
		}
	case os.IsNotExist(err):
		// The refresh writes the extension: an absent file counts as differs.
		worst = StateDiffers
		differing = append(differing, pi)
	default:
		return Part{Name: PartHooks, State: StateRefused, Detail: err.Error()}
	}
	if len(differing) > 0 {
		return Part{Name: PartHooks, State: worst, Detail: strings.Join(differing, ", ")}
	}
	if first == "" {
		first = settings
	}
	return Part{Name: PartHooks, State: worst, Detail: first}
}

// setupInstructionFile returns the raw text of the instruction file
// carrying the soho block, and the file itself. A marker-carrying canonical
// file wins over the local one; an empty target means no file carries one.
func setupInstructionFile(root string) (string, string) {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "CLAUDE.local.md"} {
		file := filepath.Join(root, name)
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		raw, err := platform.ReadTextFile(file)
		if err == nil && (strings.Contains(raw, setuptext.SetupStart) || strings.Contains(raw, setuptext.LegacySetupStart)) {
			return raw, file
		}
	}
	return "", ""
}

// BinaryPart is the binary row: resolved from the release check (or the
// explicit --version tag), never written by the plan.
func BinaryPart(tag, channel, current string, checkErr error, named bool) Part {
	if named {
		return Part{Name: PartBinary, State: StateNamed, Detail: tag}
	}
	if checkErr != nil {
		return Part{Name: PartBinary, State: StateUnresolvable, Detail: checkErr.Error()}
	}
	if Same(tag, current) {
		return Part{Name: PartBinary, State: StateSame, Detail: fmt.Sprintf("newest %s: %s", channel, tag)}
	}
	if Lower(tag, current) {
		return Part{Name: PartBinary, State: StateLower, Detail: fmt.Sprintf("newest %s: %s (lower than the running %s)", channel, tag, current)}
	}
	return Part{Name: PartBinary, State: StateNewer, Detail: fmt.Sprintf("newest %s: %s", channel, tag)}
}

// PluginPart is the plugin row: unknown, never claimed to have a version,
// with the existing install guidance.
func PluginPart(tag string) Part {
	ref := tag
	if ref == "" {
		ref = "<tag>"
	}
	return Part{Name: PartPlugin, State: StateUnknown, Detail: fmt.Sprintf("never auto-installed — herdr plugin install djalmajr/soho/plugin --ref %s", ref)}
}

// PluginPartDetail is the plugin guidance line, for the apply output.
func PluginPartDetail(tag string) string {
	return PluginPart(tag).Detail
}

// PlanJSONSchema is the schema version of the new companion document.
const PlanJSONSchema = 1

// RenderJSON writes the plan as one JSON object (schema 1 of the new shape).
func RenderJSON(w io.Writer, plan *Plan) error {
	doc := struct {
		Schema          string `json:"schema"`
		Current         string `json:"current"`
		Channel         string `json:"channel"`
		Tag             string `json:"tag"`
		UpdateAvailable bool   `json:"update_available"`
		Parts           []Part `json:"parts"`
	}{
		Schema:          "1",
		Current:         plan.Current,
		Channel:         plan.Channel,
		Tag:             plan.Tag,
		UpdateAvailable: plan.UpdateAvailable,
		Parts:           plan.Parts,
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(w, string(out)+"\n")
	return err
}

// RenderText writes the plan as the text table.
func RenderText(w io.Writer, plan *Plan) {
	fmt.Fprintf(w, "soho update --%s (current %s, channel %s)\n", plan.Mode, plan.Current, plan.Channel)
	for _, part := range plan.Parts {
		line := partLabel(part.Name) + "  " + part.State
		if part.Detail != "" {
			line += "  " + part.Detail
		}
		fmt.Fprintln(w, "  "+line)
	}
}
