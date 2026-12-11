package spawn

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// resolveFxSpawnLaunchProfile is the fx native gate. It runs where the
// launch profile resolves — before any reuse commit, pane creation or Core
// start, so a refused request (and a refused reopen preflight) leaves the
// existing worker untouched. It reads only the requested MCP policy and the
// workspace directory: no config, no provider, no user home. userArgs are
// the already-resolved configured native args (args.fx and the role/lane
// args) plus the CLI native args, so the profile resolver can pin the
// gateway provider only when the user did not name one themselves.
func resolveFxSpawnLaunchProfile(mcp, cwd, model string, env platform.Env, userArgs []string) (kinds.LaunchProfile, error) {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return kinds.LaunchProfile{}, errors.New("spawn: fx workers require native Core (SOHO_TRANSPORT=hc); the legacy Herdr TUI has no fx launch path yet — spawn fx from a native Core session")
	}
	if len(core.McpNames(mcp)) > 0 {
		return kinds.LaunchProfile{}, errors.New("spawn: fx cannot limit its MCP servers to a per-process list; use mcp=none (private launch home) or mcp=inherit")
	}
	if mcp == "none" {
		// A private FX_HOME hides the user layer only. The pinned fx build
		// consults exactly one project location — the workspace's own
		// .mcp.json — verified against the pinned binary; presence there
		// cannot be hidden, so the launch refuses rather than reports an
		// isolation it does not deliver.
		path := filepath.Join(cwd, ".mcp.json")
		if _, err := os.Lstat(path); err == nil {
			return kinds.LaunchProfile{}, fmt.Errorf("spawn: fx mcp=none refused: %s would still be read as the project's MCP file; review it or launch with mcp=inherit", text.SanitizeCause(path))
		} else if !errors.Is(err, fs.ErrNotExist) {
			return kinds.LaunchProfile{}, fmt.Errorf("spawn: fx mcp=none refused: cannot inspect the project's .mcp.json (%v); absence cannot be proved", err)
		}
	}
	return launchprofile.ResolveFxNative(model, userArgs)
}

// preflightFxNativeArgs states, in one clear message, the first token of the
// final launch argv the pinned fx interactive grammar does not accept. It
// runs before any start so a bad configured or user argument never opens a
// pane or a terminal. The shared profile validator re-checks the same shape
// value-free at the backend.
func preflightFxNativeArgs(mcp string, args []string) {
	seen := map[string]int{}
	modes := 0
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") {
			fxRefuse("fx launch takes no positional arguments (a positional prompt or subcommand is not a managed interactive session); pass flags only")
		}
		if tok == "--" {
			fxRefuse("fx launch takes no positional arguments; an end-of-options marker would start a one-shot prompt")
		}
		if tok == "-c" || tok == "--continue" || tok == "-r" || tok == "--resume" {
			fxRefuse(fmt.Sprintf("'%s' would make fx resume an earlier session instead of starting a new one", text.SanitizeCause(tok)))
		}
		if strings.Contains(tok, "=") {
			fxRefuse(fmt.Sprintf("the attached form %s is not verified for the pinned fx build; pass the flag and its value as two arguments", text.SanitizeCause(tok)))
		}
		if fxExitFirstFlags[tok] {
			fxRefuse(fmt.Sprintf("fx flag %s prints and exits without opening the interactive session a managed worker needs", text.SanitizeCause(tok)))
		}
		value := fxFlagKind(tok)
		if value == fxFlagUnknown {
			fxRefuse(fmt.Sprintf("fx does not accept native arg %s for a managed interactive launch", text.SanitizeCause(tok)))
		}
		if fxModeFlags[tok] {
			modes++
			if modes > 1 {
				fxRefuse(fmt.Sprintf("%s selects a second permission mode; fx launches with exactly one", text.SanitizeCause(tok)))
			}
		}
		if value == fxFlagValue || value == fxFlagRepeatable {
			if i+1 >= len(args) {
				fxRefuse(fmt.Sprintf("fx flag %s is missing its value", text.SanitizeCause(tok)))
			}
			i++
			if !fxUsableValue(args[i]) {
				fxRefuse(fmt.Sprintf("fx flag %s needs a plain non-empty value", text.SanitizeCause(tok)))
			}
			seen[tok]++
			if value == fxFlagValue && seen[tok] > 1 {
				fxRefuse(fmt.Sprintf("fx flag %s may appear only once", text.SanitizeCause(tok)))
			}
			if tok == "--add-dir" && mcp == "none" {
				fxRefuse("fx mcp=none refused: --add-dir adds a workspace whose MCP file a private launch home cannot hide; drop it or launch with mcp=inherit")
			}
		}
	}
}

type fxFlagShape uint8

const (
	fxFlagUnknown fxFlagShape = iota
	fxFlagBool
	fxFlagValue
	fxFlagRepeatable
)

func fxFlagKind(tok string) fxFlagShape {
	switch tok {
	case "--context-limit", "--add-dir", "--tool-placement":
		return fxFlagRepeatable
	case "--provider", "--provider-order", "--model", "--effort", "--profile", "--instances", "--permission-mode":
		return fxFlagValue
	case "--no-additional-dirs", "--provider-strict", "--no-provider-strict", "--fast", "--no-fast",
		"--ultrafast", "--no-ultrafast", "--ask", "--auto", "--full-access", "--yolo":
		return fxFlagBool
	}
	return fxFlagUnknown
}

var fxModeFlags = map[string]bool{"--permission-mode": true, "--ask": true, "--auto": true, "--full-access": true, "--yolo": true}

// fxExitFirstFlags print and leave before the TUI ever opens, so they can
// never carry a managed interactive session; the profile validator refuses
// them the same way, value-free.
var fxExitFirstFlags = map[string]bool{"-h": true, "--help": true, "-v": true, "--version": true}

func fxUsableValue(value string) bool {
	if value == "" || strings.HasPrefix(value, "-") {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func fxRefuse(message string) {
	core.DieFriction("spawn: "+message, 2, "", "")
}

// armFxMcpHome gives one mcp=none fx launch its private user layer. Every
// launch gets a brand-new directory under the project's ignored SoHo state
// dir, created exclusively right before the Core start: a leftover folder
// from an earlier launch (which fx fills with its own user-layer files,
// mcp.json included) is never reused, not even when a reopen relaunches
// the same worker name. SoHo owns the path, sets it through the launch
// profile channel (never the ambient environment), and nothing is copied
// from or written to the user's own configuration.
func armFxMcpHome(o *spawnOptions, sd string) {
	if o.mcp != "none" {
		return
	}
	root := filepath.Join(sd, "fx-home")
	if err := os.MkdirAll(root, 0o700); err != nil {
		core.DieFriction(fmt.Sprintf("spawn: cannot create the private fx launch home for '%s': %v", o.name, err), 4, "", "")
	}
	dir, err := os.MkdirTemp(root, o.name+".")
	if err != nil {
		core.DieFriction(fmt.Sprintf("spawn: cannot create the private fx launch home for '%s': %v", o.name, err), 4, "", "")
	}
	o.launchProfile.EnvOverrides = map[string]string{"FX_HOME": dir}
}
