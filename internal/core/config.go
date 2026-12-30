package core

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
)

var writeConfigAtomic = platform.AtomicWrite

type ConfigEntry struct {
	Value    string
	Source   string
	Original string
}

// ConfigLayer is one config layer read as a unit by LoadConfig: the source
// label plus every entry the file contributed, keyed by normalized key. A
// reader of the layers (for example the worker_messages policy) resolves a
// named entry as a whole from the highest layer that names it.
type ConfigLayer struct {
	Source       string
	File         string
	ReadError    error
	Entries      map[string]ConfigEntry
	OriginalKeys []string
}

// Config records the normalized key values and preserves first insertion order.
type Config struct {
	Entries map[string]ConfigEntry
	Order   []string
	Sources []string
	Layers  []ConfigLayer
	// User is the explicit user configuration selection the config was
	// loaded with (LoadConfigFor); zero for LoadConfig.
	User UserSelection
}

// ConfigLayerPath names one file LoadConfig reads, with its source label.
type ConfigLayerPath struct {
	Source string // defaults | user | project | session
	File   string
}

// ConfigLayerPaths returns only the paths captured during loading. A fresh
// config has no paths; resolving a session requires the loaded base layers.
func ConfigLayerPaths(ctx *Config, env platform.Env, cwd string) []ConfigLayerPath {
	if ctx == nil {
		return nil
	}
	paths := make([]ConfigLayerPath, 0, len(ctx.Layers))
	for _, layer := range ctx.Layers {
		paths = append(paths, ConfigLayerPath{Source: layer.Source, File: layer.File})
	}
	return paths
}

func baseConfigLayerPaths(env platform.Env, cwd string, sel UserSelection) []ConfigLayerPath {
	paths := []ConfigLayerPath{
		{Source: "defaults", File: filepath.Join(platform.SkillDir(env), "config.defaults")},
		{Source: "user", File: EffectiveUserConfigFile(platform.Current(), env, sel)},
	}
	if file := ProjectConfigFileUsed(env, cwd); file != "" {
		paths = append(paths, ConfigLayerPath{Source: "project", File: file})
	}
	return paths
}

var ConfigScalarKeys = []string{
	"orchestrator_name", "layout", "regrid", "max_workers", "split_max_panes",
	"split_min_pane", "pane_columns", "pane_overflow", "pane_column_rows", "herd_label", "herd_label_max", "reuse_workers",
	"multi_role", "panes", "lanes", "pane_mode", "flex_extra", "flex_roles",
	"worker_context", "brief_lint", "brief_lint_aliases", "brief_lint_placeholders", "brief_max_owned", "brief_max_owned_dirs", "slice_max_minutes", "approvals",
	"auto_approve", "max_auto_approvals", "max_effort",
	"settled_grace", "report_working_max", "idle_alert_minutes", "e2e_port_base", "trust_cwd", "spawn_timeout", "dispatch_timeout", "compact_timeout", "dispatch_wake", "stop_hook", "wake_checkpoint_minutes", "provider_retries",
	"provider_retry_delay", "provider_capacity_texts", "provider_error_texts",
	"prompt_check_seconds", "prompt_settle_seconds", "stuck_warn_minutes", "context_warn_percent", "context_fresh_percent", "state_dir",
	"report_language", "notify", "feedback", "feedback_repo", "feedback_dir", "feedback_to", "feedback_command",
	"setup_target", "inbound", "caller_check", "worker_messages", "metrics",
	"pressure_disk_free_percent", "pressure_disk_free_min_gb", "pressure_swap_percent",
	"pressure_refuse_disk_free_percent", "pressure_refuse_disk_free_min_gb", "pressure_refuse_swap_percent",
	"footprint_warn_gb", "login_shell", "copies_dir", "model_cap", "tmp_max_size_mb",
	"verify", "verify_timeout_seconds", "verify_once",
}

// jobMachineKeys are known to ConfigKeyOk. They stay out of ConfigScalarKeys
// so `soho config` keeps the row order pinned by the frozen parity oracle.
var jobMachineKeys = []string{
	"machine_label", "job_orgs", "job_repos_root", "job_timeout",
	"job_blocked_timeout", "job_finishing_timeout", "job_auto_cleanup",
	"job_human_input_minutes", "job_wake_cmd",
}

// startupDialogKeys are the keys of the startup dialogs soho answers
// (DJA-434: hooks_review). Like jobMachineKeys they stay out of
// ConfigScalarKeys, so `soho config` keeps the row order pinned by the
// frozen parity oracle; config set and config get accept them.
var startupDialogKeys = []string{"hooks_review"}

// transportKeys selects soho's worker transport (DJA-603 stage 2a): herdr,
// the default, or hc, the herdr-core CLI. Like startupDialogKeys it stays
// out of ConfigScalarKeys, so `soho config` keeps the row order pinned by
// the frozen parity oracle; config set and config get accept it.
var transportKeys = []string{"transport"}

// Inventory keys stay outside the frozen configuration listing order.
var inventoryKeys = []string{"inventory", "inventory_name"}

// Fallback assistant keys stay outside the frozen configuration listing order.
var fallbackKeys = []string{"fallback_edit", "fallback_review"}

// queueMachineKeys are the SOH-511 queue machine keys: like jobMachineKeys
// they are read only from the user configuration file and stay out of
// ConfigScalarKeys, so `soho config` keeps the frozen listing order.
var queueMachineKeys = []string{"queue_dir", "queue_slots", "queue_aging_minutes", "queue_max_hold_minutes", "queue_max_load_per_core", "queue_min_memory_percent", "queue_pressure_wait_minutes", "queue_nice", "queue_reserve_percent", "queue_start_gap_seconds"}

// nudgeKeys are the SOH-588 stalled-worker nudge keys. Like startupDialogKeys
// they stay out of ConfigScalarKeys, so `soho config` keeps the row order
// pinned by the frozen parity oracle; config set and config get accept them.
var nudgeKeys = []string{"nudge_max", "nudge_idle_seconds"}

// loopKeys is the SOH-683 loop-detection key. Like nudgeKeys it stays out of
// ConfigScalarKeys, so `soho config` keeps the row order pinned by the frozen
// parity oracle; config set and config get accept it.
var loopKeys = []string{"loop_detect_minutes"}

// copyWarnKeys is the SOH-994 size over which a settled `wait` names a copy
// of the worker. Like loopKeys it stays out of ConfigScalarKeys, so `soho
// config` keeps the frozen listing order; config set and config get accept it.
var copyWarnKeys = []string{"copy_warn_mb"}

// CopyWarnDefaultMB is the default of copy_warn_mb.
const CopyWarnDefaultMB = 5120

// CopyWarnMB parses copy_warn_mb: a whole number of MB (1 MB = 1024^2
// bytes) that fits in bytes; 0 is off.
func CopyWarnMB(raw string) (int64, bool) {
	if !decimalRE.MatchString(raw) {
		return 0, false
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value <= math.MaxInt64>>20
}

// hooksOffKeys is the SOH-633 worker.hooks_off key: the global checklist /
// feedback hooks a worker inherits turned off. Like loopKeys it stays out of
// ConfigScalarKeys, so `soho config` keeps the frozen listing order; config
// set and config get accept it, and role.<role>.hooks_off selects the
// per-role value through dottedKeyRE.
var hooksOffKeys = []string{"worker.hooks_off"}

// pathPrependKeys is the SOH-781 worker.path_prepend key: a colon-separated
// list of absolute directories the native Core backend prepends to the
// worker's PATH at exec. Like hooksOffKeys it stays out of ConfigScalarKeys,
// so `soho config` keeps the frozen listing order; config set and config get
// accept it.
var pathPrependKeys = []string{"worker.path_prepend"}

// workerEnvKeyRE is the SOH-860 worker.env.<NAME> key family: environment
// entries a native Core worker gets in its own environment at exec, without
// --env-from or --fresh. Like pathPrependKeys the family stays out of
// ConfigScalarKeys, so `soho config` keeps the frozen listing order; config
// set and config get accept the dotted spelling. NAME is the portable
// environment identifier grammar, case kept (NormalizeKey keeps case and
// turns "." into "_"); WorkerEnvNameRefusal carries the reserved-name rule.
var workerEnvKeyRE = regexp.MustCompile(`^worker\.env\.[A-Z_][A-Z0-9_]*$`)

// workerEnvNameRE is the NAME grammar of worker.env.<NAME>: an uppercase
// environment identifier. A name failing it is not a member of the family.
var workerEnvNameRE = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// workerEnvReservedSuffixes are the credential suffixes the family refuses:
// a name ending in one of them never travels through worker.env.
var workerEnvReservedSuffixes = []string{"_KEY", "_TOKEN", "_SECRET", "_PASSWORD"}

// spawnRetryKeys is the SOH-571 spawn retry key. Like loopKeys it stays out
// of ConfigScalarKeys, so `soho config` keeps the frozen listing order;
// config set and config get accept it.
var spawnRetryKeys = []string{"spawn_retries"}

// piReadyKeys is the SOH-779 pi readiness deadline key. Like spawnRetryKeys
// it stays out of ConfigScalarKeys, so `soho config` keeps the frozen
// listing order; config set and config get accept it.
var piReadyKeys = []string{"pi_ready_timeout_ms"}

// PiReadyTimeoutDefault and PiReadyTimeoutMax bound pi_ready_timeout_ms
// (SOH-779): a fresh hc pi spawn proves readiness by waiting at most
// PiReadyTimeoutDefault milliseconds for the pi footer with the model; 0
// turns the proof off and PiReadyTimeoutMax is the cap.
const (
	PiReadyTimeoutDefault = 30000
	PiReadyTimeoutMax     = 600000
)

// SpawnRetriesDefault and SpawnRetriesMax bound spawn_retries (SOH-571): the
// default retries a spawn whose worker-exit dies before its launch receipt
// twice; 0 turns the retry off and SpawnRetriesMax is the cap.
const (
	SpawnRetriesDefault = 2
	SpawnRetriesMax     = 3
)

// testLayersCIKeys is the SOH-734 test_layers.ci key: the comma-separated
// list of layers the project proves only in CI. Like loopKeys it stays out of
// ConfigScalarKeys, so `soho config` keeps the frozen listing order; config
// set and config get accept it, spelled with its dot.
var testLayersCIKeys = []string{"test_layers.ci"}

// onceKeys are the `soho once` keys: once_max_age_days (the record age
// limit, read from the user file only), once.env and once.files (the
// project declarations that join the content key, read from the project
// file only). Like loopKeys they stay out of ConfigScalarKeys, so `soho
// config` keeps the frozen listing order; config set and config get
// accept them.
var onceKeys = []string{"once_max_age_days", "once.env", "once.files"}

// gateKeys are the SOH-604/SOH-540 gate keys: gate.preflight (the commands
// `soho gate` runs before the long suite) and gate.queue (whether the
// gate's main command takes the host-wide queue slot). Like testLayersCIKeys
// they stay out of ConfigScalarKeys, so `soho config` keeps the frozen
// listing order; config set and config get accept them, spelled with dots.
var gateKeys = []string{"gate.preflight", "gate.queue"}

// queueHeavyKeys is the queue.heavy key: the comma-separated command
// prefixes the brief lint and the prompt treat as heavy. Like gateKeys it
// is project-only and stays out of ConfigScalarKeys.
var queueHeavyKeys = []string{"queue.heavy"}

var testLayerNameRE = regexp.MustCompile(`^[a-z0-9_-]+$`)
var onceEnvNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// KnownKinds mirrors kinds.KnownKinds as the active worker catalog; the
// retired Cursor and Gemini CLI entries left both lists in 0.5.0, and
// agentexec.RetiredKind is the single rule that refuses them on config
// values and selector keys.
var KnownKinds = []string{"claude", "codex", "grok", "agy", "pi", "opencode", "omp", "fx", "crush"}
var EffortLadder = []string{"low", "medium", "high", "xhigh", "max"}

var dottedKeyRE = regexp.MustCompile(`^(?:role\.[a-z][a-z0-9_-]*\.(?:kind|model|effort|approvals|mcp|args|config_dir|hooks_off|wake_checkpoint_minutes)|lane\.[a-z][a-z0-9_-]*\.(?:roles|kind|model|models|effort|approvals|panes|args|mcp|config_dir)|model\.[a-z][a-z0-9_.-]+|effort\.[a-z][a-z0-9_-]+|context_window\.[a-z][a-z0-9_-]+|background_patterns\.[a-z][a-z0-9_-]+|args\.[a-z][a-z0-9_-]+|worker_messages\.rules\.[a-z][a-z0-9_]*\.(?:from|to|types|scope|enabled))$`)
var decimalRE = regexp.MustCompile(`^[0-9]+$`)
var positiveDecimalRE = regexp.MustCompile(`^[1-9][0-9]*$`)

// TmpMaxSizeCapMB is the ceiling of tmp_max_size_mb: 1 TB in megabytes. A
// larger value is invalid — the readers warn and use the default, like any
// other invalid value — and the ceiling keeps the MB-to-bytes conversions of
// those readers from overflowing a signed integer.
const TmpMaxSizeCapMB = 1_048_576

func NormalizeKey(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if isJSWhitespace(r) {
			continue
		}
		if r == '.' || r == '-' {
			b.WriteByte('_')
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isJSWhitespace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ' || unicode.Is(unicode.Zs, r) || r == '\u2028' || r == '\u2029' || r == '\ufeff'
}

func LoadConfig(env platform.Env, cwd string) Config {
	return LoadConfigFor(env, cwd, UserSelection{})
}

// LoadConfigThrough loads only the layers at or below the named destination.
func LoadConfigThrough(env platform.Env, cwd, through string) Config {
	if through == "session" {
		return LoadConfig(env, cwd)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	ctx := Config{Entries: make(map[string]ConfigEntry)}
	for _, layer := range baseConfigLayerPaths(env, cwd, UserSelection{}) {
		if through == "user" && layer.Source == "project" {
			break
		}
		loadConfigFile(layer.File, layer.Source, &ctx)
	}
	return ctx
}

// LoadConfigFor is LoadConfig with an explicit user configuration
// selection: only the user layer's file comes from sel (UserConfigFiles);
// every other layer, and every git or herdr call the load makes, uses env
// unchanged.
func LoadConfigFor(env platform.Env, cwd string, sel UserSelection) Config {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	ctx := Config{Entries: make(map[string]ConfigEntry), Order: make([]string, 0), Sources: make([]string, 0, 4), User: sel}
	for _, layer := range baseConfigLayerPaths(env, cwd, sel) {
		loadConfigFile(layer.File, layer.Source, &ctx)
	}
	if problem := projectConfigProblem(env, cwd); problem != nil {
		// Legacy values still use their existing fallback. New policy reads
		// must see an invalid or inaccessible preferred layer rather than
		// silently inheriting permissions from a lower one.
		ctx.Layers = append(ctx.Layers, *problem)
	}
	// state_dir may be supplied by any of the three preceding layers.
	if file := SessionConfPath(&ctx, env, cwd); file != "" {
		loadConfigFile(file, "session", &ctx)
	}
	return ctx
}

func projectConfigProblem(env platform.Env, cwd string) *ConfigLayer {
	// The problem report names the one resolved project path
	// (ProjectConfigPath), the same file the layer reads and writes.
	file := ProjectConfigPath(env, cwd)
	info, err := os.Lstat(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(file)
	}
	if err == nil && info.Mode().IsRegular() {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("configuration path is not a regular file")
	}
	return &ConfigLayer{Source: "project", File: file, ReadError: err, Entries: map[string]ConfigEntry{}}
}

func loadConfigFile(file, label string, ctx *Config) {
	if absolute, err := filepath.Abs(file); err == nil {
		file = absolute
	}
	raw, err := platform.ReadTextFile(file)
	layer := make(map[string]ConfigEntry)
	record := ConfigLayer{Source: label, File: file, Entries: layer}
	if err != nil {
		if !os.IsNotExist(err) {
			record.ReadError = err
		}
		ctx.Layers = append(ctx.Layers, record)
		return
	}
	ctx.Sources = append(ctx.Sources, label)
	applyConfigText(raw, &record, ctx)
	ctx.Layers = append(ctx.Layers, record)
}

// applyConfigText parses one file's decoded text into ctx and the file's
// layer record, as loadConfigFile reads every layer.
func applyConfigText(raw string, record *ConfigLayer, ctx *Config) {
	layer := record.Entries
	for _, rawLine := range splitLines(raw) {
		if hash := strings.IndexByte(rawLine, '#'); hash >= 0 {
			rawLine = rawLine[:hash]
		}
		line := trimJSWhitespace(rawLine)
		if line == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		rawKey := trimJSWhitespace(line[:eq])
		record.OriginalKeys = append(record.OriginalKeys, rawKey)
		key := NormalizeKey(rawKey)
		value := trimJSWhitespace(line[eq+1:])
		if len(value) >= 2 && strings.HasPrefix(value, "\"") && strings.HasSuffix(value, "\"") {
			value = value[1 : len(value)-1]
		}
		if key == "" {
			continue
		}
		if _, exists := ctx.Entries[key]; !exists {
			ctx.Order = append(ctx.Order, key)
		}
		ctx.Entries[key] = ConfigEntry{Value: value, Source: record.Source, Original: rawKey}
		layer[key] = ctx.Entries[key]
	}
}

// ConfigPair is one key/value read from a config file: the normalized key,
// the raw spelling of the last occurrence (JS-whitespace trimmed, so a
// leading BOM does not survive), and the entry value.
type ConfigPair struct {
	Key      string
	Original string
	Value    string
}

// ConfigTextPairs parses bytes already read from one config file with the
// shared parser (DecodeText, then applyConfigText): one pair per key in
// first-occurrence order, the last occurrence of a key winning.
func ConfigTextPairs(data []byte) []ConfigPair {
	ctx := Config{Entries: make(map[string]ConfigEntry), Order: make([]string, 0), Sources: make([]string, 0)}
	record := ConfigLayer{Source: "file", Entries: make(map[string]ConfigEntry)}
	applyConfigText(platform.DecodeText(data), &record, &ctx)
	pairs := make([]ConfigPair, 0, len(ctx.Order))
	for _, key := range ctx.Order {
		entry := ctx.Entries[key]
		pairs = append(pairs, ConfigPair{Key: key, Original: entry.Original, Value: entry.Value})
	}
	return pairs
}

// ReadConfigFilePairs reads one file with the shared single-file config
// parser (loadConfigFile) and returns one pair per key in first-occurrence
// order; the last occurrence of a key wins. An absent file is an error
// matching os.IsNotExist; a read failure is the parser's ReadError.
func ReadConfigFilePairs(file string) ([]ConfigPair, error) {
	if _, err := os.Stat(file); err != nil {
		return nil, err
	}
	ctx := Config{Entries: make(map[string]ConfigEntry), Order: make([]string, 0), Sources: make([]string, 0)}
	loadConfigFile(file, "file", &ctx)
	layer := ctx.Layers[len(ctx.Layers)-1]
	if layer.ReadError != nil {
		return nil, layer.ReadError
	}
	pairs := make([]ConfigPair, 0, len(ctx.Order))
	for _, key := range ctx.Order {
		entry := ctx.Entries[key]
		pairs = append(pairs, ConfigPair{Key: key, Original: entry.Original, Value: entry.Value})
	}
	return pairs, nil
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	if strings.HasSuffix(text, "\n") {
		text = text[:len(text)-1]
	}
	return strings.Split(text, "\n")
}

func trimJSWhitespace(value string) string {
	return strings.TrimFunc(value, isJSWhitespace)
}

func configEnvName(key string) string { return "SOHO_" + strings.ToUpper(key) }

// LayoutCapacityOverride reports whether an environment key overrides layout or capacity configuration.
func LayoutCapacityOverride(name string) bool {
	name = strings.ToUpper(name)
	if strings.HasPrefix(name, configEnvName("lane_")) {
		return true
	}
	for _, key := range []string{"panes", "pane_mode", "max_workers", "flex_extra", "flex_roles", "split_max_panes"} {
		if name == configEnvName(key) {
			return true
		}
	}
	return false
}

func Cfg(ctx *Config, key, fallback string, env platform.Env) string {
	if value := env.Get(configEnvName(key)); value != "" {
		return value
	}
	if entry, ok := ctx.Entries[key]; ok && entry.Value != "" {
		return entry.Value
	}
	return fallback
}

// OpenCodeTUIProfile reads the explicit selector with the existing config
// precedence, defaulting absent or empty values to legacy. It is nil-safe
// and performs no file, runtime or process environment access or mutation.
func OpenCodeTUIProfile(ctx *Config, env platform.Env) (string, error) {
	if ctx == nil {
		ctx = &Config{}
	}
	return launchprofile.ResolveTUIProfile(Cfg(ctx, "opencode_tui_profile", "", env))
}

// HooksReviewModeOk reports whether a hooks_review value is one of the two
// the key accepts (trust, block).
func HooksReviewModeOk(value string) bool {
	return value == "trust" || value == "block"
}

// HooksOffValueOk reports whether a worker.hooks_off (or
// role.<role>.hooks_off) value is one the global hooks understand
// (SOH-633): checklist, feedback or all. Anything else is refused by
// config set and warned by doctor.
func HooksOffValueOk(value string) bool {
	return value == "checklist" || value == "feedback" || value == "all"
}

// WorkerHooksOff resolves the effective worker.hooks_off for a role
// (SOH-633): a valid role.<role>.hooks_off wins, then a valid
// worker.hooks_off. An absent or invalid value resolves to "" (no
// SOHO_HOOKS_OFF is passed); doctor warns about the invalid one.
// The loader stores keys normalized (NormalizeKey: "." and "-" become
// "_"), so the lookups use the stored spelling — the same
// role_<role>_<attr> shape the roles code builds — never the dotted
// spelling a user writes in the file.
func WorkerHooksOff(ctx *Config, role string, env platform.Env) string {
	if role != "" {
		key := "role_" + strings.ReplaceAll(role, "-", "_") + "_hooks_off"
		if value := Cfg(ctx, key, "", env); HooksOffValueOk(value) {
			return value
		}
	}
	if value := Cfg(ctx, "worker_hooks_off", "", env); HooksOffValueOk(value) {
		return value
	}
	return ""
}

// WorkerEnvNameFromKey extracts the NAME of a worker.env.<NAME> key from
// either spelling — the dotted form config set validates and the user
// writes, and the normalized stored form readers hold (NormalizeKey turns
// "." into "_") — and reports whether the key is in the family. It returns
// ("", false) for any other key.
func WorkerEnvNameFromKey(key string) (string, bool) {
	if name, ok := strings.CutPrefix(key, "worker.env."); ok {
		return name, true
	}
	if name, ok := strings.CutPrefix(key, "worker_env_"); ok {
		return name, true
	}
	return "", false
}

// WorkerEnvNameRefusal returns the fixed one-line reason NAME is not a
// worker.env.<NAME> key — the message names the key and never a value — or
// "" when the name is valid. The reason covers both the NAME grammar and
// the reserved names: the identity and routing names, the soho and herdr
// namespaces, and the credential suffixes. Credentials never travel through
// this key, which follows the --env-from help rule. config set and the
// spawn resolver print the same reason behind their own prefix.
func WorkerEnvNameRefusal(name string) string {
	if !workerEnvNameRE.MatchString(name) {
		return "worker.env." + name + " is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$"
	}
	switch name {
	case "PATH", "HOME", "SHELL", "USER", "TMPDIR":
		return "worker.env." + name + " is a reserved name"
	}
	if strings.HasPrefix(name, "SOHO_") || strings.HasPrefix(name, "HC_") || strings.HasPrefix(name, "HERDR_") {
		return "worker.env." + name + " is a reserved name"
	}
	for _, suffix := range workerEnvReservedSuffixes {
		if strings.HasSuffix(name, suffix) {
			return "worker.env." + name + " is a reserved name"
		}
	}
	return ""
}

// WorkerEnvNameOk reports whether NAME is valid as a worker.env.<NAME>
// key: the grammar and the reserved-name rule of WorkerEnvNameRefusal.
func WorkerEnvNameOk(name string) bool {
	return WorkerEnvNameRefusal(name) == ""
}

// workerEnvKeyPrefix is the family's only accepted raw spelling: a config
// file key must start with it. NormalizeKey folds "." and "-" into "_" and
// drops whitespace, so a key written with another separator (worker-env.FOO)
// or with the loader's own stored spelling (worker_env_FOO) still resolves
// into the family the readers enumerate — while no reader can address it by
// name — so the family refuses it instead of guessing (SOH-867).
const workerEnvKeyPrefix = "worker.env."

// WorkerEnvKeyRefusal returns the fixed one-line reason a raw config-file key
// is not a member of the worker.env family — the message names the key and
// never a value — or "" when the key carries the family's own spelling. An
// empty raw key has no spelling to judge (the environment layer and a
// fixture entry carry none) and passes. The spawn resolver and the doctor
// print this same reason behind their own prefix, so the two never disagree
// about a key's outcome.
func WorkerEnvKeyRefusal(rawKey string) string {
	if rawKey == "" || strings.HasPrefix(rawKey, workerEnvKeyPrefix) {
		return ""
	}
	return rawKey + " is not a worker.env key; the family is spelled worker.env.<NAME>"
}

// WorkerEnvSpellingRefusal returns the fixed one-line reason a raw config key
// belongs to the worker.env family while spelled outside the family's own
// spelling — NormalizeKey folds it to a key starting with worker_env_ while
// the raw key does not start with worker.env. — or "" for any other key; an
// empty key has no spelling to judge and passes, like WorkerEnvKeyRefusal.
// The message names the key and never a value. The spawn and the doctor
// apply the family rule to the stored entries; the config gate (config set,
// session set, config get, team validation, setup --plan) applies it to the
// raw argument ahead of the key gate, so one key is refused the same way
// everywhere and never falls through to an "unknown key" message (SOH-870).
func WorkerEnvSpellingRefusal(rawKey string) string {
	if rawKey == "" || strings.HasPrefix(rawKey, workerEnvKeyPrefix) {
		return ""
	}
	// The stored spelling (worker_env_<NAME>) and any other separator that
	// folds into the family (worker-env.<NAME>) resolve here: NormalizeKey
	// is the one folding rule, the same the loader applies to file keys.
	// Case is folded too (SOH-870 review F1): WORKER_ENV_FOO is no family
	// member for the loader, but whoever types it means the family, and the
	// refusal that names the spelling also keeps its value out of the JSON.
	if !strings.HasPrefix(strings.ToLower(NormalizeKey(rawKey)), "worker_env_") {
		return ""
	}
	return WorkerEnvKeyRefusal(rawKey)
}

// TransportValueOk reports whether a transport value is one of the two the
// key accepts (herdr, hc).
func TransportValueOk(value string) bool {
	return value == "herdr" || value == "hc"
}

// TrustCwdMode fails closed on invalid config or environment values.
func TrustCwdMode(ctx *Config, env platform.Env) string {
	if CfgDefault(ctx, "trust_cwd", env) == "on" {
		return "on"
	}
	return "off"
}

// HooksReviewMode resolves the hooks_review policy (DJA-434): trust by
// default — spawn, dispatch and send approve codex's "Hooks need review"
// screen — or block, which leaves it to the operator. The
// SOHO_HOOKS_REVIEW environment layer wins over the file layers; an invalid
// value in either layer counts as block, the safer mode.
func HooksReviewMode(ctx *Config, env platform.Env) string {
	if value := env.Get("SOHO_HOOKS_REVIEW"); value != "" {
		if HooksReviewModeOk(value) {
			return value
		}
		return "block"
	}
	if ctx != nil {
		if entry, ok := ctx.Entries["hooks_review"]; ok && entry.Value != "" {
			if HooksReviewModeOk(entry.Value) {
				return entry.Value
			}
			return "block"
		}
	}
	return "trust"
}

// TransportMode resolves the worker transport (DJA-603 stage 2a): herdr by
// default — an absent or invalid value counts as herdr — or hc, the
// herdr-core CLI. The SOHO_TRANSPORT environment layer wins over the file
// layers, the way Cfg reads every key. Only doctor reads it so far: spawn,
// dispatch and wait still use herdr.
func TransportMode(ctx *Config, env platform.Env) string {
	value := "herdr"
	if ctx != nil {
		value = Cfg(ctx, "transport", "herdr", env)
	} else if raw := env.Get("SOHO_TRANSPORT"); raw != "" {
		value = raw
	}
	if value == "hc" {
		return "hc"
	}
	return "herdr"
}

// TransportModeAt is TransportMode for cwd without the defaults layer, whose
// transport is the default anyway: finding that layer needs the skill
// directory, which dies when there is none and materializes the bundled
// skill otherwise, and capabilities --json must neither fail nor write. The
// user, project and session layers load as LoadConfig loads them.
func TransportModeAt(env platform.Env, cwd string) string {
	ctx := LoadMetadataConfigFor(env, cwd, UserSelection{})
	return TransportMode(&ctx, env)
}

// LoadMetadataConfigFor reads the existing transport metadata layers without
// materializing defaults or state. The same snapshot can resolve both transport
// and the explicit TUI selector, preserving session discovery and layer order.
func LoadMetadataConfigFor(env platform.Env, cwd string, sel UserSelection) Config {
	ctx := Config{Entries: make(map[string]ConfigEntry), Order: make([]string, 0), User: sel}
	loadConfigFile(EffectiveUserConfigFile(platform.Current(), env, sel), "user", &ctx)
	if file := ProjectConfigFileUsed(env, cwd); file != "" {
		loadConfigFile(file, "project", &ctx)
	}
	if file := SessionConfPath(&ctx, env, cwd); file != "" {
		loadConfigFile(file, "session", &ctx)
	}
	return ctx
}

// CompactTimeoutDefaultMS is the compact phase's timeout when the
// compact_timeout key is absent or holds a value the reader cannot use.
const CompactTimeoutDefaultMS int64 = 300000

// CompactTimeoutMS is the effective compact phase timeout in milliseconds,
// shared by the dispatch's --compact phase and soho compact without
// --timeout: the compact_timeout key read the usual way (the SOHO_
// environment over the file layers) in the --timeout grammar (milliseconds,
// or a number with an ms, s, m or h unit via ParseTimeoutMS). An invalid or
// <= 0 value from any layer falls back to the default.
func CompactTimeoutMS(ctx *Config, env platform.Env) int64 {
	if ms, ok := ParseTimeoutMS(Cfg(ctx, "compact_timeout", "", env)); ok && ms > 0 {
		return ms
	}
	return CompactTimeoutDefaultMS
}

// CopySetup returns the copy.setup command `soho mutation-copy --prepare`
// runs in the copy (SOH-603), read from the project file layer only: the
// environment layer (SOHO_COPY_SETUP) never supplies a command to run, and
// neither do the defaults, user or session layers. The entry is stored
// normalized (copy_setup) however the file spells it.
func CopySetup(ctx *Config) string {
	if ctx == nil {
		return ""
	}
	value := ""
	for _, layer := range ctx.Layers {
		if layer.Source != "project" {
			continue
		}
		if entry, ok := layer.Entries["copy_setup"]; ok {
			value = entry.Value
		}
	}
	if value != "" || len(ctx.Layers) > 0 {
		return value
	}
	// A hand-built context without layers: the entry's own source decides.
	if entry, ok := ctx.Entries["copy_setup"]; ok && entry.Source == "project" {
		return entry.Value
	}
	return ""
}

// ParseTestLayersCI parses a test_layers.ci value: a comma-separated list
// of layer names ([a-z0-9_-]+, trimmed); the empty value means none and
// parses to no names. Any other item — including an empty one from a
// trailing or doubled comma — refuses the whole value.
func ParseTestLayersCI(value string) ([]string, bool) {
	if strings.TrimSpace(value) == "" {
		return nil, true
	}
	names := []string{}
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if !testLayerNameRE.MatchString(name) {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

// TestLayersCIValueOk reports whether a test_layers.ci value is the
// comma-separated layer list ParseTestLayersCI accepts.
func TestLayersCIValueOk(value string) bool {
	_, ok := ParseTestLayersCI(value)
	return ok
}

// TestLayersCI returns the test_layers.ci layers of the project or user
// layer (the project layer wins, however the file spells the key: the entry
// is stored normalized, test_layers_ci). The defaults, session and
// environment layers never supply it; an absent or invalid value reads as
// no layers.
func TestLayersCI(ctx *Config) []string {
	if ctx == nil {
		return nil
	}
	value, found := "", false
	if len(ctx.Layers) > 0 {
		for _, layer := range ctx.Layers {
			if layer.Source != "user" && layer.Source != "project" {
				continue
			}
			if entry, ok := layer.Entries["test_layers_ci"]; ok {
				value, found = entry.Value, true
			}
		}
	} else if entry, ok := ctx.Entries["test_layers_ci"]; ok && (entry.Source == "user" || entry.Source == "project") {
		value, found = entry.Value, true
	}
	if !found {
		return nil
	}
	names, ok := ParseTestLayersCI(value)
	if !ok {
		return nil
	}
	return names
}

// ParseGatePreflight parses a gate.preflight value (SOH-604): commands
// separated by ';', each split into argv on whitespace, without a shell
// (quotes and shell operators are ordinary argv bytes). The empty value
// parses to no commands. Any empty command — a leading, trailing or
// doubled ';' — refuses the whole value.
func ParseGatePreflight(value string) ([][]string, bool) {
	if strings.TrimSpace(value) == "" {
		return nil, true
	}
	parts := strings.Split(value, ";")
	commands := make([][]string, 0, len(parts))
	for _, part := range parts {
		argv := strings.Fields(part)
		if len(argv) == 0 {
			return nil, false
		}
		commands = append(commands, argv)
	}
	return commands, true
}

// gateProjectValue is the project-layer value of a normalized gate key:
// the last project layer wins, and a hand-built context without layers
// falls back to the entry's own source. The gate keys are project keys
// (SOH-604, SOH-540): no environment, user, defaults or session value
// supplies a command to run or takes the slot.
func gateProjectValue(ctx *Config, key string) string {
	if ctx == nil {
		return ""
	}
	if len(ctx.Layers) > 0 {
		value := ""
		for _, layer := range ctx.Layers {
			if layer.Source != "project" {
				continue
			}
			if entry, ok := layer.Entries[key]; ok {
				value = entry.Value
			}
		}
		return value
	}
	if entry, ok := ctx.Entries[key]; ok && entry.Source == "project" {
		return entry.Value
	}
	return ""
}

// GatePreflight returns the gate.preflight value of the project layer
// (SOH-604), read like CopySetup: never from the environment.
func GatePreflight(ctx *Config) string {
	return gateProjectValue(ctx, "gate_preflight")
}

// GateQueueOn reports whether the project layer sets gate.queue=on
// (SOH-540); absent or any other value is off, the default.
func GateQueueOn(ctx *Config) bool {
	return gateProjectValue(ctx, "gate_queue") == "on"
}

// ParseQueueHeavy parses a queue.heavy value: a comma-separated list of
// command prefixes, each a sequence of words compared word by word. The
// empty value parses to no prefixes. An empty item (a leading, trailing or
// doubled comma) or shell syntax in a word refuses the whole value.
func ParseQueueHeavy(value string) ([][]string, bool) {
	if strings.TrimSpace(value) == "" {
		return nil, true
	}
	var prefixes [][]string
	for _, part := range strings.Split(value, ",") {
		words := strings.Fields(part)
		if len(words) == 0 {
			return nil, false
		}
		for _, word := range words {
			if strings.ContainsAny(word, ";|&$`\"'<>(){}[]*?~#\\") {
				return nil, false
			}
		}
		prefixes = append(prefixes, words)
	}
	return prefixes, true
}

// QueueHeavyValueOk reports whether a queue.heavy value is the comma
// list of command prefixes ParseQueueHeavy accepts.
func QueueHeavyValueOk(value string) bool {
	_, ok := ParseQueueHeavy(value)
	return ok
}

// QueueHeavyRaw returns the project-layer queue.heavy value as written,
// never a user, session, environment or default value.
func QueueHeavyRaw(ctx *Config) string {
	return gateProjectValue(ctx, "queue_heavy")
}

// QueueHeavy returns the queue.heavy prefixes of the project layer only;
// an absent or invalid value reads as no prefixes.
func QueueHeavy(ctx *Config) [][]string {
	prefixes, ok := ParseQueueHeavy(QueueHeavyRaw(ctx))
	if !ok {
		return nil
	}
	return prefixes
}

// QueueHeavyInvalidItem returns the first invalid comma item of the
// project-layer queue.heavy value (an empty item or one carrying shell
// syntax), and whether the value is invalid. An absent or empty value is
// valid.
func QueueHeavyInvalidItem(ctx *Config) (string, bool) {
	raw := QueueHeavyRaw(ctx)
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	for _, part := range strings.Split(raw, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			return "", true
		}
		for _, word := range strings.Fields(part) {
			if strings.ContainsAny(word, ";|&$`\"'<>(){}[]*?~#\\") {
				return item, true
			}
		}
	}
	return "", false
}

func CfgSource(ctx *Config, key string, env platform.Env) string {
	if env.Get("SOHO_"+strings.ToUpper(key)) != "" {
		return "env"
	}
	if entry, ok := ctx.Entries[key]; ok {
		return entry.Source
	}
	return "builtin"
}

func ConfigKeyOk(key string) bool {
	// Keep the frozen config listing order while accepting the copy policy,
	// the passive update check, the SOH-780 quiet switch, the SOH-835
	// test-strength switch and the SOH-837 review-reach switch.
	if key == "mutation_copy_exclude" || key == "opencode_tui_profile" || key == "update_check" || key == "config_override_warnings" || key == "test_strength" || key == "review_reach" {
		return true
	}
	// setup.block selects the instruction-block variant (G1): known to the
	// config entries (config set, session set, setup --set) without joining
	// the frozen listing order; its file spelling keeps the dot.
	if key == "setup.block" {
		return true
	}
	// copy.setup declares the shell command `soho mutation-copy --prepare`
	// runs in a mutation copy (SOH-603): known to the config entries
	// without joining the frozen listing order; its file spelling keeps
	// the dot, and CopySetup reads the normalized entry.
	if key == "copy.setup" {
		return true
	}
	for _, scalar := range ConfigScalarKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range jobMachineKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range startupDialogKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range transportKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range inventoryKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range fallbackKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range nudgeKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range copyWarnKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range loopKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range hooksOffKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range pathPrependKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range spawnRetryKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range piReadyKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range testLayersCIKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range gateKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range queueHeavyKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range onceKeys {
		if scalar == key {
			return true
		}
	}
	for _, scalar := range queueMachineKeys {
		if scalar == key {
			return true
		}
	}
	// worker.env.<NAME> (SOH-860) joins the family the config entries
	// accept without joining the frozen listing order: the dotted spelling
	// config set and config get receive, NAME matching the portable
	// environment identifier grammar. The gate itself refuses a reserved
	// name (SOH-860 F3), so every consumer of ConfigKeyOk — config get,
	// session set, team validation, setup plan — refuses it before any
	// value reaches a diagnostic; config set additionally speaks with the
	// family's own fixed message (parseConfigSet).
	if workerEnvKeyRE.MatchString(key) {
		name, _ := WorkerEnvNameFromKey(key)
		return WorkerEnvNameOk(name)
	}
	return loginShellKeyKnown(key) || dottedKeyRE.MatchString(key)
}

// SpawnRetries resolves spawn_retries (SOH-571): a value config set would
// refuse (not a decimal, or above the cap) falls back to the default with a
// warning, like the pressure thresholds. 0 turns the retry off.
func SpawnRetries(ctx *Config, env platform.Env) int {
	raw := Cfg(ctx, "spawn_retries", strconv.Itoa(SpawnRetriesDefault), env)
	if !ConfigValueOk("spawn_retries", raw, env, "") {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for spawn_retries; using the default %d\n", raw, SpawnRetriesDefault)
		return SpawnRetriesDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return SpawnRetriesDefault
	}
	return n
}

// PiReadyTimeoutMS resolves pi_ready_timeout_ms (SOH-779): a value config
// set would refuse (not a decimal, negative, or above the cap) falls back to
// the default with a warning, like spawn_retries. 0 turns the readiness
// proof off.
func PiReadyTimeoutMS(ctx *Config, env platform.Env) int {
	raw := Cfg(ctx, "pi_ready_timeout_ms", strconv.Itoa(PiReadyTimeoutDefault), env)
	if !ConfigValueOk("pi_ready_timeout_ms", raw, env, "") {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for pi_ready_timeout_ms; using the default %d\n", raw, PiReadyTimeoutDefault)
		return PiReadyTimeoutDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return PiReadyTimeoutDefault
	}
	return n
}

// OnceMaxAgeDays reads once_max_age_days from the user configuration file
// only (like the queue machine keys). An absent or invalid value keeps the
// default of 14 days. `soho once` and the wait's Verify: reuse read it here,
// in one place.
func OnceMaxAgeDays(env platform.Env) int {
	file := EffectiveUserConfigFile(platform.Current(), env, UserSelection{})
	pairs, err := ReadConfigFilePairs(file)
	if err != nil {
		return 14
	}
	for _, pair := range pairs {
		if pair.Key != "once_max_age_days" {
			continue
		}
		n, err := strconv.Atoi(pair.Value)
		if err == nil && n >= 1 && n <= 365 {
			return n
		}
	}
	return 14
}

// OnceProjectDecls reads once.env and once.files from the project
// configuration file only. An absent file or key contributes nothing;
// malformed values are left for internal/once to refuse as a doubt.
// `soho once` and the wait's Verify: reuse read them here, in one place.
func OnceProjectDecls(env platform.Env, cwd string) (string, string) {
	file := ProjectConfigFileUsed(env, cwd)
	if file == "" {
		return "", ""
	}
	pairs, err := ReadConfigFilePairs(file)
	if err != nil {
		return "", ""
	}
	var envNames, files string
	for _, pair := range pairs {
		switch pair.Key {
		case "once_env":
			envNames = pair.Value
		case "once_files":
			files = pair.Value
		}
	}
	return envNames, files
}

func ConfigRolesOk(raw string, env platform.Env, cwd string) bool {
	if raw == "" {
		return false
	}
	for _, role := range strings.Split(raw, ",") {
		role = trimJSWhitespace(role)
		if role == "" || RoleFile(role, env, cwd) == "" {
			return false
		}
	}
	return true
}

// ConfigDirValueOk reports whether a role.<role>.config_dir or
// lane.<lane>.config_dir value is an absolute, clean path carrying no NUL,
// CR, LF or tab (it is stored in one roster field and handed to the worker
// as a single environment value).
func ConfigDirValueOk(value string) bool {
	return value != "" && filepath.IsAbs(value) && filepath.Clean(value) == value &&
		!strings.ContainsAny(value, "\x00\r\n\t")
}

func ConfigValueOk(key, value string, env platform.Env, cwd string) bool {
	if key == "opencode_tui_profile" {
		_, err := launchprofile.ResolveTUIProfile(value)
		return err == nil
	}
	if strings.ContainsAny(value, "\n\t#") {
		return false
	}
	switch {
	case key == "copies_dir":
		return value == "" || filepath.IsAbs(value) || strings.HasPrefix(value, "~/")
	case key == "model_cap":
		return value == "off" || ModelCapValueOk(value)
	case strings.HasPrefix(key, "lane.") && strings.HasSuffix(key, ".models"):
		return ModelListValueOk(value)
	case key == "context_fresh_percent":
		_, err := strconv.ParseInt(value, 10, 64)
		return decimalRE.MatchString(value) && err == nil
	case key == "brief_max_owned" || key == "brief_max_owned_dirs" || key == "slice_max_minutes":
		// The slice size limits (SOH-585): positive integers; the readers
		// keep the default with a warning on any other value.
		return positiveDecimalRE.MatchString(value)
	case key == "verify":
		// The settle-time verification mode (SOH-587): off runs nothing,
		// on verifies, warn verifies too in this stage.
		return value == "off" || value == "on" || value == "warn"
	case key == "verify_once":
		// Whether the Verify: run reuses `soho once` passes (SOH-1027):
		// on reuses, off always runs; the reader keeps the default on
		// with a warning on any other value.
		return value == "on" || value == "off"
	case key == "verify_timeout_seconds":
		// The verification time limit (SOH-587): a positive integer of
		// seconds; the reader keeps the default with a warning otherwise.
		return positiveDecimalRE.MatchString(value)
	case key == "e2e_port_base":
		if value == "" {
			return true
		}
		port, err := strconv.Atoi(value)
		return decimalRE.MatchString(value) && err == nil && port >= 1024 && port <= 65000
	case key == "pressure_disk_free_min_gb" || key == "pressure_refuse_disk_free_min_gb":
		_, ok := pressureDiskFloorValue(value)
		return ok
	case key == "tmp_max_size_mb":
		// The .tmp/ size limit of the doctor warning: a positive decimal
		// integer in MB up to TmpMaxSizeCapMB (1 TB); 0 has no off state and
		// is invalid. The comparison parses the value instead of multiplying,
		// so no overflow can answer here.
		if !positiveDecimalRE.MatchString(value) {
			return false
		}
		megabytes, err := strconv.ParseInt(value, 10, 64)
		return err == nil && megabytes <= TmpMaxSizeCapMB
	case key == "report_working_max" || key == "idle_alert_minutes":
		// The wait readers parse int64 values: refuse values they cannot honor.
		_, err := strconv.ParseInt(value, 10, 64)
		return decimalRE.MatchString(value) && err == nil
	case key == "nudge_max":
		// A non-negative integer; 0 disables the stalled-worker nudge (SOH-588).
		_, err := strconv.ParseInt(value, 10, 64)
		return decimalRE.MatchString(value) && err == nil
	case key == "loop_detect_minutes":
		// A non-negative integer; 0 turns loop detection off (SOH-683).
		_, err := strconv.ParseInt(value, 10, 64)
		return decimalRE.MatchString(value) && err == nil
	case key == "copy_warn_mb":
		_, ok := CopyWarnMB(value)
		return ok
	case key == "spawn_retries":
		// An integer from 0 to SpawnRetriesMax (SOH-571): 0 turns the
		// before-receipt spawn retry off, the maximum is the cap.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= SpawnRetriesMax
	case key == "pi_ready_timeout_ms":
		// An integer number of milliseconds from 0 to PiReadyTimeoutMax
		// (SOH-779): 0 turns the readiness proof off, the maximum is the
		// cap; the reader keeps the default with a warning on any other
		// value.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= PiReadyTimeoutMax
	case key == "test_layers.ci":
		// The layers proved only in CI (SOH-734): a comma-separated list of
		// layer names; the empty value means none.
		return TestLayersCIValueOk(value)
	case key == "gate.preflight":
		// The preflight commands (SOH-604): `;`-separated commands, each
		// split into argv without a shell; the empty value means none.
		_, ok := ParseGatePreflight(value)
		return ok
	case key == "gate.queue":
		// Whether `soho gate` takes the queue slot (SOH-540).
		return value == "on" || value == "off"
	case key == "queue.heavy" || key == "queue_heavy":
		// Command prefixes the lint treats as heavy (SOH-1026): a comma
		// list of word sequences; empty items and shell syntax refuse.
		return QueueHeavyValueOk(value)
	case key == "once_max_age_days":
		// The `soho once` record age limit: 1 to 365 days.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 1 && n <= 365
	case key == "once.env":
		// Comma-separated environment variable names that join the key;
		// the empty value means none. Values are never stored or printed.
		if strings.TrimSpace(value) == "" {
			return true
		}
		for _, part := range strings.Split(value, ",") {
			if !onceEnvNameRE.MatchString(strings.TrimSpace(part)) {
				return false
			}
		}
		return true
	case key == "once.files":
		// Comma-separated relative paths inside the repository whose
		// content joins the key; the empty value means none. A `..`
		// segment or an absolute path is refused.
		if strings.TrimSpace(value) == "" {
			return true
		}
		for _, part := range strings.Split(value, ",") {
			p := strings.TrimSpace(part)
			if p == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
				return false
			}
			for _, segment := range strings.Split(filepath.ToSlash(filepath.Clean(filepath.FromSlash(p))), "/") {
				if segment == ".." || segment == "" {
					return false
				}
			}
		}
		return true
	case key == "nudge_idle_seconds":
		// A positive integer: the nudge needs a nonzero stop threshold (SOH-588).
		_, err := strconv.ParseInt(value, 10, 64)
		return positiveDecimalRE.MatchString(value) && err == nil
	case key == "worker.hooks_off" || key == "worker_hooks_off" ||
		(strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".hooks_off")) ||
		(strings.HasPrefix(key, "role_") && strings.HasSuffix(key, "_hooks_off")):
		// Both spellings: config set validates the dotted key the user
		// typed, and a caller holding the loader's normalized stored
		// key must meet the same gate.
		return HooksOffValueOk(value)
	case key == "approvals" || (strings.HasPrefix(key, "lane.") || strings.HasPrefix(key, "role.")) && strings.HasSuffix(key, ".approvals"):
		return value == "ask" || value == "edits" || value == "auto" || value == "full" || value == "unsandboxed"
	case (strings.HasPrefix(key, "lane.") || strings.HasPrefix(key, "role.")) && strings.HasSuffix(key, ".config_dir"):
		return ConfigDirValueOk(value)
	case key == "max_workers" || key == "provider_retries" || key == "provider_retry_delay" || key == "prompt_check_seconds" || key == "prompt_settle_seconds" || key == "stuck_warn_minutes" || key == "pressure_disk_free_percent" || key == "pressure_swap_percent" || key == "pressure_refuse_disk_free_percent" || key == "pressure_refuse_swap_percent" || key == "footprint_warn_gb":
		return decimalRE.MatchString(value)
	case key == "multi_role" || key == "reuse_workers" || key == "lanes" || key == "trust_cwd" || key == "login_shell" || key == "config_override_warnings" || key == "dispatch_wake" || key == "stop_hook":
		return value == "on" || value == "off"
	case strings.HasPrefix(key, loginShellKeyPrefix):
		return loginShellKindOk(key) && (value == "on" || value == "off")
	case key == "setup_target":
		return value == "canonical" || value == "local"
	case key == "setup.block":
		return value == "full" || value == "short"
	case key == "copy.setup":
		// One line of shell (the generic ban above already refuses a
		// newline, tab or '#'); the consumer re-checks nothing here.
		return true
	case key == "inbound":
		return value == "auto" || value == "off"
	case key == "caller_check":
		return callerCheckModeOk(value)
	case key == "hooks_review":
		return HooksReviewModeOk(value)
	case key == "transport":
		return TransportValueOk(value)
	case key == "fallback_edit" || key == "fallback_review":
		return fallbackValueOk(value)
	case key == "inventory":
		return value == "off" || value == "hidden" || value == "show"
	case key == "inventory_name":
		return utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
	case key == "worker_messages":
		return value == "off" || value == "policy"
	case key == "panes":
		return value == "2" || value == "3" || value == "4"
	case key == "pane_columns":
		return paneColumnsValueOk(value)
	case key == "pane_column_rows":
		return len(value) == 1 && value[0] >= '1' && value[0] <= '9'
	case key == "pane_overflow":
		return value == "balance" || value == "last-column" || value == "new-column" || value == "tab"
	case key == "pane_mode":
		return value == "strict" || value == "flex"
	case key == "flex_extra":
		return decimalRE.MatchString(value)
	case key == "flex_roles":
		return ConfigRolesOk(value, env, cwd)
	case strings.HasPrefix(key, "lane.") && strings.HasSuffix(key, ".panes"):
		return positiveDecimalRE.MatchString(value)
	case strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".kind"), strings.HasPrefix(key, "lane.") && strings.HasSuffix(key, ".kind"):
		return contains(KnownKinds, value)
	case perKindSegmentRetired(key):
		// model.<retired>..., args.<retired>, effort.<retired>,
		// context_window.<retired>, background_patterns.<retired> select a
		// retired kind and are no longer valid new selections.
		return false
	case strings.HasPrefix(key, "lane.") && strings.HasSuffix(key, ".roles"):
		return ConfigRolesOk(value, env, cwd)
	case strings.HasPrefix(key, "lane.") && strings.HasSuffix(key, ".effort"), strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".effort"):
		return contains(EffortLadder, value)
	case strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".mcp"), strings.HasPrefix(key, "lane.") && strings.HasSuffix(key, ".mcp"):
		return McpValueError(value) == ""
	case key == "job_timeout":
		return jobTimeoutValueOk(value)
	case key == "compact_timeout":
		// The --timeout grammar (ParseTimeoutMS) with the key's own bound:
		// a timeout of zero or less is a refusal, not a value.
		ms, ok := ParseTimeoutMS(value)
		return ok && ms > 0
	case key == "wake_checkpoint_minutes" ||
		(strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".wake_checkpoint_minutes")) ||
		(strings.HasPrefix(key, "role_") && strings.HasSuffix(key, "_wake_checkpoint_minutes")):
		// A wake checkpoint is a positive integer number of minutes. Keep
		// the value within the int64 millisecond range used by cmdWake.
		if !positiveDecimalRE.MatchString(value) {
			return false
		}
		minutes, err := strconv.ParseUint(value, 10, 64)
		return err == nil && minutes > 0 && minutes <= uint64(^uint64(0)>>1)/60000
	case key == "job_blocked_timeout":
		return jobBlockedTimeoutValueOk(value)
	case key == "job_finishing_timeout":
		return jobFinishingTimeoutValueOk(value)
	case key == "job_auto_cleanup":
		return value == "on" || value == "off"
	case key == "job_human_input_minutes":
		return jobHumanInputMinutesValueOk(value)
	case key == "queue_dir":
		// Empty selects queue.DefaultDir; otherwise an absolute or ~/
		// path. A relative path is invalid.
		return value == "" || value == "~" || filepath.IsAbs(value) || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`)
	case key == "queue_slots":
		// 0 means no limit; any non-negative decimal is accepted.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0
	case key == "queue_aging_minutes":
		// 0 disables aging; any non-negative decimal is accepted.
		if !decimalRE.MatchString(value) {
			return false
		}
		_, err := strconv.ParseInt(value, 10, 64)
		return err == nil
	case key == "queue_max_hold_minutes":
		// 0 disables the max-hold warning/stop; otherwise 1..1440 minutes.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= 1440
	case key == "queue_max_load_per_core":
		// Decimal load per CPU; 0 disables the load check. Comma
		// decimals, NaN, infinities, negatives and absurd magnitudes
		// are invalid.
		f, err := strconv.ParseFloat(value, 64)
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= 100
	case key == "queue_min_memory_percent":
		// Whole percent 0..90; 0 disables the memory check.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= 90
	case key == "queue_pressure_wait_minutes":
		// Whole minutes 0..1440; 0 turns the whole machine check off.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= 1440
	case key == "queue_nice":
		// Whole delta 0..19 over the caller's own nice value; 0
		// turns the priority change off.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= 19
	case key == "queue_reserve_percent":
		// Whole percent 0..90: the part of the memory and of the
		// cores that stays free for the sessions.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= 90
	case key == "queue_start_gap_seconds":
		// Whole seconds 0..600 between two starts while a job runs.
		if !decimalRE.MatchString(value) {
			return false
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= 0 && n <= 600
	default:
		// Both worker.env spellings: config set validates the dotted key
		// the user typed, and a caller holding the loader's normalized
		// stored key must meet the same name gate (SOH-860).
		if name, ok := WorkerEnvNameFromKey(key); ok {
			return WorkerEnvNameOk(name)
		}
		return true
	}
}

// fallbackValueOk accepts the empty default or exactly three fields:
// a kind eligible for automatic fallback, a model id and an effort from the ladder.
func fallbackValueOk(value string) bool {
	if value == "" {
		return true
	}
	fields := strings.Fields(value)
	if len(fields) != 3 || fields[0] == "omp" || !contains(KnownKinds, fields[0]) || fields[1] == "" || !contains(EffortLadder, fields[2]) {
		return false
	}
	return true
}

// RetiredKindRefusal returns the stable retirement diagnostic for a config
// selection a value validation refused: a retired value under a role or lane
// kind key, a retired kind segment in a per-kind dotted key, or a retired
// kind in a fallback selector. It returns "" when the refusal has another
// reason, so callers keep their generic invalid-value wording.
func RetiredKindRefusal(key, value string) string {
	if retired := configuredRetiredKind(key, value); retired != "" {
		return agentexec.RetiredMessage(retired)
	}
	return ""
}

func configuredRetiredKind(key, value string) string {
	if (strings.HasPrefix(key, "role.") || strings.HasPrefix(key, "lane.")) && strings.HasSuffix(key, ".kind") {
		return agentexec.RetiredKind(value)
	}
	if key == "fallback_edit" || key == "fallback_review" {
		fields := strings.Fields(value)
		if len(fields) == 3 {
			return agentexec.RetiredKind(fields[0])
		}
		return ""
	}
	if segment, ok := keyKindSegment(key); ok {
		return agentexec.RetiredKind(segment)
	}
	return ""
}

// keyKindSegment extracts the kind segment of a per-kind dotted key
// (model.<kind>..., args.<kind>, effort.<kind>, context_window.<kind>,
// background_patterns.<kind>, login_shell.<kind>).
func keyKindSegment(key string) (string, bool) {
	for _, prefix := range []string{"model.", "args.", "effort.", "context_window.", "background_patterns.", loginShellKeyPrefix} {
		if rest, found := strings.CutPrefix(key, prefix); found {
			if segment, _, _ := strings.Cut(rest, "."); segment != "" {
				return segment, true
			}
		}
	}
	return "", false
}

// perKindSegmentRetired reports whether a per-kind dotted key selects a
// retired worker kind in its kind segment.
func perKindSegmentRetired(key string) bool {
	segment, ok := keyKindSegment(key)
	return ok && agentexec.RetiredKind(segment) != ""
}

// PersistedRetiredKindKeys reports the per-kind configuration keys whose
// kind segment names a retired worker kind. Sources other than defaults and
// built-in layers mean a persisted selection the operator can act on.
func PersistedRetiredKindKeys(ctx *Config, env platform.Env) []string {
	var out []string
	for _, retired := range []string{"cursor", "gemini"} {
		for _, template := range []string{"model.%s", "model.%s.worker", "model.%s.orchestrator", "args.%s", "effort.%s", "context_window.%s", "background_patterns.%s", "login_shell.%s"} {
			key := fmt.Sprintf(template, retired)
			switch source := CfgSource(ctx, strings.ReplaceAll(key, ".", "_"), env); source {
			case "", "defaults", "builtin":
			default:
				out = append(out, key+" ("+source+")")
			}
		}
	}
	for _, key := range []string{"fallback_edit", "fallback_review"} {
		if retired := agentexec.RetiredKind(firstToken(Cfg(ctx, key, "", env))); retired != "" {
			out = append(out, key+" selects "+retired)
		}
	}
	return out
}

func firstToken(value string) string {
	token, _, _ := strings.Cut(value, " ")
	return token
}

// jobTimeoutValueOk is the contract range for the default job budget: 1..1440 minutes.
func jobTimeoutValueOk(value string) bool {
	if !decimalRE.MatchString(value) {
		return false
	}
	n, err := strconv.Atoi(value)
	return err == nil && n >= 1 && n <= 1440
}

// paneColumnsValueOk accepts auto or a declared caller-tab shape: 1 to 6 single-digit
// row counts (1 to 9) separated by commas, no spaces. The empty value is
// valid too: it is the default grid (an empty pane_columns in a config
// file resolves to the empty default through the normal empty-value
// fallback; `config set` still refuses empty values for every key but
// the args keys, whose empty value is an explicit override (SOH-567)).
var paneColumnsRE = regexp.MustCompile(`^[1-9](,[1-9]){0,5}$`)

func paneColumnsValueOk(value string) bool {
	return value == "" || value == "auto" || paneColumnsRE.MatchString(value)
}

// configEmptyValueOk reports whether key may be set to an explicit empty
// value: only the args keys (args.<kind>, lane.<name>.args and
// role.<role>.args), where an empty value is an explicit override that
// stops inheritance from lower layers (SOH-567). Every other key keeps
// refusing an empty value.
func configEmptyValueOk(key string) bool {
	if !dottedKeyRE.MatchString(key) {
		return false
	}
	if strings.HasPrefix(key, "args.") {
		return true
	}
	return (strings.HasPrefix(key, "lane.") || strings.HasPrefix(key, "role.")) && strings.HasSuffix(key, ".args")
}

// jobFinishingTimeoutValueOk is the contract range for the terminal
// procedure's (finishing) budget: 1..1440 minutes.
func jobFinishingTimeoutValueOk(value string) bool {
	if !decimalRE.MatchString(value) {
		return false
	}
	n, err := strconv.Atoi(value)
	return err == nil && n >= 1 && n <= 1440
}

// jobHumanInputMinutesValueOk is the contract range for the human input
// wait: 1..1440 minutes.
func jobHumanInputMinutesValueOk(value string) bool {
	if !decimalRE.MatchString(value) {
		return false
	}
	n, err := strconv.Atoi(value)
	return err == nil && n >= 1 && n <= 1440
}

// jobBlockedTimeoutValueOk is the contract range for the default blocked
// budget: 1..43200 minutes (one minute to 30 days).
func jobBlockedTimeoutValueOk(value string) bool {
	if !decimalRE.MatchString(value) {
		return false
	}
	n, err := strconv.Atoi(value)
	return err == nil && n >= 1 && n <= 43200
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

var contextWindowValueRE = regexp.MustCompile(`^(?:[1-9][0-9]*k|[1-9][0-9]*)$`)

// ContextWindowValueOk reports whether value is a context_window.<kind>
// value: a positive integer token count, optionally with a k suffix (500k).
func ContextWindowValueOk(value string) bool {
	return contextWindowValueRE.MatchString(value)
}

// ContextWindowKey is the normalized config key context_window.<kind>.
func ContextWindowKey(kind string) string {
	return "context_window_" + kind
}

// ContextWindowEntries reports the effective context_window.<kind> values,
// the same layers as Cfg (environment first, then the config files): for
// every kind present in a config layer or in the environment, kind →
// (value, source), empty values dropped.
func ContextWindowEntries(ctx *Config, env platform.Env) map[string]ConfigEntry {
	return kindEntries(ctx, env, "context_window_")
}

// BackgroundPatternKey is the normalized config key background_patterns.<kind>.
func BackgroundPatternKey(kind string) string {
	return "background_patterns_" + kind
}

// BackgroundPatternEntries reports the effective background_patterns.<kind>
// values, the same layers as Cfg: for every kind present in a config layer or
// in the environment, kind → (value, source), empty values dropped.
func BackgroundPatternEntries(ctx *Config, env platform.Env) map[string]ConfigEntry {
	return kindEntries(ctx, env, "background_patterns_")
}

// kindEntries is the effective value of every <prefix><kind> key (prefix in
// its normalized form, like "context_window_"), by kind.
func kindEntries(ctx *Config, env platform.Env, prefix string) map[string]ConfigEntry {
	envPrefix := "SOHO_" + strings.ToUpper(prefix)
	kinds := make(map[string]bool)
	for key := range ctx.Entries {
		if strings.HasPrefix(key, prefix) {
			kinds[strings.TrimPrefix(key, prefix)] = true
		}
	}
	for name := range env {
		if strings.HasPrefix(name, envPrefix) {
			kinds[strings.ToLower(NormalizeKey(strings.TrimPrefix(name, envPrefix)))] = true
		}
	}
	out := make(map[string]ConfigEntry, len(kinds))
	for kind := range kinds {
		key := prefix + kind
		if value := Cfg(ctx, key, "", env); value != "" {
			out[kind] = ConfigEntry{Value: value, Source: CfgSource(ctx, key, env)}
		}
	}
	return out
}

// ProjectConfigPath is the one project-config path for cwd: the file both
// readers and writers use. Outside a linked worktree it is the checkout's own
// .agents/soho.conf. Inside one, the main checkout's file wins whenever its
// path is present — an entry of any kind, so an unusable entry is reported as
// a problem (projectConfigProblem) instead of being bypassed — else the
// worktree's own copy when it exists, else the main checkout's path, where a
// new file is created. ProjectConfigFileUsed, localProjectConfigFile,
// projectConfigProblem and ConfigFileFor("project") all derive from it, so a
// write from a worktree lands where reads look.
func ProjectConfigPath(env platform.Env, cwd string) string {
	root := platform.ProjectRoot(env, cwd)
	self := filepath.Join(root, ".agents", "soho.conf")
	stateRoot := platform.StateProjectRoot(env, cwd)
	if stateRoot == root {
		return self
	}
	main := filepath.Join(stateRoot, ".agents", "soho.conf")
	if pathExists(main) {
		return main
	}
	if pathExists(self) {
		return self
	}
	return main
}

// pathExists reports whether p is present as an entry of any kind: a regular
// file, a directory, a symlink (even a dangling one) or another special file.
// A lookup that failed for another reason (EACCES, ENOTDIR) counts as present
// too, so the caller reports the path instead of falling past it.
func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil || !os.IsNotExist(err)
}

// ProjectConfigRoot is the checkout root that holds the resolved project
// config file (ProjectConfigPath): the main checkout in a linked worktree
// when the main file is the resolved one, else the checkout's own root.
// Consumers that decide on the project config — the implicit-local setup
// probe and the migration's ignore rule — ask here which root to look at.
// ProjectConfigPath is <root>/.agents/soho.conf, so the root sits two
// directory levels above the file.
func ProjectConfigRoot(env platform.Env, cwd string) string {
	return filepath.Dir(filepath.Dir(ProjectConfigPath(env, cwd)))
}

// ProjectConfigSkillRefusal is the skill guard every project-config write
// shares — config set, config unset, setup, doctor --fix: it returns the
// installed skill directory when the project config's write destination is
// the skill or lives inside it, and "" otherwise. The check sees the
// destination the writer acts on, not only the lexical path: the lexical
// directory first, then the file's symlinks followed (platform.WriteTarget,
// the same resolution the atomic writer makes), so a config symlink into the
// skill is refused before any write. A destination that does not exist yet
// compares through its nearest existing ancestor, so a symlinked .agents
// directory is caught before the file exists. The second result names the
// path that triggered the refusal (the resolved destination when the file
// itself is a link); on success it is the resolved destination.
func ProjectConfigSkillRefusal(env platform.Env, cwd string) (string, string) {
	dest := ProjectConfigPath(env, cwd)
	dir := filepath.Dir(dest)
	if skill := StatePathInSkill(env, dir); skill != "" {
		// The decision is the destination directory's; the refusal names the
		// config-holding checkout root when that root is itself inside the
		// skill, as before SOH-813 (the project root, not its .agents).
		if root := filepath.Dir(dir); root != dir && StatePathInSkill(env, root) != "" {
			return skill, root
		}
		return skill, dir
	}
	if target, err := platform.WriteTarget(dest); err == nil && target != dest {
		if skill := StatePathInSkill(env, target); skill != "" {
			return skill, target
		}
	}
	return "", dest
}

// ProjectConfigFileUsed returns the file the project layer reads for cwd.
// Inside a linked worktree the main checkout's .agents/soho.conf is the
// project layer — the state dir (roster, reports) lives under the main
// checkout, so the owner's config there wins even when the worktree carries
// its own committed copy; a worktree copy that differs from the main
// checkout's is ignored with one warning per process on stderr (O44). The
// worktree's own copy is only the fallback when the main checkout has no
// file. Outside a linked worktree the checkout's own file is the layer.
// "" means no readable project config exists, so the layer contributes
// nothing; the resolved path itself is ProjectConfigPath.
func ProjectConfigFileUsed(env platform.Env, cwd string) string {
	file := ProjectConfigPath(env, cwd)
	if !isFile(file) {
		return ""
	}
	root := platform.ProjectRoot(env, cwd)
	if self := filepath.Join(root, ".agents", "soho.conf"); file != self {
		// A linked worktree reading the main checkout's file: the worktree's
		// own differing copy is ignored with one warning per process (O44).
		warnIgnoredWorktreeProjectConfig(file, self)
	}
	return file
}

// worktreeConfigWarned remembers the (main, worktree) pairs already warned
// about, so one command — however many layers ask for the project file —
// emits the O44 warning once.
var (
	worktreeConfigWarnMu    sync.Mutex
	worktreeConfigWarnedMap = map[string]bool{}
)

// warnIgnoredWorktreeProjectConfig reports, once per process, that a linked
// worktree's own project config differs from the main checkout's file the
// project layer reads. Identical copies are silent; an unreadable copy is
// silent too (the comparison has nothing to say about it).
func warnIgnoredWorktreeProjectConfig(main, self string) {
	if !isFile(self) {
		return
	}
	mainData, err := os.ReadFile(main)
	if err != nil {
		return
	}
	selfData, err := os.ReadFile(self)
	if err != nil {
		return
	}
	if bytes.Equal(mainData, selfData) {
		return
	}
	key := main + "\x00" + self
	worktreeConfigWarnMu.Lock()
	defer worktreeConfigWarnMu.Unlock()
	if worktreeConfigWarnedMap[key] {
		return
	}
	worktreeConfigWarnedMap[key] = true
	_, _ = fmt.Fprintf(platform.Stderr, "soho: project config: using %s; this worktree's %s differs and is ignored\n", main, self)
}

// ConfigFileFor is the write target of config set and unset: the one
// resolved project path (ProjectConfigPath) — the file the project layer
// reads — so a write from a worktree lands where reads look: the main
// checkout's file when its path is present, the worktree's own copy when the
// main checkout has none, else the main checkout's path, creating it there.
func ConfigFileFor(where string, env platform.Env, cwd string) string {
	if where == "user" {
		return platform.UserConfigPath(platform.Current(), env)
	}
	return ProjectConfigPath(env, cwd)
}

func StateRootPath(ctx *Config, env platform.Env, cwd string) string {
	return StateRootPathForProject(ctx, env, platform.StateProjectRoot(env, cwd))
}

// StateRootPathForProject is StateRootPath over an already known project
// root: SOHO_DIR first, otherwise the current state_dir setting, relative
// to that root. It is pure path arithmetic: no Git lookup, no cwd and no
// state access, so the explicit read-only loader can use its supplied
// canonical root. StateRootPath delegates to it after resolving the
// existing StateProjectRoot, with no behavior change.
func StateRootPathForProject(ctx *Config, env platform.Env, projectRoot string) string {
	dir := env.Get("SOHO_DIR")
	if dir == "" {
		dir = StateDirSetting(ctx, env, "")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(projectRoot, dir)
	}
	return filepath.Clean(dir)
}

// SessionStateRootPath is the state root under which a command run from
// cwd with env looks up its session file: StateRootPath over the layers
// LoadConfig reads before the session (defaults, the environment's user
// file and the project file), exactly the root SessionConfPath joins the
// workspace to.
func SessionStateRootPath(env platform.Env, cwd string) string {
	ctx := Config{Entries: make(map[string]ConfigEntry), Order: make([]string, 0), Sources: make([]string, 0, 3)}
	for _, layer := range baseConfigLayerPaths(env, cwd, UserSelection{}) {
		loadConfigFile(layer.File, layer.Source, &ctx)
	}
	return StateRootPath(&ctx, env, cwd)
}

func StateDirSetting(ctx *Config, env platform.Env, cwd string) string {
	if value := env.Get("SOHO_STATE_DIR"); value != "" {
		return value
	}
	if entry, ok := ctx.Entries["state_dir"]; ok && entry.Source != "defaults" && entry.Value != "" {
		return entry.Value
	}
	return ".soho"
}

// Nowrite reads the read-only gate: SOHO_NOWRITE=1 decides.
func Nowrite(env platform.Env) bool {
	return env.Get("SOHO_NOWRITE") == "1"
}

func RelativeStatePath(root, statePath string) string {
	rel, err := filepath.Rel(root, statePath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	return rel
}

func StateGitignoreRel(root, statePath string) string {
	return filepath.ToSlash(RelativeStatePath(root, statePath))
}

func StateRoot(ctx *Config, env platform.Env, cwd string) string {
	root := platform.StateProjectRoot(env, cwd)
	dir := StateRootPath(ctx, env, cwd)
	rel := StateGitignoreRel(root, dir)
	// The append below writes root/.gitignore: when the state root lives
	// inside the installed skill (a skill that is a git checkout), that would
	// create or change the .gitignore inside the skill. Read-only callers
	// (layout-plan resolves the state path through StateRoot/StateDirPath)
	// must stay side-effect free there, so the append is skipped for a state
	// path inside the skill; StateRoot still returns the path.
	if rel != "" && !Nowrite(env) && StatePathInSkill(env, dir) == "" {
		// SOH-879 F1: the follow-up probes run with the scrubbed environment
		// like the root probe: an inherited GIT_WORK_TREE, GIT_DIR, config
		// injection or trace variable must not answer for the caller's
		// repository or write trace output to its file.
		result := platform.RunCli("git", []string{"-C", root, "rev-parse", "--is-inside-work-tree"}, platform.RunOptions{Env: gitenv.Scrub(env), Cwd: root})
		if result.Status != nil && *result.Status == 0 && GitignoreNeeds(root, rel, env) {
			file := filepath.Join(root, ".gitignore")
			text, err := platform.ReadTextFile(file)
			if err != nil {
				text = ""
			}
			appendText := GitignoreAfter(text, rel)[len(text):]
			if appendText != "" {
				f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
				if err != nil {
					panic(err)
				}
				if _, err := f.WriteString(appendText); err != nil {
					_ = f.Close()
					panic(err)
				}
				if err := f.Close(); err != nil {
					panic(err)
				}
			}
		}
	}
	return dir
}

func GitignoreNeeds(root, rel string, env platform.Env) bool {
	// SOH-879 F1: scrubbed like StateRoot's gate — an inherited
	// GIT_WORK_TREE/GIT_DIR would answer the check for the caller's other
	// repository and skip this repository's ignore rule.
	result := platform.RunCli("git", []string{"-C", root, "check-ignore", "-q", rel}, platform.RunOptions{Env: gitenv.Scrub(env), Cwd: root, TimeoutMs: 30_000})
	if result.Status == nil || *result.Status != 1 {
		return false
	}
	text, err := platform.ReadTextFile(filepath.Join(root, ".gitignore"))
	if err != nil {
		return true
	}
	names := map[string]bool{rel: true, rel + "/": true, "/" + rel: true, "/" + rel + "/": true}
	for _, line := range strings.Split(text, "\n") {
		if names[strings.TrimSuffix(line, "\r")] {
			return false
		}
	}
	return true
}

func GitignoreAfter(text, rel string) string {
	sep := ""
	if text != "" && !strings.HasSuffix(text, "\n") {
		sep = "\n"
	}
	return text + sep + rel + "/\n"
}

func ConfigWritePair(dest, key, value string, env platform.Env, cwd string) {
	configWritePair(dest, key, value, env, cwd, "config set")
}

// configWritePair rewrites dest with key=value under the caller's lock. The
// optional display is the path its error messages print, when the caller acts on
// a resolved destination that differs from the path the user named.
func configWritePair(dest, key, value string, env platform.Env, cwd, command string, display ...string) {
	shown := dest
	if len(display) > 0 && display[0] != "" {
		shown = display[0]
	}
	raw := ""
	if _, err := os.Stat(dest); err == nil {
		var readErr error
		raw, readErr = platform.ReadTextFile(dest)
		if readErr != nil {
			platform.Die(fmt.Sprintf("%s: could not rewrite %s (file left untouched)", command, shown), 4)
		}
	}
	out := make([]string, 0)
	found := false
	for _, rawLine := range splitLines(raw) {
		_, comment := splitTrailingComment(rawLine)
		body, _, _ := strings.Cut(rawLine, "#")
		stripped := trimJSWhitespace(body)
		if stripped == "" || strings.HasPrefix(stripped, "#") {
			out = append(out, rawLine)
			continue
		}
		eq := strings.IndexByte(stripped, '=')
		if eq < 0 {
			out = append(out, rawLine)
			continue
		}
		k := trimJSWhitespace(stripped[:eq])
		if NormalizeKey(k) == NormalizeKey(key) {
			if !found {
				out = append(out, key+"="+value+comment)
			}
			found = true
			continue
		}
		out = append(out, rawLine)
	}
	if !found {
		out = append(out, key+"="+value)
	}
	content := strings.Join(out, "\n") + "\n"
	if !strings.Contains(content, key+"=") {
		platform.Die(fmt.Sprintf("%s: rewrite of %s dropped %s (file left untouched)", command, shown, key), 4)
	}
	if err := writeConfigAtomic(dest, content); err != nil {
		platform.Die(fmt.Sprintf("%s: could not rewrite %s (file left untouched)", command, shown), 4)
	}
}

func splitTrailingComment(line string) (string, string) {
	idx := -1
	for i := 0; i+1 < len(line); i++ {
		if (line[i] == ' ' || line[i] == '\t') && line[i+1] == '#' && !strings.ContainsAny(line[i:], "\r\u2028\u2029") {
			idx = i
			break
		}
	}
	if idx < 0 {
		return line, ""
	}
	return line[:idx], line[idx:]
}

func FileKeyValue(file, key string) string {
	pairs, err := ReadConfigFilePairs(file)
	if err != nil {
		return ""
	}
	for _, pair := range pairs {
		if pair.Key == NormalizeKey(key) {
			return pair.Value
		}
	}
	return ""
}

func ConfigClearKey(file, key string) {
	raw, err := platform.ReadTextFile(file)
	if err != nil {
		platform.Die(fmt.Sprintf("session clear: could not rewrite %s (file left untouched)", file), 4)
	}
	out := make([]string, 0)
	for _, rawLine := range splitLines(raw) {
		body, _, _ := strings.Cut(rawLine, "#")
		stripped := trimJSWhitespace(body)
		if stripped != "" && !strings.HasPrefix(stripped, "#") {
			if eq := strings.IndexByte(stripped, '='); eq >= 0 && NormalizeKey(trimJSWhitespace(stripped[:eq])) == NormalizeKey(key) {
				continue
			}
		}
		out = append(out, rawLine)
	}
	content := strings.Join(out, "\n")
	if len(out) > 0 {
		content += "\n"
	}
	if err := writeConfigAtomic(file, content); err != nil {
		platform.Die(fmt.Sprintf("session clear: could not rewrite %s (file left untouched)", file), 4)
	}
}

func DottedKeyName(key string, ctx *Config, env platform.Env, cwd string) string {
	parts := strings.Split(key, "_")
	if len(parts) == 0 {
		return key
	}
	head := parts[0]
	if head == "args" || head == "effort" {
		return strings.Join(parts, ".")
	}
	if head == "context" && len(parts) >= 3 && parts[1] == "window" {
		return "context_window." + strings.Join(parts[2:], ".")
	}
	if head == "background" && len(parts) >= 3 && parts[1] == "patterns" {
		return "background_patterns." + strings.Join(parts[2:], ".")
	}
	if head == "login" && len(parts) >= 3 && parts[1] == "shell" {
		return loginShellKeyPrefix + strings.Join(parts[2:], ".")
	}
	if head == "worker" && len(parts) >= 5 && parts[1] == "messages" && parts[2] == "rules" {
		// worker_messages.rules.<name>.<field>: the name may hold underscores,
		// so the field is the longest known suffix of the joined tail.
		rest := strings.Join(parts[3:], "_")
		for _, field := range []string{"enabled", "types", "scope", "from", "to"} {
			suffix := "_" + field
			if strings.HasSuffix(rest, suffix) && len(rest) > len(suffix) && ruleNameRE.MatchString(strings.TrimSuffix(rest, suffix)) {
				return "worker_messages.rules." + strings.TrimSuffix(rest, suffix) + "." + field
			}
		}
		return strings.Join(parts, ".")
	}
	if head == "model" {
		position := parts[len(parts)-1]
		if len(parts) >= 3 && (position == "worker" || position == "orchestrator") {
			return "model." + strings.Join(parts[1:len(parts)-1], ".") + "." + position
		}
		return strings.Join(parts, ".")
	}
	if (head == "role" || head == "lane") && len(parts) >= 3 {
		attr := parts[len(parts)-1]
		middle := strings.Join(parts[1:len(parts)-1], "_")
		known := make(map[string]string)
		if head == "role" {
			for _, dir := range RoleDirs(env, cwd) {
				entries, err := os.ReadDir(dir)
				if err != nil {
					continue
				}
				for _, entry := range entries {
					name := entry.Name()
					if strings.HasSuffix(name, ".md") && !strings.HasSuffix(name, ".append.md") {
						role := strings.TrimSuffix(name, ".md")
						norm := strings.ReplaceAll(role, "-", "_")
						if _, exists := known[norm]; !exists {
							known[norm] = role
						}
					}
				}
			}
		} else {
			originalRE := regexp.MustCompile(`^lane\.([A-Za-z0-9_-]+)\.`)
			for _, k := range ctx.Order {
				if !strings.HasPrefix(k, "lane_") {
					continue
				}
				entry := ctx.Entries[k]
				if match := originalRE.FindStringSubmatch(entry.Original); match != nil {
					spelling := match[1]
					norm := strings.ReplaceAll(spelling, "-", "_")
					if _, exists := known[norm]; !exists {
						known[norm] = spelling
					}
				}
			}
			for _, lane := range LaneNames(ctx, env) {
				norm := strings.ReplaceAll(lane, "-", "_")
				if _, exists := known[norm]; !exists {
					known[norm] = lane
				}
			}
		}
		if spelling, ok := known[strings.ReplaceAll(middle, "-", "_")]; ok {
			return head + "." + spelling + "." + attr
		}
		return head + "." + middle + "." + attr
	}
	return strings.Join(parts, ".")
}

func CmdConfig(ctx *Config, env platform.Env, cwd string) {
	for _, warning := range ModelShadowWarnings(ctx, env) {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: %s\n", warning)
	}
	row := func(key, value, source string) string {
		return padUTF16(key, 18) + " " + padUTF16(value, 30) + " " + source
	}
	lines := []string{row("KEY", "VALUE", "SOURCE")}
	for _, key := range ConfigScalarKeys {
		value, source := configListingValueSource(ctx, key, env, cwd)
		lines = append(lines, row(key, value, source))
	}
	dotted := configListingKeys(ctx, env, cwd)
	listedLanes := listedLaneKeys(ctx, dotted, env, cwd)
	for _, item := range dotted {
		lines = append(lines, row(item.name, Cfg(ctx, item.key, "", env), CfgSource(ctx, item.key, env)))
	}
	if LanesEnabled(ctx, env) {
		for _, lane := range LaneNames(ctx, env) {
			if !listedLanes[NormalizeKey(lane)] {
				value, source := presetLaneRolesRow(ctx, lane, env)
				lines = append(lines, row("lane."+lane+".roles", value, source))
			}
		}
	}
	layers := " (none)"
	if len(ctx.Sources) != 0 {
		layers = " " + strings.Join(ctx.Sources, " ")
	}
	lines = append(lines, "\nlayers read:"+layers)
	var userSel UserSelection
	if ctx != nil {
		userSel = ctx.User
	}
	userFile := UserConfigFiles(platform.Current(), env, userSel)
	lines = append(lines, "user file:    "+userFile)
	projectFile := ProjectConfigFileUsed(env, cwd)
	if projectFile == "" {
		// The listing names the one resolved project path even when no
		// readable file exists, so a broken or absent main path is named
		// instead of the worktree's copy.
		projectFile = ProjectConfigPath(env, cwd)
	}
	lines = append(lines, "project file: "+projectFile)
	sessionFile := SessionConfPath(ctx, env, cwd)
	if sessionFile == "" {
		sessionFile = "(no workspace here)"
	}
	lines = append(lines, "session file: "+sessionFile)
	fmt.Fprintln(platform.Stdout, strings.Join(lines, "\n"))
}

// configListingValueSource is one listing row's VALUE and SOURCE, computed in
// one place: the lane-derived max_workers case names "lanes" exactly as the
// listing does, and a lane with no configured key of its own shows the skill
// default's roles row, the same synthesized row the listing prints. The
// dry-run preview reads it too, so its previous.effective and
// previous.effective_source are the listing's projection, never a second
// one (F3, F6).
func configListingValueSource(ctx *Config, key string, env platform.Env, cwd string) (string, string) {
	if value, source, ok := presetLaneRolesValue(ctx, key, env, cwd); ok {
		return value, source
	}
	source := CfgSource(ctx, key, env)
	if key == "max_workers" && LanesEnabled(ctx, env) && !ConfigExplicit(ctx, key, env) {
		source = "lanes"
	}
	return ConfigScalarValue(ctx, key, env, cwd), source
}

// configListingKey is one dotted listing key with the name its row prints: the
// key's own spelling from the file, else its dotted name.
type configListingKey struct{ key, name string }

// configListingKeys is the listing's dotted keys in the frozen order: every
// dotted file key, plus the environment's dotted keys the files do not set.
func configListingKeys(ctx *Config, env platform.Env, cwd string) []configListingKey {
	dotted := map[string]bool{}
	for _, key := range ctx.Order {
		if isDottedNormalizedKey(key) {
			dotted[key] = true
		}
	}
	for name, value := range env {
		if !strings.HasPrefix(name, "SOHO_") || value == "" {
			continue
		}
		key := strings.ToLower(NormalizeKey(strings.TrimPrefix(name, "SOHO_")))
		if isDottedNormalizedKey(key) {
			dotted[key] = true
		}
	}
	keys := make([]string, 0, len(dotted))
	for key := range dotted {
		keys = append(keys, key)
	}
	textutil.SortUTF16(keys)
	out := make([]configListingKey, 0, len(keys))
	for _, key := range keys {
		name := ctx.Entries[key].Original
		if name == "" {
			name = DottedKeyName(key, ctx, env, cwd)
		}
		out = append(out, configListingKey{key: key, name: name})
	}
	return out
}

// presetLaneRolesRow is the listing's synthesized row for a lane that has no
// configured key: its roles come from the skill default.
func presetLaneRolesRow(ctx *Config, lane string, env platform.Env) (string, string) {
	return PresetLaneRoles(lane, PanesValue(ctx, env), PaneMode(ctx, env)), "skill default"
}

// listedLaneKeys is the set of lanes (normalized) that have a dotted key of
// their own among the listing keys, matched by the normalized key's dotted
// name, so a file that spells it lane_build_roles counts like
// lane.build.roles. The listing and the dry-run preview share it (review
// round 3, F2).
func listedLaneKeys(ctx *Config, keys []configListingKey, env platform.Env, cwd string) map[string]bool {
	listed := map[string]bool{}
	for _, item := range keys {
		parts := strings.Split(DottedKeyName(item.key, ctx, env, cwd), ".")
		if len(parts) == 3 && parts[0] == "lane" {
			listed[NormalizeKey(parts[1])] = true
		}
	}
	return listed
}

// presetLaneRolesValue answers the listing's synthesized row for a
// lane.<lane>.roles key: the lane must exist, lanes must be on and the lane
// must have no dotted key of its own (that is the listing's own rule for
// adding the row).
func presetLaneRolesValue(ctx *Config, key string, env platform.Env, cwd string) (string, string, bool) {
	if ctx == nil || !LanesEnabled(ctx, env) {
		return "", "", false
	}
	parts := strings.Split(DottedKeyName(key, ctx, env, cwd), ".")
	if len(parts) != 3 || parts[0] != "lane" || parts[2] != "roles" {
		return "", "", false
	}
	listed := listedLaneKeys(ctx, configListingKeys(ctx, env, cwd), env, cwd)
	for _, lane := range LaneNames(ctx, env) {
		if NormalizeKey(lane) != NormalizeKey(parts[1]) || listed[NormalizeKey(lane)] {
			continue
		}
		value, source := presetLaneRolesRow(ctx, lane, env)
		return value, source, true
	}
	return "", "", false
}

// ConfigScalarValue is the listing's VALUE column for one scalar key: the
// Cfg value over ctx and env, with effective state_dir and lane-derived
// max_workers special cases.
// CmdConfig and `soho config get` both read it, so the listing and the get
// command never diverge.
func ConfigScalarValue(ctx *Config, key string, env platform.Env, cwd string) string {
	if key == "max_workers" && LanesEnabled(ctx, env) && !ConfigExplicit(ctx, key, env) {
		return MaxWorkers(ctx, env)
	}
	fallback := ""
	switch key {
	case "dispatch_wake", "stop_hook":
		fallback = "on"
	case "wake_checkpoint_minutes":
		fallback = "30"
	}
	value := Cfg(ctx, key, fallback, env)
	if key == "state_dir" && CfgSource(ctx, key, env) == "defaults" {
		value = StateDirSetting(ctx, env, cwd)
	}
	return value
}

var ruleNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func isDottedNormalizedKey(key string) bool {
	return strings.HasPrefix(key, "args_") || strings.HasPrefix(key, "role_") || strings.HasPrefix(key, "model_") || strings.HasPrefix(key, "effort_") || strings.HasPrefix(key, "lane_") || strings.HasPrefix(key, "context_window_") || strings.HasPrefix(key, "background_patterns_") || strings.HasPrefix(key, "login_shell_") || strings.HasPrefix(key, "worker_messages_rules_")
}

func padUTF16(value string, width int) string {
	length := 0
	for _, r := range value {
		if r > 0xffff {
			length += 2
		} else {
			length++
		}
	}
	if length < width {
		return value + strings.Repeat(" ", width-length)
	}
	return value
}

func SplitPairArg(key, value string, sawValue bool, cmd string) (string, string, bool) {
	if sawValue || key == "" {
		return key, value, sawValue
	}
	if eq := strings.IndexByte(key, '='); eq > 0 {
		return key[:eq], key[eq+1:], true
	}
	if strings.IndexFunc(key, isJSWhitespace) >= 0 {
		platform.Die(fmt.Sprintf(`%s: '%s' arrived as one argument; pass the key and the value as two arguments or as key=value (zsh does not split "$var": use ${=var})`, cmd, key), 2)
	}
	return key, value, false
}

// configSetPlan is the parsed, validated shape shared by config set and
// its dry-run preview. Parsing resolves the destination but never writes it.
type configSetPlan struct {
	Key, Value, Where, Dest string
	DryRun, JSON            bool
}

// splitPairArgPlan is SplitPairArg's grammar without its Die: the preview
// needs the same message on stdout as JSON before the caller turns it into
// the same exit-2 diagnostic set has always printed.
func splitPairArgPlan(key, value string, sawValue bool) (string, string, bool, string) {
	if sawValue || key == "" {
		return key, value, sawValue, ""
	}
	if eq := strings.IndexByte(key, '='); eq > 0 {
		return key[:eq], key[eq+1:], true, ""
	}
	if strings.IndexFunc(key, isJSWhitespace) >= 0 {
		return key, value, false, fmt.Sprintf(`config set: '%s' arrived as one argument; pass the key and the value as two arguments or as key=value (zsh does not split "$var": use ${=var})`, key)
	}
	return key, value, false, ""
}

// configSetArgs is the argument-only shape of config set: the grammar shared
// by the command's parser and the read-only admission gate, before any key,
// value or destination validation.
type configSetArgs struct {
	Key, Value, Where string
	DryRun, JSON      bool
	SawValue          bool
	// Inline records the key=<value> spelling: it supplies the value even when
	// empty, so an empty inline assignment is refused with F1's message while
	// an explicit empty second argument keeps the base refusal.
	Inline        bool
	ScopeSeen     bool
	ScopeConflict bool
}

// scanConfigSetArgs walks argv with the one config set grammar. It returns a
// grammar error message (never a validation one): CmdConfigSet's parser and
// the read-only gate both classify the same shape through this function.
func scanConfigSetArgs(argv []string) (configSetArgs, string) {
	args := configSetArgs{Where: "project"}
	// A value may begin with hyphens (lane.review.args --add-dir /x): only an
	// argument before the key, or after a value that does not begin with a
	// hyphen, is an unknown option, and a "--" ends option parsing (--project
	// and --user included) for what follows. A preview flag counts only where
	// a preview flag can be: before the key, or once the value is known, so a
	// lone token after the key is the value even when it is "--dry-run" or
	// "--json" (F12).
	noOptions := false
	message := ""
	// A grammar error does not stop the walk: --dry-run and --json decide the
	// response mode wherever they appear, so an early return would render an
	// error for an invocation whose real mode is JSON (F7). The first error
	// wins; later tokens only fill the mode flags.
	for _, arg := range argv {
		if !noOptions && arg == "--" {
			noOptions = true
			continue
		}
		if !noOptions && (arg == "--project" || arg == "--user") {
			if args.ScopeSeen {
				args.ScopeConflict = true
			}
			args.ScopeSeen = true
			args.Where = strings.TrimPrefix(arg, "--")
			continue
		}
		if !noOptions && (arg == "--dry-run" || arg == "--json") && (args.Key == "" || args.SawValue) {
			if arg == "--dry-run" {
				args.DryRun = true
			} else {
				args.JSON = true
			}
			continue
		}
		if !noOptions && strings.HasPrefix(arg, "--") && (args.Key == "" || (args.SawValue && !strings.HasPrefix(args.Value, "-"))) {
			if message == "" {
				message = "config set: unknown option '" + arg + "'"
			}
			continue
		}
		if args.Key == "" {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				args.Key, args.Value = arg[:eq], arg[eq+1:]
				// An inline assignment supplies the value even when it is empty:
				// the tokens after it are options, never a replacement value (F1).
				args.SawValue = true
				args.Inline = true
			} else {
				args.Key = arg
			}
			continue
		}
		if !args.SawValue {
			args.Value, args.SawValue = arg, true
		} else if strings.HasPrefix(args.Value, "-") {
			args.Value += " " + arg
		} else if message == "" {
			message = "config set: unexpected argument '" + arg + "'"
		}
	}
	return args, message
}

// ConfigSetPreviewShape reports whether argv (the words after "config set")
// is the write-free preview form: the command's own grammar with --dry-run
// and no grammar error. The SOHO_NOWRITE gate admits exactly this shape, so
// the gate and the command can never disagree about what a preview is.
func ConfigSetPreviewShape(argv []string) bool {
	args, message := scanConfigSetArgs(argv)
	return message == "" && args.DryRun
}

// parseConfigSet is CmdConfigSet's argument grammar and validation, with no
// side effects. On failure it returns the partial key and value alongside
// the exact message the command prints, so text and --json errors agree.
func parseConfigSet(argv []string, env platform.Env, cwd string) (configSetPlan, string) {
	args, message := scanConfigSetArgs(argv)
	// The response mode is decided before any parse error: JSON on stdout only
	// for a real preview, --dry-run and --json both present wherever they
	// appear (F7). Every other invocation keeps stderr only.
	plan := configSetPlan{Key: args.Key, Value: args.Value, Where: args.Where, DryRun: args.DryRun, JSON: args.JSON && args.DryRun}
	fail := func(message string) (configSetPlan, string) {
		plan.Key, plan.Value = args.Key, args.Value
		return plan, message
	}
	if message != "" {
		return fail(message)
	}
	if args.ScopeConflict {
		// A second scope flag has no meaning and used to win silently; the
		// preview's JSON error is rendered like every other invalid input.
		return fail("config set: only one scope option (--project or --user) may be given")
	}
	if args.JSON && !args.DryRun {
		// --json belongs to the preview: without --dry-run this invocation
		// was and stays an unknown option on the writing command, reported on
		// stderr alone (F12: no JSON object on stdout).
		return fail("config set: unknown option '--json'")
	}
	key, value, sawValue, message := splitPairArgPlan(args.Key, args.Value, args.SawValue)
	if message != "" {
		return fail(message)
	}
	// inline is the key=<value> spelling of the scan, so an empty inline
	// assignment is told apart from an explicit empty second argument.
	inline := args.Inline
	if key == "" || !sawValue {
		return fail("usage: config set <key> <value> | <key>=<value> [--project|--user] (default --project; for this session only: soho session set)")
	}
	if value == "" && !configEmptyValueOk(key) {
		if inline {
			// An inline assignment that carries nothing is the usage error it
			// always was; the tokens after it stay options, so a following
			// flag never becomes the value (F1).
			return fail("usage: config set <key> <value> | <key>=<value> [--project|--user] (default --project; for this session only: soho session set)")
		}
		return fail("config set: empty value")
	}
	// SOH-870: a key that resolves into the worker.env family but is spelled
	// outside the family's own spelling is refused with the spawn's fixed
	// message, ahead of the name rule and the key gate, so it never falls
	// through to an "unknown key" message; the refused plan drops the value,
	// so the JSON error object stays value-free like the text form.
	if refusal := WorkerEnvSpellingRefusal(key); refusal != "" {
		refused, message := fail("config set: " + refusal)
		refused.Value = ""
		return refused, message
	}
	// SOH-860: the worker.env family's own rule speaks with its fixed
	// message, ahead of the key gate, so a malformed NAME and a reserved
	// name are told apart from an unknown key and from an invalid value;
	// the refusal names the key, never a value.
	if name, ok := WorkerEnvNameFromKey(key); ok {
		if refusal := WorkerEnvNameRefusal(name); refusal != "" {
			// SOH-860 F3: a refused worker.env key carries no value into
			// any output form. The JSON error object (CmdConfigSet)
			// prints plan.Value, so the refused plan drops it after the
			// parser filled it and the text, --json and --dry-run forms
			// all stay value-free.
			refused, message := fail("config set: " + refusal)
			refused.Value = ""
			return refused, message
		}
	}
	if !ConfigKeyOk(key) {
		return fail("config set: unknown key '" + key + "'")
	}
	if !ConfigValueOk(key, value, env, cwd) {
		if key == "opencode_tui_profile" {
			return fail("config set: " + launchprofile.ErrInvalidTUIProfile.Error())
		}
		if retired := RetiredKindRefusal(key, value); retired != "" {
			return fail("config set: " + retired)
		}
		// SOH-860 F3: the family's refusals carry no value in any form,
		// so an invalid value under a worker.env key names the key only.
		if _, family := WorkerEnvNameFromKey(key); family {
			refused, message := fail("config set: invalid value for " + key)
			refused.Value = ""
			return refused, message
		}
		return fail("config set: invalid value '" + value + "' for " + key)
	}
	// A queue key is read only from the user file, so that is where it goes;
	// in the project file it would look set and change nothing.
	if slices.Contains(queueMachineKeys, key) {
		if args.ScopeSeen && args.Where == "project" {
			return fail("config set: " + key + " is read only from the user file; leave --project out")
		}
		plan.Where = "user"
	}
	plan.Key, plan.Value = key, value
	plan.Dest = ConfigFileFor(plan.Where, env, cwd)
	// The project file lands where the project layer reads it
	// (ProjectConfigPath); refuse it inside the skill before MkdirAll/rewrite.
	// The guard sees the destination the writer resolves to — the lexical
	// directory plus the file's symlinks followed — so a config symlink into
	// the skill is refused even though its lexical path is outside (the F1
	// class). The user file stays valid from inside.
	if plan.Where == "project" {
		if skill, path := ProjectConfigSkillRefusal(env, cwd); skill != "" {
			return fail(StateInSkillMessage("config set", path, skill))
		}
	}
	return plan, ""
}

// configSetAppliesToRoles is the panel's "who is affected" projection: the
// lane's configured roles for a lane key, the named role for a role key.
func configSetAppliesToRoles(key string, ctx *Config, env platform.Env) []any {
	parts := strings.Split(key, ".")
	out := []any{}
	if len(parts) < 2 {
		return out
	}
	switch parts[0] {
	case "lane":
		for _, role := range SplitRoles(LaneRolesCSV(ctx, parts[1], env)) {
			out = append(out, role)
		}
	case "role":
		out = append(out, parts[1])
	}
	return out
}

// configValueShellToken renders key=value as the one argv token the preview's
// command is replayed with through a POSIX shell. A value holding only
// [A-Za-z0-9._/:@%+=,-] and not starting with "-" stays bare; everything
// else (spaces, quotes, $, a leading dash) is single-quoted, with each
// embedded single quote escaped for the shell.
func configValueShellToken(key, value string) string {
	token := key + "=" + value
	if value != "" && !strings.HasPrefix(value, "-") && strings.IndexFunc(token, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/:@%+=,-", r)
	}) < 0 {
		return token
	}
	return "'" + strings.ReplaceAll(token, "'", `'\''`) + "'"
}

// cmdConfigSetDryRun prints the write plan and nothing else: no MkdirAll, no
// rewrite and no file creation, including when the destination is absent.
func cmdConfigSetDryRun(plan configSetPlan, ctx *Config, env platform.Env, cwd string) {
	if !plan.JSON {
		fmt.Fprintf(platform.Stdout, "would set %s=%s in %s\n", plan.Key, plan.Value, plan.Dest)
		return
	}
	// previous.in_file keeps the parser's distinction: a present assignment
	// with an empty value is "", an absent one is null (F3).
	var inFile any
	if pairs, err := ReadConfigFilePairs(plan.Dest); err == nil {
		normalized := NormalizeKey(plan.Key)
		for _, pair := range pairs {
			if pair.Key == normalized {
				inFile = pair.Value
				break
			}
		}
	}
	normalized := NormalizeKey(plan.Key)
	effective, source := "", "builtin"
	if ctx != nil {
		effective, source = configListingValueSource(ctx, normalized, env, cwd)
	}
	fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O(
		"schema", 1,
		"key", plan.Key,
		"value", plan.Value,
		"scope", plan.Where,
		"file", plan.Dest,
		"command", "soho config set "+configValueShellToken(plan.Key, plan.Value)+" --"+plan.Where,
		"valid", true,
		"previous", jsonjs.O("in_file", inFile, "effective", effective, "effective_source", source),
		"applies_to_roles", configSetAppliesToRoles(plan.Key, ctx, env),
	)))
}

func CmdConfigSet(argv []string, ctx *Config, env platform.Env, cwd string) {
	plan, message := parseConfigSet(argv, env, cwd)
	if message != "" {
		if plan.JSON {
			fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O("schema", 1, "key", plan.Key, "value", plan.Value, "valid", false, "error", message)))
		}
		platform.Die(message, 2)
	}
	if plan.DryRun {
		cmdConfigSetDryRun(plan, ctx, env, cwd)
		return
	}
	// The destination is resolved once (symlinks followed) and reused for the
	// directory, the lock, the read, the change and the rename, so two names
	// for one file serialize on the file itself (F2). The path the user's
	// config names stays what the messages print.
	target := resolveConfigDestination(plan.Dest)
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		platform.Die(fmt.Sprintf("config set: could not rewrite %s (file left untouched)", plan.Dest), 4)
	}
	// The set holds the destination lock across its own read, change and
	// rename, the same lock config unset takes (F6).
	unlock := lockConfigDestination(target, "config set", plan.Dest)
	defer unlock()
	configWritePair(target, plan.Key, plan.Value, env, cwd, "config set", plan.Dest)
	fmt.Fprintf(platform.Stdout, "set %s=%s in %s\n", plan.Key, plan.Value, plan.Dest)
}

// resolveConfigDestination is the one destination config set and config unset
// act on: the file the atomic writer renames to, with every symlink on the way
// followed. A destination the platform cannot resolve is left as it is, so the
// ordinary read or write error names the path the user's config set.
func resolveConfigDestination(dest string) string {
	target, err := platform.WriteTarget(dest)
	if err != nil {
		return dest
	}
	return target
}

// lockConfigDestination takes the shared destination lock next to a config
// file. The exclusive-create file lock is the registries' lock helper, with
// its retry, stale and timeout rules, so config set and config unset
// serialize across processes as well as goroutines. lockPath is the resolved
// destination (the lock's identity); display is the path errors print, which
// defaults to lockPath.
func lockConfigDestination(lockPath, command string, display ...string) func() {
	shown := lockPath
	if len(display) > 0 && display[0] != "" {
		shown = display[0]
	}
	dir, name := filepath.Dir(lockPath), "."+filepath.Base(lockPath)+".lock"
	unlock, err := lockRegistry(dir, name, "config")
	if err != nil {
		platform.Die(fmt.Sprintf("%s: could not lock %s (file left untouched)", command, shown), 4)
	}
	return unlock
}

// splitRawLines splits raw file bytes into lines that each keep their own
// terminator: "\n" or "\r\n". A last line without a terminator stays
// without one, so concatenating the returned slices reproduces the input.
func splitRawLines(raw []byte) [][]byte {
	lines := make([][]byte, 0)
	for len(raw) > 0 {
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			lines = append(lines, raw[:i+1])
			raw = raw[i+1:]
			continue
		}
		lines = append(lines, raw)
		break
	}
	return lines
}

// configUnsetStillAppliesLine is the one stderr line `config unset` prints
// after removing key from the where layer when another layer still defines
// it (SOH-567): the value and layer that now apply, rendered exactly as
// the `soho config` listing renders the key (raw value, listing source),
// or "" when nothing else defines it. The environment wins over the file
// layers; among the files the highest layer naming the key wins, and an
// explicitly empty args key still counts as defining it because it blocks
// every layer below it.
func configUnsetStillAppliesLine(key, where string, env platform.Env, cwd string) string {
	normalized := NormalizeKey(key)
	// The queue reads its keys only from the user file: a value in another
	// layer applies to nothing.
	userOnly := slices.Contains(queueMachineKeys, normalized)
	if value := env.Get(configEnvName(normalized)); value != "" && !userOnly {
		return fmt.Sprintf("config unset: %s still applies from env: %s\n", key, value)
	}
	ctx := LoadConfig(env, cwd)
	for i := len(ctx.Layers) - 1; i >= 0; i-- {
		layer := ctx.Layers[i]
		if layer.Source == where || (userOnly && layer.Source != "user") {
			continue
		}
		entry, present := layer.Entries[normalized]
		if !present {
			continue
		}
		if entry.Value == "" && !configEmptyValueOk(key) {
			return ""
		}
		value, source := entry.Value, layer.Source
		for _, scalar := range ConfigScalarKeys {
			if scalar == normalized {
				value, source = configListingValueSource(&ctx, normalized, env, cwd)
				break
			}
		}
		return fmt.Sprintf("config unset: %s still applies from %s: %s\n", key, source, value)
	}
	return ""
}

// CmdConfigUnset removes exactly the key's assignment lines from the selected
// file. Every other byte — CRLF endings, comments, blank lines and a last
// line without a newline — is copied unchanged: the removed line takes only
// its own terminator with it (F5). The rewrite goes through the same atomic
// writer config set uses, under the same destination lock.
func CmdConfigUnset(argv []string, env platform.Env, cwd string) {
	key, where := "", "project"
	scopeSeen, conflict := false, false
	noOptions := false
	for _, arg := range argv {
		if !noOptions && arg == "--" {
			noOptions = true
			continue
		}
		if !noOptions && (arg == "--project" || arg == "--user") {
			if scopeSeen {
				conflict = true
			}
			scopeSeen = true
			where = strings.TrimPrefix(arg, "--")
			continue
		}
		if !noOptions && strings.HasPrefix(arg, "--") {
			platform.Die("config unset: unknown option '"+arg+"'", 2)
		}
		if key == "" {
			key = arg
			continue
		}
		platform.Die("config unset: unexpected argument '"+arg+"'", 2)
	}
	if conflict {
		platform.Die("config unset: only one scope option (--project or --user) may be given", 2)
	}
	if key == "" {
		platform.Die("usage: config unset <key> [--project|--user] (default --project)", 2)
	}
	if refusal := WorkerEnvSpellingRefusal(key); refusal != "" {
		platform.Die("config unset: "+refusal, 2)
	}
	if !ConfigKeyOk(key) {
		platform.Die("config unset: unknown key '"+key+"'", 2)
	}
	// The queue keys live in the user file, as in config set; --project still
	// takes one out of a project file that has it.
	if !scopeSeen && slices.Contains(queueMachineKeys, key) {
		where = "user"
	}
	file := ConfigFileFor(where, env, cwd)
	// The project destination carries the same guard as config set, before
	// any project file is touched (F7): the guard sees the destination the
	// writer resolves to — the lexical directory plus the file's symlinks
	// followed — so a config symlink into the skill is refused here too; the
	// user file stays valid from inside the skill.
	if where == "project" {
		if skill, path := ProjectConfigSkillRefusal(env, cwd); skill != "" {
			platform.Die(StateInSkillMessage("config unset", path, skill), 2)
		}
	}
	// A genuinely missing file is a no-op; any other read failure is an I/O
	// error, never a false "not set" (F8).
	if _, err := os.Stat(file); err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(platform.Stdout, "not set in %s\n", file)
			return
		}
		platform.Die(fmt.Sprintf("config unset: could not rewrite %s (file left untouched)", file), 4)
	}
	// The resolved destination is the lock's identity, the file read, changed
	// and renamed, so a project and a user config that are two links to one
	// file serialize on that file (F2). Messages keep the user's path.
	target := resolveConfigDestination(file)
	unlock := lockConfigDestination(target, "config unset", file)
	defer unlock()
	raw, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(platform.Stdout, "not set in %s\n", file)
			return
		}
		platform.Die(fmt.Sprintf("config unset: could not rewrite %s (file left untouched)", file), 4)
	}
	normalized := NormalizeKey(key)
	kept := make([]byte, 0, len(raw))
	removed := false
	for _, rawLine := range splitRawLines(raw) {
		line := strings.TrimSuffix(platform.DecodeText(rawLine), "\n")
		body, _, _ := strings.Cut(line, "#")
		stripped := trimJSWhitespace(body)
		if stripped != "" && !strings.HasPrefix(stripped, "#") {
			if eq := strings.IndexByte(stripped, '='); eq >= 0 && NormalizeKey(trimJSWhitespace(stripped[:eq])) == normalized {
				removed = true
				continue
			}
		}
		kept = append(kept, rawLine...)
	}
	if !removed {
		fmt.Fprintf(platform.Stdout, "not set in %s\n", file)
		return
	}
	if err := writeConfigAtomic(target, string(kept)); err != nil {
		platform.Die(fmt.Sprintf("config unset: could not rewrite %s (file left untouched)", file), 4)
	}
	fmt.Fprintf(platform.Stdout, "unset %s in %s\n", key, file)
	if line := configUnsetStillAppliesLine(key, where, env, cwd); line != "" {
		fmt.Fprint(platform.Stderr, line)
	}
}

// LoadLocalConfigReadOnly loads the configuration a caller resolves its
// state directory with when the caller is the local checkout and not a
// foreign project: the same layer files, in the same order and with the same
// parser as LoadConfigFor (defaults, the environment's user file, the project
// file and the session file of the caller's workspace), with one difference —
// the defaults layer never materializes or repairs the skill, so a read from
// a checkout without an installed skill answers instead of dying at the skill
// lookup (the embedded config.defaults is used when no skill source exists).
//
// A config file that is a symlink to a regular file is read, as the ordinary
// loader reads it. A missing file is an ordinary empty layer. A layer path
// that exists and cannot be read — a symlink whose target is gone, a symlink
// to a directory, a FIFO or another non-regular file, an unreadable file — is
// returned as an error, so that a caller resolving a state directory fails
// instead of silently resolving it from the lower layers.
//
// The load writes nothing: no file, directory, lock, cache entry or
// environment value, and the defaults read is the read-only skill lookup.
func LoadLocalConfigReadOnly(env platform.Env, cwd string) (Config, error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	ctx := Config{Entries: make(map[string]ConfigEntry), Order: make([]string, 0), Sources: make([]string, 0, 4)}
	loadReadOnlyDefaults(&ctx, env, nil)
	loadLocalConfigLayer(&ctx, EffectiveUserConfigFile(platform.Current(), env, UserSelection{}), "user")
	if file := localProjectConfigFile(env, cwd); file != "" {
		loadLocalConfigLayer(&ctx, file, "project")
	}
	// The session layer sits above the three base layers it reads its own
	// location from, exactly the layer LoadConfigFor reads through
	// SessionConfPath; its state_dir may redirect the state root afterwards.
	if file := SessionConfPath(&ctx, env, cwd); file != "" {
		loadLocalConfigLayer(&ctx, file, "session")
	}
	return ctx, localConfigReadError(ctx)
}

// localProjectConfigFile names the project layer with the preference
// ProjectConfigPath applies: inside a linked worktree the main checkout's
// .agents/soho.conf when its path is present, else the worktree's own copy;
// outside a worktree the checkout's own file. An entry of any kind, or a
// lookup that failed for another reason (an unsearchable .agents, EACCES), is
// returned so that the layer reads it or reports it as unreadable, instead of
// the state directory being taken silently from another root's configuration.
// "" means no candidate exists.
func localProjectConfigFile(env platform.Env, cwd string) string {
	file := ProjectConfigPath(env, cwd)
	if pathExists(file) {
		return file
	}
	return ""
}

// loadLocalConfigLayer records one layer of the local read-only load with
// loadConfigFile's parser, and with one deliberate difference: a path that
// exists and cannot be read is the layer's ReadError rather than a missing
// layer. It applies the same kind rule as projectConfigProblem — a symlink to
// a regular file is read, a symlink to a directory or to a missing target is
// not a regular file. A symlink whose target is gone is inspected with Lstat
// because the read reports it as os.IsNotExist.
func loadLocalConfigLayer(ctx *Config, file, label string) {
	if file == "" {
		return
	}
	if absolute, err := filepath.Abs(file); err == nil {
		file = absolute
	}
	record := ConfigLayer{Source: label, File: file, Entries: make(map[string]ConfigEntry)}
	info, err := os.Stat(file)
	switch {
	case err != nil && !os.IsNotExist(err):
		record.ReadError = err
	case err != nil:
		if _, entryErr := os.Lstat(file); entryErr == nil {
			record.ReadError = fmt.Errorf("read %s: %v", file, err)
		}
	case !info.Mode().IsRegular():
		record.ReadError = fmt.Errorf("read %s: not a regular file", file)
	default:
		raw, readErr := platform.ReadTextFile(file)
		if readErr != nil {
			record.ReadError = readErr
			break
		}
		ctx.Sources = append(ctx.Sources, label)
		applyConfigText(raw, &record, ctx)
	}
	ctx.Layers = append(ctx.Layers, record)
}

// localConfigReadError reports the first layer of the local read-only load
// that exists and could not be read. An empty layer (missing file) is not an
// error.
func localConfigReadError(ctx Config) error {
	for _, layer := range ctx.Layers {
		if layer.ReadError != nil {
			return fmt.Errorf("%s configuration layer %s: %v", layer.Source, layer.File, layer.ReadError)
		}
	}
	return nil
}
