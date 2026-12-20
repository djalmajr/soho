package spawn

// Native Core launch policy for interactive crush workers (issue 565).
//
// crush 0.104.0 layers its configuration low→high: the system config
// /etc/crush/crush.json, the user config $CRUSH_GLOBAL_CONFIG/crush.json
// (else ~/.config/crush/crush.json, plus a crushrc shell sibling executed
// at load), the machine data layer $CRUSH_GLOBAL_DATA/crush.json (else
// $XDG_DATA_HOME/crush/crush.json, where the TUI writes its per-repository
// overrides) and, with the highest priority, the workspace data file
// <data-dir>/crush.json — the explicit --data-dir flag beats CRUSH_DATA_DIR,
// which beats the default .crush inside the project. Project configs named
// .crushrc, crushrc, .crush.json or crush.json are found by a bounded walk
// from the working directory up to the git working-tree root (the working
// directory itself when no repository is detected).
//
// mcp=none therefore pins three layers — CRUSH_GLOBAL_CONFIG,
// CRUSH_GLOBAL_DATA and a private explicit --data-dir — and refuses the
// launch before the child starts when a layer it cannot pin could still
// carry MCP servers or move the policy: the system config, or any of the
// four project config names between the worker directory and the project
// boundary. A project crushrc/.crushrc is never executed to find out what
// it holds: presence alone refuses. mcp=inherit keeps every layer the user
// chose to inherit and adds nothing, and never writes the user's layers, so
// a model or effort the caller explicitly asked for has nowhere to ride and
// refuses; one SoHo only materialized from a role or config default launches
// unpinned with a warning, because a role written for another assistant must
// not block a crush worker.
//
// The guarantee is at-launch: the pinned source keeps a staleness snapshot
// over every lookup path and re-reads on change, so a worker (or a person)
// who creates a project config mid-session can introduce MCP servers into
// the running TUI. SoHo's pin covers what the child loads when it starts;
// in-session additions land in the SoHo-pinned layers only through the
// TUI's own writes.

import (
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// crushGuardTimeoutMs bounds the git lookup the project-boundary check runs.
const crushGuardTimeoutMs = 2000

// crushProjectConfigNames are the four project-layer config names crush
// 0.104.0 looks up on its bounded walk, in the order its lookup lists
// them (the names never change per directory).
var crushProjectConfigNames = []string{".crushrc", "crushrc", ".crush.json", "crush.json"}

// crushSystemConfigPath is crush's system config layer on unix (pinned
// v0.104.0 internal/config crush-config_unix.go). It is a test seam: the
// guard refuses the launch while the file exists, and a test points the
// variable at a fixture path.
var crushSystemConfigPath = "/etc/crush/crush.json"

// The value-free crush refusals. They name the policy and the files crush
// reads, never the caller's configured selection, so no model, provider or
// configuration text leaks through the error channel.
var (
	errCrushLegacyTransport = errors.New("spawn: crush workers need transport=hc (native Core); the legacy TUI kind contract is unverified, no pane was opened")
	errCrushMcpList         = errors.New("spawn: crush does not support an MCP server name list (no launch mechanism enforces it per process); use mcp=none or mcp=inherit")
	errCrushPinNeedsNone    = errors.New("spawn: crush model and effort pinning requires mcp=none (the pin rides the isolated config layer; inherited layers are never written)")
	errCrushModelGrammar    = errors.New("spawn: crush model selection must be provider/model with no variant marker")
	errCrushEffortCombo     = errors.New("spawn: crush pins effort only as low, medium or high on an explicit openai provider/model selection (its config enum); every other combination is refused")
)

// crushNoPinNote is the value-free warning for an inherited selection: a
// model or effort SoHo materialized from a role, lane or config layer (not
// from a flag the caller gave this spawn) that crush's pin cannot carry
// launches unpinned with this note instead of refusing. Only a selection
// the caller explicitly asked for is refused when crush cannot express it;
// a role written for another assistant must not block a crush worker.
const crushNoPinNote = "spawn: crush starts without a full model or effort pin: the selection came from an inherited SoHo default, and crush's config pin carries only what it can express (a flag-given selection crush cannot express refuses instead)"

// crushLaunchProfile resolves the crush native profile for one spawn. It
// reads the filesystem for the mcp=none source guards and the fixed project
// boundary lookup, creates nothing: the directories and the pin file are
// materialized by crushMaterializeLaunch on the way to Start.
//
// explicitModel and explicitEffort say whether the selection came from a
// flag the caller gave this spawn (RoleSettings provenance "flag"). An
// explicit selection crush cannot express refuses; an inherited one (a role,
// lane or config default written for another assistant) launches without the
// missing pin and notes it through warn. The pin itself always carries what
// it can express, inherited selection included.
func crushLaunchProfile(o spawnOptions, cwd, model, effort string, explicitModel, explicitEffort bool, ctx *core.Config, env platform.Env, warn func(string)) (kinds.LaunchProfile, error) {
	if warn == nil {
		warn = func(string) {}
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return kinds.LaunchProfile{}, errCrushLegacyTransport
	}
	if len(core.McpNames(o.mcp)) > 0 {
		return kinds.LaunchProfile{}, errCrushMcpList
	}
	if o.mcp != "none" {
		// inherit (or the absent default): every layer the user chose to
		// inherit stays as it is; SoHo writes none of them, so an explicit
		// selection has nowhere to ride and refuses. An inherited default
		// launches unpinned instead of blocking the worker.
		if model != "" || effort != "" {
			if explicitModel || explicitEffort {
				return kinds.LaunchProfile{}, errCrushPinNeedsNone
			}
			warn(crushNoPinNote)
		}
		return kinds.LaunchProfile{Name: launchprofile.CrushNativeProfile}, nil
	}
	pinnable := true
	provider := ""
	if model != "" {
		p, _, err := crushSplitModel(model)
		if err != nil {
			if explicitModel {
				return kinds.LaunchProfile{}, err
			}
			pinnable = false
		}
		provider = p
	}
	if effort != "" && (provider != "openai" || !crushEffortPinnable(effort)) {
		if explicitEffort {
			return kinds.LaunchProfile{}, errCrushEffortCombo
		}
		pinnable = false
	}
	if !pinnable {
		warn(crushNoPinNote)
	}
	if err := crushGuardConfigSources(env, o.cwd); err != nil {
		return kinds.LaunchProfile{}, err
	}
	// Each launch gets a fresh base: a reopen or a same-name worker reuses
	// nothing, and files a previous crush wrote (its own config writes, a
	// pin of an older model) can never leak into the new layer. The label
	// is the worker name when one was given (the derived name only exists
	// a bit later in the spawn flow, so the role is the fallback).
	label := o.name
	if label == "" {
		label = o.role
	}
	base := filepath.Join(core.StateDirPath(ctx, env, cwd), "crush-launch", label+"-"+crushLaunchToken())
	return kinds.LaunchProfile{
		Name:      launchprofile.CrushNativeProfile,
		ExtraArgs: []string{"--data-dir", filepath.Join(base, "workspace")},
		EnvOverrides: map[string]string{
			"CRUSH_GLOBAL_CONFIG": filepath.Join(base, "config"),
			"CRUSH_GLOBAL_DATA":   filepath.Join(base, "data"),
		},
	}, nil
}

// crushGuardConfigSources refuses the launch while a layer crush will read
// can carry MCP settings, an unsafe lookup or an unverified policy: the
// system config file, or any project config name between the worker
// directory and the project boundary. A worker may see the logical or
// physical working directory. Check both ancestor chains against the
// same boundary (the git working-tree root, else the working directory).
// If the physical directory cannot be resolved, refuse before Start.
// Lstat counts a config symlink as presence without following it.
func crushGuardConfigSources(env platform.Env, cwd string) error {
	present, err := crushConfigPresent(crushSystemConfigPath)
	if err != nil {
		return fmt.Errorf("spawn: crush refuses to start: the system config %s could not be inspected (%s), so an MCP layer SoHo cannot pin cannot be ruled out; launch without mcp=none", crushSystemConfigPath, text.SanitizeCause(err.Error()))
	}
	if present {
		return fmt.Errorf("spawn: crush refuses to start: the system config %s exists and could carry an MCP layer SoHo cannot pin; remove it or launch without mcp=none", crushSystemConfigPath)
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = filepath.Clean(cwd)
	}
	physical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fmt.Errorf("spawn: crush refuses to start: the worker directory could not be resolved (%s), so the bounded config walk cannot match the physical path the child will walk; launch without mcp=none", text.SanitizeCause(err.Error()))
	}
	boundary := crushProjectBoundary(env, physical)
	if err := crushGuardProjectChain(physical, boundary); err != nil {
		return err
	}
	if abs != physical {
		return crushGuardProjectChain(abs, boundary)
	}
	return nil
}

func crushGuardProjectChain(dir, boundary string) error {
	boundaryInfo, _ := os.Stat(boundary)
	for {
		for _, name := range crushProjectConfigNames {
			present, err := crushConfigPresent(filepath.Join(dir, name))
			if err != nil {
				return fmt.Errorf("spawn: crush refuses to start: the project config %s could not be inspected (%s), so a layer SoHo cannot pin cannot be ruled out; launch without mcp=none", name, text.SanitizeCause(err.Error()))
			}
			if present {
				return fmt.Errorf("spawn: crush refuses to start: the project config %s sits in a directory of the bounded lookup and could carry MCP or data settings SoHo cannot pin; remove it or launch without mcp=none", name)
			}
		}
		if dir == boundary {
			return nil
		}
		// Crush stops at the same directory even when its spelling differs
		// through a symlink or the case of a component.
		if info, err := os.Stat(dir); err == nil && boundaryInfo != nil && os.SameFile(info, boundaryInfo) {
			return nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// crushConfigPresent reports presence without following links. Any
// inspection error other than plain absence is returned: an unreadable
// parent or a failed stat cannot rule the layer out, and mcp=none refuses
// on it instead of guessing absence.
func crushConfigPresent(path string) (bool, error) {
	if _, err := os.Lstat(path); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

// crushLaunchToken is a per-process random suffix so two launches of the
// same worker name (a reopen included) never share an isolated layer.
func crushLaunchToken() string {
	var raw [6]byte
	if _, err := crand.Read(raw[:]); err != nil {
		return "0"
	}
	return hex.EncodeToString(raw[:])
}

// crushProjectBoundary is the directory the bounded project walk stops at:
// the git working-tree root when git answers for the directory (linked
// worktrees report their own root, as crush's own worktreeRoot does), else
// the directory itself, exactly like crush's projectBoundary.
func crushProjectBoundary(env platform.Env, dir string) string {
	// The worker directory is caller-controlled and this probe runs without
	// -C, so an inherited GIT_DIR or config-injection variable would move
	// the boundary and blind the bounded config walk (SOH-866).
	res := platform.RunCli("git", []string{"rev-parse", "--show-toplevel"}, platform.RunOptions{Env: scrubbedGitEnv(env), TimeoutMs: crushGuardTimeoutMs, Cwd: dir})
	if !res.NotFound && !res.TimedOut && res.Status != nil && *res.Status == 0 {
		root, _, _ := strings.Cut(strings.TrimRight(res.Stdout, "\r\n"), "\n")
		if root != "" && filepath.IsAbs(root) {
			return filepath.Clean(root)
		}
	}
	return dir
}

// crushSplitModel splits a provider/model selection at the first slash:
// both halves nonempty, the provider without another slash or a variant
// marker, and no '#' anywhere (crush's config pin has no variant concept).
// The model id may itself contain slashes.
func crushSplitModel(model string) (provider, modelID string, err error) {
	i := strings.Index(model, "/")
	if i <= 0 || i == len(model)-1 {
		return "", "", errCrushModelGrammar
	}
	provider, modelID = model[:i], model[i+1:]
	if strings.ContainsRune(provider, '/') || strings.ContainsRune(model, '#') {
		return "", "", errCrushModelGrammar
	}
	for _, r := range model {
		if unicode.IsControl(r) {
			return "", "", errCrushModelGrammar
		}
	}
	return provider, modelID, nil
}

// crushEffortPinnable reports whether crush's config enum carries the
// effort: exactly low, medium or high (xhigh and max refuse, never
// silently downgrade).
func crushEffortPinnable(effort string) bool {
	return effort == "low" || effort == "medium" || effort == "high"
}

// crushSelectedModel is one entry of crush's models pin (pinned v0.104.0
// internal/config SelectedModel): the model id, the provider key and, for
// supported OpenAI-family models only, the reasoning effort.
type crushSelectedModel struct {
	Model           string `json:"model"`
	Provider        string `json:"provider"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// crushPinConfig is the isolated known config shape the pin file carries:
// the selected TUI model under the large key of the models map.
type crushPinConfig struct {
	Models map[string]crushSelectedModel `json:"models"`
}

// crushMaterializeLaunch creates the isolated layers an mcp=none crush
// launch pins and writes the model pin into the redirected config layer.
// It runs on the way to Start, after every guard and validation refused
// what cannot launch, and only for a profile that carries the pins.
func crushMaterializeLaunch(profile kinds.LaunchProfile, model, effort string) error {
	if profile.Name != launchprofile.CrushNativeProfile || len(profile.EnvOverrides) == 0 {
		return nil
	}
	configDir := profile.EnvOverrides["CRUSH_GLOBAL_CONFIG"]
	dataDir := profile.EnvOverrides["CRUSH_GLOBAL_DATA"]
	wsDir := crushWorkspacePinDir(profile)
	if configDir == "" || dataDir == "" || wsDir == "" {
		return errors.New("crush launch pins are incomplete")
	}
	// Fresh layer: the launch base is unique per resolution, and a layer
	// directory that already exists fails here instead of inheriting an
	// earlier launch's writes.
	if err := os.MkdirAll(filepath.Dir(configDir), 0o700); err != nil {
		return err
	}
	for _, dir := range []string{configDir, dataDir, wsDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if model == "" {
		return nil
	}
	provider, modelID, err := crushSplitModel(model)
	if err != nil {
		// An inherited default the grammar cannot express (an alias like
		// auto, another assistant's model id): the resolver already warned
		// and launched unpinned; the isolated layers stay as created.
		return nil
	}
	pinned := crushSelectedModel{Model: modelID, Provider: provider}
	if effort != "" && provider == "openai" && crushEffortPinnable(effort) {
		pinned.ReasoningEffort = effort
	}
	pin := crushPinConfig{Models: map[string]crushSelectedModel{"large": pinned}}
	data, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(configDir, "crush.json"), append(data, '\n'), 0o600)
}

// CrushReopenCarries gates the model and effort a reopen re-injects as
// explicit spawn flags for a crush worker: only the selection the crush
// launch actually pinned carries. A value SoHo only materialized as an
// inherited default and never applied (a role effort of xhigh, an alias
// model) must not be promoted to explicit on reopen, or the replacement
// refuses for the very default the opening spawn only warned about. The
// effort carries only when the pair rides the pin (an openai provider/model
// with a pinnable effort); the model carries alone whenever its grammar
// pins, mirroring what crushMaterializeLaunch wrote.
func CrushReopenCarries(model, effort string) (carryModel, carryEffort bool) {
	if model == "" {
		return false, false
	}
	provider, _, err := crushSplitModel(model)
	if err != nil {
		return false, false
	}
	if effort == "" || provider != "openai" || !crushEffortPinnable(effort) {
		return true, false
	}
	return true, true
}

// crushWorkspacePinDir returns the --data-dir path the profile pins, or ""
// when it carries no pair.
func crushWorkspacePinDir(profile kinds.LaunchProfile) string {
	for i := 0; i+1 < len(profile.ExtraArgs); i++ {
		if profile.ExtraArgs[i] == "--data-dir" {
			return profile.ExtraArgs[i+1]
		}
	}
	return ""
}
