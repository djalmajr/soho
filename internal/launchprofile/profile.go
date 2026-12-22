// Package launchprofile is the neutral, standard-library-only home of the
// shared native launch policy: the launch profile type and the native
// primary profile constant, the value-free refusal errors, the native
// OpenCode model grammar and inline configuration parsing with canonical
// rendering, the explicit configuration-directory behavior, the native
// status policy, the complete native launch profile validator, and the
// primary observation and readiness predicates on primitive inputs. It
// imports only the standard library, so no soho package — kinds, core,
// backend, hcbackend or transport among them — can form a dependency cycle
// through it.
package launchprofile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Profile is the shared launch resolution for one kind, model, effort and
// transport combination: the profile name a backend may admit, the model
// CLI args the caller passes, the extra native args the profile adds, and
// the explicit per-child environment overrides the backend merges into the
// child. Every non-native combination resolves to an empty Name, no
// ExtraArgs and no EnvOverrides, while ModelArgs carries exactly the
// existing KindModelArgs output, so zero-value callers and all current
// KindModelArgs consumers keep their exact behavior.
type Profile struct {
	Name         string
	ModelArgs    []string
	ExtraArgs    []string
	EnvOverrides map[string]string
}

// OpenCodePrimaryProfile is the launch profile of the native hc+opencode
// combination: the shared resolver's profile name for it, the only profile
// the shared native status policy admits for the kind, the label the hc
// backend's start request carries and the record field its readiness
// qualification requires.
const OpenCodePrimaryProfile = "opencode-primary-v2"

// OpenCodeCLIConfigEnv is the environment variable through which opencode
// 2.x carries a per-process CLI configuration document: opencode parses the
// value as JSON, validates it against the cli.json schema and deep-merges it
// over the user's cli.json, the environment value winning at the leaf. It
// never replaces the file and never writes anything to disk.
const OpenCodeCLIConfigEnv = "OPENCODE_CLI_CONFIG_CONTENT"

// OpenCodeTabsOffCLIConfig is the canonical OpenCodeCLIConfigEnv value that
// turns the TUI session tabs off: opencode resolves tabs mode "off"
// unconditionally, whatever the terminal environment, so a worker launched
// with it never creates the tabs a TUI would reopen. The fixed rendering is
// merged over the user's cli.json, keeping every other field.
const OpenCodeTabsOffCLIConfig = `{"tabs":{"mode":"off"}}`

// OMPNativeManagedProfile is the only launch profile under which native Core
// may start a managed OMP worker. It is an inert label plus an exact,
// validated argv shape: no new user setting, no argument pass-through and no
// broad OMP kind capability. An ordinary (empty-profile) OMP start stays
// unsupported.
const OMPNativeManagedProfile = "omp-native-managed-v1"

// CrushNativeProfile is the only launch profile under which native Core may
// start an interactive crush worker. crush 0.104.0 reports the 7501 status
// itself (observed app=crush), so the profile carries no model or effort
// flag: the interactive TUI takes none (those are `crush run` syntax). The
// profile is an inert label plus a validated argv and environment shape:
// at most one approval flag (-y or -yy) and, for an isolated mcp=none
// launch, exactly one private --data-dir pair mirrored by the two
// CRUSH_GLOBAL_* environment overrides. Model and effort pinning rides the
// config file inside the redirected layer, never argv, never the error
// channel.
const CrushNativeProfile = "crush-native-v1"

// The value-free refusal errors the resolver returns. They never carry the
// caller's model or inline configuration text, so a bad reference or config
// cannot be echoed back through the error channel.
var (
	ErrInvalidModelRef      = errors.New("launch profile: model reference is malformed")
	ErrInvalidInlineCfg     = errors.New("launch profile: inline configuration is not a single non-null JSON object")
	ErrInvalidAgentsBuild   = errors.New("launch profile: agents or agents.build is not a JSON object")
	ErrInvalidConfigDir     = errors.New("launch profile: configuration directory is malformed")
	ErrInvalidBuildRules    = errors.New("launch profile: agents.build.permissions is not a JSON array")
	ErrInvalidNativeProfile = errors.New("native launch profile is invalid")
)

// ResolveOpenCode builds the native hc+opencode launch profile for one
// explicit model reference and inline configuration, with the optional
// explicit configuration directory: the --standalone extra arg, no
// generated model CLI arg, and exactly two per-child environment overrides
// (OPENCODE_DISABLE_AUTOUPDATE=1 and OPENCODE_CONFIG_CONTENT carrying the
// merged configuration that pins the exact requested provider/model at
// root model, default_agent and agents.build.model and denies the question
// tool at the end of agents.build.permissions), plus
// OPENCODE_CONFIG_DIR set to the caller's explicit configuration directory
// when it is nonempty. Malformed UTF-8 in the model or the inline
// configuration is refused with the fixed value-free errors before any
// grammar or JSON decoding, because encoding/json would silently rewrite
// the invalid bytes as U+FFFD and change the explicit input; valid Unicode
// and a literal U+FFFD character are valid UTF-8 and are preserved. A
// configuration directory that holds a NUL or invalid UTF-8 is refused
// with the fixed value-free error, and a malformed model or configuration
// refusal happens before the directory is examined; an empty directory
// adds nothing, so the profile keeps exactly the two overrides and no
// default is invented.
//
// The function is pure: it reads no files, process environment, config,
// auth or provider endpoints, and it mutates no caller input.
func ResolveOpenCode(model, inlineConfig, configDir string) (Profile, error) {
	// Refuse malformed UTF-8 in the explicit inputs before any grammar
	// check or JSON decoding: encoding/json would silently rewrite the
	// invalid bytes as U+FFFD and change the requested model or the
	// caller's configuration. Valid Unicode and a literal U+FFFD
	// character are valid UTF-8 and are preserved exactly.
	if !utf8.ValidString(model) {
		return Profile{}, ErrInvalidModelRef
	}
	if err := validateModelRef(model); err != nil {
		return Profile{}, err
	}
	if !utf8.ValidString(inlineConfig) {
		return Profile{}, ErrInvalidInlineCfg
	}
	config, err := buildOpencodeConfig(model, inlineConfig)
	if err != nil {
		return Profile{}, err
	}
	profile := Profile{
		Name:      OpenCodePrimaryProfile,
		ExtraArgs: []string{"--standalone"},
		EnvOverrides: map[string]string{
			"OPENCODE_DISABLE_AUTOUPDATE": "1",
			"OPENCODE_CONFIG_CONTENT":     string(config),
		},
	}
	if !utf8.ValidString(configDir) || strings.ContainsRune(configDir, '\x00') {
		return Profile{}, ErrInvalidConfigDir
	}
	if configDir != "" {
		profile.EnvOverrides["OPENCODE_CONFIG_DIR"] = configDir
	}
	return profile, nil
}

// validateModelRef accepts the explicit provider/model reference the native
// profile requires, with the same grammar as the retained config/model
// Short schema: the provider is split from the remaining model at the
// first slash only; the provider and the model id must be nonempty; an
// optional single nonempty #variant may follow; and any control character
// is refused. Slashes inside the model remainder (repeated or trailing)
// are preserved; a second # or a # inside the provider is refused.
func validateModelRef(model string) error {
	provider, rest, ok := strings.Cut(model, "/")
	if !ok || provider == "" || strings.ContainsRune(provider, '#') {
		return ErrInvalidModelRef
	}
	modelID, variant, hasVariant := strings.Cut(rest, "#")
	if modelID == "" || (hasVariant && (variant == "" || strings.ContainsRune(variant, '#'))) {
		return ErrInvalidModelRef
	}
	for _, r := range model {
		if unicode.IsControl(r) {
			return ErrInvalidModelRef
		}
	}
	return nil
}

// buildOpencodeConfig renders the OPENCODE_CONFIG_CONTENT value: the caller's
// inline configuration (an empty string is the empty object) merged with the
// exact requested model at root model, default_agent and
// agents.build.model, with the question tool denied by the last rule of
// agents.build.permissions. Every unrelated root, agents and build field —
// including compaction, plugins, other agents and existing build settings —
// survives in value; numbers stay json.Number literals so unknown data is never collapsed
// through a float round-trip. A non-object or trailing inline value, or a
// non-object agents or agents.build, or a non-array
// agents.build.permissions, is refused with a value-free error rather than
// erased.
func buildOpencodeConfig(model, inlineConfig string) ([]byte, error) {
	root, err := decodeInlineConfig(inlineConfig)
	if err != nil {
		return nil, err
	}
	root["model"] = model
	root["default_agent"] = "build"
	build, err := agentsBuildObject(root)
	if err != nil {
		return nil, err
	}
	build["model"] = model
	if err := denyQuestionTool(build); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return nil, ErrInvalidInlineCfg
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// decodeInlineConfig decodes the caller's inline configuration as exactly one
// non-null JSON object with no trailing value, using UseNumber so unknown
// numbers keep their exact literal. An empty input is the empty object; any
// other absent or non-object value is refused.
func decodeInlineConfig(inlineConfig string) (map[string]any, error) {
	if inlineConfig == "" {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(inlineConfig))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, ErrInvalidInlineCfg
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, ErrInvalidInlineCfg
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, ErrInvalidInlineCfg
	}
	return obj, nil
}

// agentsBuildObject returns the root's agents.build object, creating the
// agents or build object when absent and refusing a non-object agents or
// build rather than erasing the caller's data.
func agentsBuildObject(root map[string]any) (map[string]any, error) {
	agentsValue, hasAgents := root["agents"]
	var agents map[string]any
	if hasAgents {
		obj, ok := agentsValue.(map[string]any)
		if !ok {
			return nil, ErrInvalidAgentsBuild
		}
		agents = obj
	} else {
		agents = map[string]any{}
		root["agents"] = agents
	}
	buildValue, hasBuild := agents["build"]
	var build map[string]any
	if hasBuild {
		obj, ok := buildValue.(map[string]any)
		if !ok {
			return nil, ErrInvalidAgentsBuild
		}
		build = obj
	} else {
		build = map[string]any{}
	}
	agents["build"] = build
	return build, nil
}

// denyQuestionTool makes the deny of opencode's question tool the last rule
// of the build agent: nobody watches a worker's terminal, so a question would
// wait until a person looks. opencode applies the last matching rule, so the
// rule stands after every rule of the caller, one that allows the tool
// included, and each of those stays in order. A list that already ends in
// exactly this rule is left alone, so a second resolution of the rendered
// document renders the same bytes. A value that is not an array, null
// included, is refused rather than replaced.
func denyQuestionTool(build map[string]any) error {
	rules := []any{}
	if value, present := build["permissions"]; present {
		list, ok := value.([]any)
		if !ok {
			return ErrInvalidBuildRules
		}
		rules = list
	}
	deny := map[string]any{"action": "question", "resource": "*", "effect": "deny"}
	if len(rules) > 0 && reflect.DeepEqual(rules[len(rules)-1], any(deny)) {
		return nil
	}
	build["permissions"] = append(rules, deny)
	return nil
}

// NativeStatusSupported reports whether a launch profile is supported for
// native status under transport=hc: the five kinds whose executable
// reports the 7501 status the hc backend observes carry the empty
// (pass-through) profile, opencode carries exactly the primary profile,
// omp carries only the explicit managed profile, fx carries only the fx
// native profile, and crush carries only the explicit crush native profile
// (its executable was observed reporting app=crush on the pinned build, and
// the profile pins the launch policy that the empty profile cannot carry).
// Every other combination, including an ordinary empty-profile omp or crush,
// is unsupported.
func NativeStatusSupported(kind, profile string) bool {
	switch kind {
	case "claude", "codex", "pi", "grok", "agy":
		return profile == ""
	case "opencode":
		return profile == OpenCodePrimaryProfile
	case "omp":
		return profile == OMPNativeManagedProfile
	case "fx":
		return profile == FxNativeProfile
	case "crush":
		return profile == CrushNativeProfile
	default:
		return false
	}
}

// managedOMPModelRef is the exact provider/model grammar the spawn already
// requires of a managed OMP request. Keeping the same grammar here means the
// backend's profile validator cannot admit a model the spawn would refuse.
var managedOMPModelRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._:/@+-]*$`)

// ResolveOMPNativeManaged returns the inert managed OMP profile for one
// explicit model reference. It carries no environment override and no extra
// argv beyond the exact model pair; approval and effort stay as the spawn's
// existing explicit flags. It reads nothing and mutates nothing.
func ResolveOMPNativeManaged(model string) (Profile, error) {
	if !managedOMPModelRef.MatchString(model) {
		return Profile{}, ErrInvalidNativeProfile
	}
	return Profile{Name: OMPNativeManagedProfile, ModelArgs: []string{"--model", model}}, nil
}

// ValidateNativeLaunchProfile refuses a launch profile the native hc
// backend would not have generated. An unsupported kind/profile
// combination refuses outright, and the five empty-profile kinds pass
// through unchanged. The opencode primary profile additionally admits
// only the exact native argv and the exact canonical resolver
// environment: exactly one --standalone and at most one --auto, in
// either order, and no other token; OPENCODE_DISABLE_AUTOUPDATE=1 and
// the generated OPENCODE_CONFIG_CONTENT, plus the optional explicit
// nonempty OPENCODE_CONFIG_DIR, and no other override. The generated
// configuration must decode, with the resolver's UseNumber helper, to
// the resolver's own pinned shape for an explicit valid provider/model:
// the model at root model, default_agent build, agents.build.model
// equal to the root model, hidden or disabled only bool false and mode
// only primary or all, and a canonical re-resolution of the decoded
// model, configuration and optional directory must return exactly the
// candidate environment map. Every refusal is the one fixed value-free
// error, so no argument, configuration or directory text reaches the
// error channel. The managed OMP profile admits only the exact spawn-generated
// argv — one approval mode, one exact model pair, one effort pair, the verified
// managed policy pair and at most one appended private observer pair — with no
// per-child environment override. The fx native profile admits only the pinned
// interactive flag grammar of the pinned fx build — recognized flags, separate
// values, no positional token, no resume flag, at most one permission mode —
// with either no environment override or exactly the one private FX_HOME
// directory. The crush native profile admits only the spawn-generated
// interactive argv — at most one of -y or -yy, and exactly one --data-dir pair
// whose absolute path is mirrored by the two absolute CRUSH_GLOBAL_* overrides
// (or no pair and no override at all) — so a one-shot model or effort flag can
// never reach the interactive TUI.
func ValidateNativeLaunchProfile(kind, profile string, args []string, overrides map[string]string) error {
	if !NativeStatusSupported(kind, profile) {
		return ErrInvalidNativeProfile
	}
	if kind == "omp" {
		if len(overrides) != 0 {
			return ErrInvalidNativeProfile
		}
		return validateManagedOMPArgs(args)
	}
	if kind == "fx" {
		if err := validateFxArgs(args); err != nil {
			return err
		}
		return validateFxOverrides(overrides)
	}
	if kind == "crush" {
		return validateCrushNativeLaunch(args, overrides)
	}
	if kind != "opencode" {
		return nil
	}
	standalone, auto := 0, 0
	for _, arg := range args {
		switch arg {
		case "--standalone":
			standalone++
		case "--auto":
			auto++
		default:
			return ErrInvalidNativeProfile
		}
	}
	if standalone != 1 || auto > 1 {
		return ErrInvalidNativeProfile
	}
	if overrides["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
		return ErrInvalidNativeProfile
	}
	config, hasConfig := overrides["OPENCODE_CONFIG_CONTENT"]
	if !hasConfig || !utf8.ValidString(config) {
		return ErrInvalidNativeProfile
	}
	configDir, hasConfigDir := overrides["OPENCODE_CONFIG_DIR"]
	if hasConfigDir && configDir == "" {
		return ErrInvalidNativeProfile
	}
	for key := range overrides {
		switch key {
		case "OPENCODE_DISABLE_AUTOUPDATE", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_DIR":
		default:
			return ErrInvalidNativeProfile
		}
	}
	root, err := decodeInlineConfig(config)
	if err != nil {
		return ErrInvalidNativeProfile
	}
	model, isModel := root["model"].(string)
	if !isModel || validateModelRef(model) != nil {
		return ErrInvalidNativeProfile
	}
	if root["default_agent"] != "build" {
		return ErrInvalidNativeProfile
	}
	agents, isAgents := root["agents"].(map[string]any)
	if !isAgents {
		return ErrInvalidNativeProfile
	}
	build, isBuild := agents["build"].(map[string]any)
	if !isBuild || build["model"] != model {
		return ErrInvalidNativeProfile
	}
	for _, key := range []string{"hidden", "disabled"} {
		if value, present := build[key]; present {
			if flag, isBool := value.(bool); !isBool || flag {
				return ErrInvalidNativeProfile
			}
		}
	}
	if value, present := build["mode"]; present {
		mode, isMode := value.(string)
		if !isMode || (mode != "primary" && mode != "all") {
			return ErrInvalidNativeProfile
		}
	}
	resolved, err := ResolveOpenCode(model, config, configDir)
	if err != nil {
		return ErrInvalidNativeProfile
	}
	if len(resolved.EnvOverrides) != len(overrides) {
		return ErrInvalidNativeProfile
	}
	for key, want := range overrides {
		if resolved.EnvOverrides[key] != want {
			return ErrInvalidNativeProfile
		}
	}
	return nil
}

// validateCrushNativeLaunch admits only the interactive crush argv the spawn
// builds: at most one approval flag (exactly -y or -yy, never both, never a
// repeat), and at most one --data-dir pair with a nonempty absolute path.
// The environment may carry no keys other than CRUSH_GLOBAL_CONFIG and
// CRUSH_GLOBAL_DATA; both must be present together, both must be nonempty
// absolute paths, and they are present exactly when the --data-dir pair is
// (the mcp=none isolation pins all three workspace/user layers together;
// mcp=inherit carries neither). Every refusal is the one fixed value-free
// error, so no path or configuration text reaches the error channel.
func validateCrushNativeLaunch(args []string, overrides map[string]string) error {
	approval, dataDir := 0, ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-y", "-yy":
			approval++
		case "--data-dir":
			if dataDir != "" || approval > 1 || i+1 >= len(args) {
				return ErrInvalidNativeProfile
			}
			path := args[i+1]
			if path == "" || !filepath.IsAbs(path) {
				return ErrInvalidNativeProfile
			}
			dataDir = path
			i++
		default:
			return ErrInvalidNativeProfile
		}
	}
	if approval > 1 {
		return ErrInvalidNativeProfile
	}
	globalConfig, hasConfig := overrides["CRUSH_GLOBAL_CONFIG"]
	globalData, hasData := overrides["CRUSH_GLOBAL_DATA"]
	for key := range overrides {
		if key != "CRUSH_GLOBAL_CONFIG" && key != "CRUSH_GLOBAL_DATA" {
			return ErrInvalidNativeProfile
		}
	}
	if hasConfig != hasData {
		return ErrInvalidNativeProfile
	}
	if (dataDir != "") != hasConfig {
		return ErrInvalidNativeProfile
	}
	if hasConfig && (!filepath.IsAbs(globalConfig) || !filepath.IsAbs(globalData)) {
		return ErrInvalidNativeProfile
	}
	return nil
}

// CrushNativeObserved reports whether one terminal observation is exactly
// the one the crush native profile makes: the exact profile label on the
// record's launch profile label, the record's own reported flag true, the
// reporter application crush (the app the pinned build self-reports; a
// foreign app identity never qualifies) and the native lifecycle live.
func CrushNativeObserved(profile string, reported bool, app, nativeState string) bool {
	return profile == CrushNativeProfile &&
		reported &&
		app == "crush" &&
		nativeState == "live"
}

// CrushNativeReady reports whether the observed crush terminal is ready:
// its reported agent activity is idle or done.
func CrushNativeReady(profile string, reported bool, app, nativeState, state string) bool {
	if !CrushNativeObserved(profile, reported, app, nativeState) {
		return false
	}
	return state == "idle" || state == "done"
}

// validateManagedOMPArgs accepts only the exact managed OMP argv the spawn
// builds. The extension tail carries ordered, versioned assets from the
// same generation. An observer-only launch remains valid for older workers.
func validateManagedOMPArgs(args []string) error {
	n := len(args)
	if n < 6 || n > 14 {
		return ErrInvalidNativeProfile
	}
	if args[0] != "--approval-mode" {
		return ErrInvalidNativeProfile
	}
	switch args[1] {
	case "always-ask", "write", "yolo":
	default:
		return ErrInvalidNativeProfile
	}
	if args[2] != "--model" || !managedOMPModelRef.MatchString(args[3]) {
		return ErrInvalidNativeProfile
	}
	if args[4] != "--thinking" {
		return ErrInvalidNativeProfile
	}
	switch args[5] {
	case "low", "medium", "high", "xhigh", "max":
	default:
		return ErrInvalidNativeProfile
	}
	// Spawn validates the base args before attaching the managed assets.
	next := 6
	if n >= 8 && args[6] == "--config" {
		if !managedOMPPolicyPath(args[7]) {
			return ErrInvalidNativeProfile
		}
		next = 8
	}
	if n == next {
		return nil
	}
	extensions, ok := ParseOMPNativeExtensions(args[next:])
	if !ok || (extensions.Shutdown != "" && next == 6) {
		return ErrInvalidNativeProfile
	}
	return nil
}

// managedOMPPolicyPath checks the absolute versioned asset path. Spawn
// verifies the selected file's bytes before opening a terminal.
func managedOMPPolicyPath(path string) bool {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\t\r\n") || len(path) > 4096 {
		return false
	}
	switch filepath.Base(path) {
	case "omp-managed-v3.yml", "omp-managed-read-only-v1.yml":
		return true
	default:
		return false
	}
}

// OMPNativeExtensions holds the private paths from one ordered native launch.
// The observer is required. Shutdown and decisions were introduced in order.
type OMPNativeExtensions struct {
	Observer  string
	Shutdown  string
	Decisions string
}

// ParseOMPNativeExtensions validates the tail of paired extension arguments.
// Callers that have a launch binding also compare Observer to its exact path.
func ParseOMPNativeExtensions(args []string) (OMPNativeExtensions, bool) {
	if len(args) != 2 && len(args) != 4 && len(args) != 6 {
		return OMPNativeExtensions{}, false
	}
	dir := filepath.Dir(args[1])
	names := [...]string{"observer-v1.ts", "omp-shutdown-v1.ts", "omp-decision-observer-v1.ts"}
	var paths [len(names)]string
	for i, name := range names[:len(args)/2] {
		path := args[2*i+1]
		if args[2*i] != "-e" || !filepath.IsAbs(path) || len(path) > 4096 ||
			strings.ContainsAny(path, "\x00\t\r\n") || path != filepath.Join(dir, name) {
			return OMPNativeExtensions{}, false
		}
		paths[i] = path
	}
	return OMPNativeExtensions{Observer: paths[0], Shutdown: paths[1], Decisions: paths[2]}, true
}

// OMPNativeManagedObserved reports whether one terminal observation is the
// managed native OMP launch: the exact profile label, the record's own
// reported flag, the reporter application omp, the raw native lifecycle live
// and a positive authoritative Core PID. A foreign app, an unreported or
// finished record, or a zero PID proves nothing.
func OMPNativeManagedObserved(profile string, reported bool, app, nativeState string, pid int64) bool {
	return profile == OMPNativeManagedProfile && reported && app == "omp" && nativeState == "live" && pid > 0
}

// OMPNativeManagedReady additionally requires the mapped agent activity to
// have settled (idle or done).
func OMPNativeManagedReady(profile string, reported bool, app, nativeState, state string, pid int64) bool {
	return OMPNativeManagedObserved(profile, reported, app, nativeState, pid) && (state == "idle" || state == "done")
}

// OpenCodePrimaryObserved reports whether one terminal observation is
// exactly the one the native hc+opencode primary profile makes: the
// exact primary profile as the launch profile label, the record's own
// reported flag true, the reporter application opencode, and the native
// lifecycle live.
//
// The inputs are the strict primitive fields a backend reads from the
// terminal record (the hc backend's Get populates its transport
// projection from them), so the policy stays on standard library types
// and needs no transport import.
func OpenCodePrimaryObserved(profile string, reported bool, app, nativeState string) bool {
	return profile == OpenCodePrimaryProfile &&
		reported &&
		app == "opencode" &&
		nativeState == "live"
}

// OpenCodePrimaryReady reports whether the observed primary terminal is
// ready: its reported agent activity is idle or done.
func OpenCodePrimaryReady(profile string, reported bool, app, nativeState, state string) bool {
	if !OpenCodePrimaryObserved(profile, reported, app, nativeState) {
		return false
	}
	return state == "idle" || state == "done"
}
