package launchprofile

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FxNativeProfile is the one profile a native Core fx worker carries. fx
// self-reports the 7501 status with app=fx, but only under this profile is
// the launch treated as a SoHo-managed interactive session: the profile
// label names the private environment contract (an optional SoHo-created
// FX_HOME) and the pinned interactive argv grammar below.
const FxNativeProfile = "fx-native-v1"

// ResolveFxNative returns the fx native profile. An explicit model rides as
// the exact --model pair, preceded by the pinned --provider gateway pair so
// the launch does not inherit whatever provider the user's fx settings name.
// A provider the user already named in userArgs (the configured args.fx or
// role/lane args plus the CLI native args) wins: no gateway pair is added,
// so the merged argv never carries two --provider flags. With no model
// nothing is added. Every other interactive flag stays with the spawn's
// kind tables. It reads nothing and mutates nothing.
func ResolveFxNative(model string, userArgs []string) (Profile, error) {
	if model == "" {
		return Profile{Name: FxNativeProfile}, nil
	}
	if err := validateFxFlagValue(model); err != nil {
		return Profile{}, err
	}
	args := []string{}
	if !fxUserNamesProvider(userArgs) {
		args = append(args, "--provider", "gateway")
	}
	args = append(args, "--model", model)
	return Profile{Name: FxNativeProfile, ModelArgs: args}, nil
}

// fxUserNamesProvider reports whether userArgs already carry a --provider
// flag in flag position. Values of value-taking flags are skipped, so a
// provider-shaped value token never counts as the user's own provider.
func fxUserNamesProvider(args []string) bool {
	for i := 0; i < len(args); i++ {
		if args[i] == "--provider" {
			return true
		}
		if fxValueFlags[args[i]] || fxRepeatableFlags[args[i]] {
			i++
		}
	}
	return false
}

// fxValueFlags are the pinned interactive flags that take one separate
// value token, read from the pinned fx 0.0.18 interactive help.
var fxValueFlags = map[string]bool{
	"--provider":        true,
	"--provider-order":  true,
	"--model":           true,
	"--effort":          true,
	"--profile":         true,
	"--instances":       true,
	"--permission-mode": true,
}

// fxRepeatableFlags are the pinned flags documented as repeatable.
var fxRepeatableFlags = map[string]bool{
	"--context-limit":  true,
	"--add-dir":        true,
	"--tool-placement": true,
}

// fxBoolFlags are the pinned interactive flags that take no value. The
// permission-mode shortcuts count as mode selections, not plain bools. The
// exit-first flags (-h, --help, -v, --version) are deliberately absent:
// they print and leave without ever opening the interactive session SoHo
// would have to observe, so a managed launch refuses them.
var fxBoolFlags = map[string]bool{
	"--no-additional-dirs": true,
	"--provider-strict":    true,
	"--no-provider-strict": true,
	"--fast":               true,
	"--no-fast":            true,
	"--ultrafast":          true,
	"--no-ultrafast":       true,
}

var fxModeSelectionFlags = map[string]bool{
	"--permission-mode": true,
	"--ask":             true,
	"--auto":            true,
	"--full-access":     true,
	"--yolo":            true,
}

// validateFxArgs accepts only the interactive argv shape the spawn builds
// for the pinned fx 0.0.18: recognized flags with separate values, no
// attached-value form, no resume flags, no end-of-options marker and no
// positional token (a positional is fx's one-shot prompt path or a
// subcommand, never an interactive session SoHo can observe). At most one
// permission mode may be selected across the flag and its shortcuts. Every
// refusal is the one fixed value-free error.
func validateFxArgs(args []string) error {
	seen := map[string]int{}
	modes := 0
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") {
			// Positional prompt/subcommand or attached-value form the
			// pinned grammar does not verify.
			return ErrInvalidNativeProfile
		}
		if tok == "--" || tok == "-c" || tok == "--continue" || tok == "-r" || tok == "--resume" {
			return ErrInvalidNativeProfile
		}
		if fxModeSelectionFlags[tok] {
			modes++
			if modes > 1 {
				return ErrInvalidNativeProfile
			}
		}
		switch {
		case fxBoolFlags[tok]:
			continue
		case fxValueFlags[tok] || fxRepeatableFlags[tok]:
			i++
			if i >= len(args) {
				return ErrInvalidNativeProfile
			}
			if err := validateFxFlagValue(args[i]); err != nil {
				return err
			}
			seen[tok]++
			if !fxRepeatableFlags[tok] && seen[tok] > 1 {
				return ErrInvalidNativeProfile
			}
			continue
		case fxModeSelectionFlags[tok]:
			// A permission-mode shortcut: already counted above.
			continue
		default:
			return ErrInvalidNativeProfile
		}
	}
	return nil
}

// validateFxFlagValue keeps every flag value a single portable token:
// nonempty, valid UTF-8, free of control characters, never option-shaped
// and bounded like the other profile paths.
func validateFxFlagValue(value string) error {
	if value == "" || strings.HasPrefix(value, "-") || len(value) > 1024 || !utf8.ValidString(value) {
		return ErrInvalidNativeProfile
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return ErrInvalidNativeProfile
		}
	}
	return nil
}

// validateFxOverrides admits either no environment override — an fx launch
// that inherits the user's MCP configuration — or exactly the one private
// FX_HOME directory SoHo created for the worker. No other key may arrive
// through the profile channel.
func validateFxOverrides(overrides map[string]string) error {
	if len(overrides) == 0 {
		return nil
	}
	if len(overrides) != 1 {
		return ErrInvalidNativeProfile
	}
	value, ok := overrides["FX_HOME"]
	if !ok || value == "" || len(value) > 4096 || !filepath.IsAbs(value) {
		return ErrInvalidNativeProfile
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return ErrInvalidNativeProfile
		}
	}
	return nil
}

// FxNativeObserved reports whether one terminal observation is exactly the
// native fx launch: the exact fx profile label, the record's own reported
// flag, the reporter application fx (the app's own observed identity) and
// the raw native lifecycle live.
func FxNativeObserved(profile string, reported bool, app, nativeState string) bool {
	return profile == FxNativeProfile && reported && app == "fx" && nativeState == "live"
}

// FxNativeReady additionally requires the mapped agent activity to have
// settled (idle or done). fx reports its own initial idle state at startup,
// so a settled record under this profile proves the interactive session is
// up.
func FxNativeReady(profile string, reported bool, app, nativeState, state string) bool {
	return FxNativeObserved(profile, reported, app, nativeState) && (state == "idle" || state == "done")
}
