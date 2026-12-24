package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

const rosterHeader = "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n"

var currentFrictionCommand string

func SetFrictionCommand(command string) { currentFrictionCommand = command }

func NowStamp(t time.Time) string { return t.Format("20060102T150405") }
func NowISO(t time.Time) string   { return t.Format("2006-01-02T15:04:05") }

// FrictionISO renders a friction.log timestamp in UTC with the Z suffix. The
// legacy zone-less lines keep meaning local time on read, so a new line must
// not depend on the host's zone for a --since comparison to be unambiguous.
func FrictionISO(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func FrictionSafe(value string) string {
	var out strings.Builder
	separator := false
	for _, r := range value {
		if r == '\r' || r == '\n' || r == '\t' {
			if !separator {
				out.WriteByte(' ')
			}
			separator = true
			continue
		}
		separator = false
		out.WriteRune(r)
	}
	return out.String()
}

func frictionLog(file, fallbackCommand, level, message string) {
	if file == "" {
		return
	}
	command := currentFrictionCommand
	if command == "" {
		command = fallbackCommand
	}
	if command == "" {
		command = "?"
	}
	line := fmt.Sprintf("%s\t%s\t%s\t%s\n", FrictionISO(platform.Now()), level, FrictionSafe(command), FrictionSafe(message))
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

// WarnOnce invokes warn once per session state directory and key. If the
// directory cannot be marked, it invokes warn each time. Admission-only
// checks never resolve the state directory or invoke warn.
func WarnOnce(key string, stateDir func() string, env platform.Env, admissionOnly bool, warn func()) {
	if admissionOnly {
		return
	}
	sd := stateDir()
	if info, err := os.Stat(sd); err == nil && info.IsDir() && !Nowrite(env) {
		dir := filepath.Join(sd, "warned")
		if os.MkdirAll(dir, 0o700) == nil {
			sum := sha256.Sum256([]byte(key))
			f, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(sum[:8])), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil && os.IsExist(err) {
				return
			}
			if err == nil {
				_ = f.Close()
			}
		}
	}
	warn()
}

func Warn(message, logFile string, fallbackCommand ...string) {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: %s\n", message)
	legacyCommand := ""
	if len(fallbackCommand) > 0 {
		legacyCommand = fallbackCommand[0]
	}
	frictionLog(logFile, legacyCommand, "warning", message)
}

func DieFriction(message string, code int, _, _ string) {
	platform.DieFriction(message, code)
}

func RecordFrictionError(message string, code int, logFile string, fallbackCommand ...string) {
	legacyCommand := ""
	if len(fallbackCommand) > 0 {
		legacyCommand = fallbackCommand[0]
	}
	frictionLog(logFile, legacyCommand, fmt.Sprintf("error(exit %d)", code), message)
}

func WorkspaceID(ctx *Config, env platform.Env, cwd string) string {
	svc := backend.New(env)
	if id := svc.Runtime.Caller().WorkspaceID; id != "" {
		return id
	}
	if env.Get("SOHO_TRANSPORT") == "hc" {
		// hc has no pane current: the workspace is the session, and when it
		// cannot be resolved the process dies here with the hc message,
		// never a Herdr error (DJA-604 stage 2b).
		if svc.Runtime.Caller().Inside {
			platform.Die("transport=hc: the caller terminal's soho session could not be read (hc get failed for HC_TERMINAL_ID); check that hc is reachable", 2)
		}
		platform.Die("transport=hc: not inside an hc terminal (HC_TERMINAL_ID is not set); run soho from a terminal started with hc", 2)
	}
	rep := svc.Legacy.PaneCurrentRaw(nil, transport.Call{Timeout: 30 * time.Second})
	if rep.Process.NotFound {
		platform.Die("herdr CLI not found in PATH", 2)
	}
	if rep.Process.Status == nil || *rep.Process.Status != 0 {
		if rep.Process.Stdout != "" {
			_, _ = platform.Stdout.Write([]byte(rep.Process.Stdout))
		}
		if rep.Process.Stderr != "" {
			_, _ = platform.Stderr.Write([]byte(rep.Process.Stderr))
		}
		code := 1
		if rep.Process.Status != nil {
			code = *rep.Process.Status
		}
		platform.Die("", code)
	}
	v, err := jsonjs.Parse([]byte(rep.Value))
	if err != nil {
		platform.Die("", 2)
	}
	root, ok := v.(*jsonjs.Object)
	if !ok {
		platform.Die("herdr pane current returned a non-object result", 2)
	}
	result, _ := root.Get("result")
	resultObject, ok := result.(*jsonjs.Object)
	if !ok {
		platform.Die("herdr pane current returned a non-object result", 2)
	}
	pane, _ := resultObject.Get("pane")
	paneObject, ok := pane.(*jsonjs.Object)
	if !ok {
		platform.Die("herdr pane current returned a non-object pane", 2)
	}
	id, ok := paneObject.Get("workspace_id")
	if !ok || id == nil {
		return "null"
	}
	if s, ok := id.(string); ok {
		return s
	}
	switch id.(type) {
	case *jsonjs.Object, []any:
		platform.Die("herdr pane current returned an unsupported workspace_id type", 2)
	}
	return jsString(id)
}

func jsString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			if item != nil {
				parts[i] = jsString(item)
			}
		}
		return strings.Join(parts, ",")
	case *jsonjs.Object:
		return "[object Object]"
	default:
		return jsonjs.Stringify(value)
	}
}

func StateDirPath(ctx *Config, env platform.Env, cwd string) string {
	defer statePathRecover()
	return filepath.Join(StateRoot(ctx, env, cwd), WorkspaceID(ctx, env, cwd))
}

func statePathRecover() {
	if value := recover(); value != nil {
		if err, ok := value.(*os.PathError); ok {
			platform.DieFriction(err.Error(), 4)
		}
		panic(value)
	}
}

// FormerStateRefusal returns the exact diagnostic when a former state dir
// still waits for setup, without touching state. Ordinary state acquisition
// and local init share it so a refusal keeps the same message and code.
func FormerStateRefusal(ctx *Config, env platform.Env, cwd string) string {
	if former, target, waiting := FormerStateWaiting(ctx, env, cwd); waiting {
		return fmt.Sprintf("the former state dir '%s' is waiting for 'soho setup': run 'soho setup' first; it moves it to '%s' (nothing was written)", former, target)
	}
	return ""
}

// StateAdmissionRefusal returns the exact diagnostic for a state path that
// cannot be opened yet, without creating or changing state.
func StateAdmissionRefusal(ctx *Config, env platform.Env, cwd string) string {
	if skill := StateInSkill(ctx, env, cwd); skill != "" {
		return fmt.Sprintf("the state dir '%s' would be inside the soho skill ('%s'); run soho from the project's directory (nothing was written)", StateRootPath(ctx, env, cwd), skill)
	}
	return FormerStateRefusal(ctx, env, cwd)
}

// StateDir decides with StateInSkill and FormerStateWaiting — both use only
// StateRootPath — before touching StateDirPath/StateRoot/WorkspaceID, so a
// refusal leaves no side effect (no .gitignore append, no pane current, no
// mkdir). The paths named in the messages are the state root and the
// former/target dirs, not the full state dir.
func stateDirRefuse(ctx *Config, env platform.Env, cwd string) {
	if !Nowrite(env) {
		if message := StateAdmissionRefusal(ctx, env, cwd); message != "" {
			platform.Die(message, 2)
		}
	}
}

// StateDirExisting resolves hc state without creating it; legacy initializes it.
func StateDirExisting(ctx *Config, env platform.Env, cwd string) (string, bool) {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return StateDir(ctx, env, cwd), true
	}
	stateDirRefuse(ctx, env, cwd)
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	dir := StateDirPath(ctx, readEnv, cwd)
	info, err := os.Stat(dir)
	if err != nil && !os.IsNotExist(err) {
		platform.DieFriction(err.Error(), 4)
	}
	// Something at the path that Stat did not see: either a directory
	// another soho command created since (state exists now), or an entry
	// Stat cannot follow (a dangling symlink), where StateDir's mkdir fails
	// with EEXIST, so this does too.
	if os.IsNotExist(err) {
		if _, lerr := os.Lstat(dir); lerr == nil {
			if again, serr := os.Stat(dir); serr == nil && again.IsDir() {
				return dir, true
			}
			platform.DieFriction((&os.PathError{Op: "mkdir", Path: dir, Err: syscall.EEXIST}).Error(), 4)
		}
	}
	if err == nil && !info.IsDir() {
		platform.DieFriction((&os.PathError{Op: "mkdir", Path: filepath.Join(dir, "briefs"), Err: syscall.ENOTDIR}).Error(), 4)
	}
	return dir, err == nil
}

func StateDir(ctx *Config, env platform.Env, cwd string) string {
	stateDirRefuse(ctx, env, cwd)
	dir := StateDirPath(ctx, env, cwd)
	return initializeStateDir(dir, env)
}

// StateDirInitExisting preserves initialization for an already resolved directory.
func StateDirInitExisting(ctx *Config, env platform.Env, cwd, dir string) string {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return dir
	}
	defer statePathRecover()
	if !Nowrite(env) {
		StateRoot(ctx, env, cwd)
	}
	return initializeStateDir(dir, env)
}

func initializeStateDir(dir string, env platform.Env) string {
	if Nowrite(env) {
		return dir
	}
	for _, name := range []string{"briefs", "reports", "wait"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o777); err != nil {
			platform.DieFriction(err.Error(), 4)
		}
	}
	roster := filepath.Join(dir, "agents.tsv")
	if _, err := os.Stat(roster); os.IsNotExist(err) {
		if err := os.WriteFile(roster, []byte(rosterHeader), 0o666); err != nil {
			platform.DieFriction(err.Error(), 4)
		}
	}
	return dir
}

func tsvLines(dir string) []string {
	raw, err := platform.ReadTextFile(filepath.Join(dir, "agents.tsv"))
	if err != nil {
		return []string{}
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// rosterDataRows is the shared comment filter of the roster read: the
// normal reader and the bounded inspection reader keep one grammar.
func rosterDataRows(lines []string) []string {
	out := []string{}
	for _, line := range lines {
		if !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// rosterSelectLast is the shared roster selection: the LAST data row
// whose name column equals name ("" when none), exactly what the normal
// reader has always returned.
func rosterSelectLast(rows []string, name string) string {
	if index, ok := rosterLastIndices(rows)[name]; ok {
		return rows[index]
	}
	return ""
}

func rosterLastIndices(rows []string) map[string]int {
	indices := make(map[string]int, len(rows))
	for index, line := range rows {
		name, _, _ := strings.Cut(line, "\t")
		indices[name] = index
	}
	return indices
}

func RosterRows(dir string) []string {
	return rosterDataRows(tsvLines(dir))
}

func RosterLine(dir, name string) string {
	return rosterSelectLast(RosterRows(dir), name)
}

func WithRosterLock(dir string, fn func()) {
	lock := filepath.Join(dir, "agents.lock")
	tries := 0
	for {
		err := os.Mkdir(lock, 0o700)
		if err == nil {
			break
		}
		removed := false
		if info, statErr := os.Lstat(lock); statErr == nil && platform.Now().Sub(info.ModTime()) > time.Minute && info.IsDir() {
			if os.Remove(lock) == nil {
				removed = true
			}
		}
		if removed {
			continue
		}
		tries++
		if tries >= 200 {
			platform.DieFriction(fmt.Sprintf("roster lock %s held for too long; remove it if no soho command is running", lock), 4)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer func() { _ = os.Remove(lock) }()
	fn()
}

// RosterE2EPort reads the optional trailing column without changing old rows.
func RosterE2EPort(fields []string) string {
	if len(fields) <= 16 {
		return ""
	}
	port, err := strconv.Atoi(fields[16])
	if err != nil || port < 1024 || port > 65535 {
		return ""
	}
	return strconv.Itoa(port)
}

func RosterAppend(dir string, fields []string) {
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		additions := []string{}
		// Append a schema comment rather than rewrite any existing row/header.
		// Off-mode keeps the original bytes and column count exactly.
		if RosterE2EPort(fields) != "" {
			hasHeader, hasPortHeader := false, false
			for _, line := range lines {
				if strings.HasPrefix(line, renamePrefix) {
					continue
				}
				if strings.HasPrefix(line, "#") {
					hasHeader = true
					if strings.HasSuffix(line, "\te2e_port") {
						hasPortHeader = true
					}
				}
			}
			if hasHeader && !hasPortHeader {
				additions = append(additions, "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tburst\targs\teffort\tmcp\te2e_port")
			}
		}
		// Only a recreation touching syntactically valid history needs an
		// invalidation. Include stale tuples too, so recreating an identical
		// pane/stamp cannot revive a previously stale mapping.
		invalidations := []string{}
		invalidNames := []string{}
		seenInvalidation := map[string]bool{}
		if len(fields) > 0 {
			for _, r := range parseRenames(lines) {
				name := ""
				if r.From == fields[0] || r.To == fields[0] {
					name = fields[0]
				}
				if len(fields) > 1 && fields[1] == r.Pane {
					name = r.To
				}
				if name != "" && !seenInvalidation[name] {
					seenInvalidation[name] = true
					invalidNames = append(invalidNames, name)
					invalidations = append(invalidations, renameLine(renameRecord{Version: 1, Invalidate: name}))
				}
			}
		}
		additions = append(additions, strings.Join(fields, "\t"))
		if len(invalidations) > 0 {
			size := 0
			for _, line := range invalidations {
				size += len(line) + 1
			}
			for _, line := range lines {
				if strings.HasPrefix(line, renamePrefix) {
					size += len(line) + 1
				}
			}
			if size > renameMetadataLimit {
				// Only relevant, already near-limit metadata takes the existing
				// atomic rewrite path. Ordinary appends never rewrite bytes.
				atomicRoster(filepath.Join(dir, "agents.tsv"), append(compactRenames(lines, invalidNames...), additions...))
				return
			}
			additions = append(invalidations, additions...)
		}
		f, err := os.OpenFile(filepath.Join(dir, "agents.tsv"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
		if err != nil {
			panic(err)
		}
		_, err = f.WriteString(strings.Join(additions, "\n") + "\n")
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			panic(err)
		}
	})
}

func atomicRoster(file string, lines []string) {
	lines = compactRenames(lines)
	content := ""
	if len(lines) != 0 {
		content = strings.Join(lines, "\n") + "\n"
	}
	if err := platform.AtomicWrite(file, content); err != nil {
		panic(err)
	}
}

func RosterRemove(dir, name string) {
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.Split(line, "\t")[0] != name {
				out = append(out, line)
			}
		}
		atomicRoster(filepath.Join(dir, "agents.tsv"), compactRenames(out, name))
	})
}

func RosterSetRole(dir, name, role string) {
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		for i, line := range lines {
			f := strings.Split(line, "\t")
			if f[0] != name {
				continue
			}
			previous := ""
			if len(f) > 3 {
				previous = f[3]
			}
			history := ""
			if len(f) >= 11 {
				history = f[10]
			}
			if history == "" {
				history = previous
			} else if !contains(strings.Split(history, ","), previous) {
				history += "," + previous
			}
			if previous != role {
				if history == "" {
					history = role
				} else {
					history += "," + role
				}
			}
			for len(f) < 11 {
				f = append(f, "")
			}
			f[3], f[10] = role, history
			lines[i] = strings.Join(f, "\t")
		}
		atomicRoster(filepath.Join(dir, "agents.tsv"), lines)
	})
}

// RosterSetModel writes a pi worker's verified model (column 9) and the
// thinking level its footer shows (column 15) in one locked write. Rows older
// than that column are expanded without touching any other field.
func RosterSetModel(dir, name, model, effort string) {
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		for i, line := range lines {
			f := strings.Split(line, "\t")
			if f[0] != name {
				continue
			}
			for len(f) < 15 {
				f = append(f, "")
			}
			f[8], f[14] = model, effort
			lines[i] = strings.Join(f, "\t")
		}
		atomicRoster(filepath.Join(dir, "agents.tsv"), lines)
	})
}

func RosterReplacePane(dir, oldPane, newPane string) {
	if oldPane == newPane || newPane == "" {
		return
	}
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		for i, line := range lines {
			f := strings.Split(line, "\t")
			if len(f) > 1 && f[1] == oldPane {
				f[1] = newPane
			}
			lines[i] = strings.Join(f, "\t")
		}
		atomicRoster(filepath.Join(dir, "agents.tsv"), lines)
	})
}

func LastReportPath(dir, agent string) string { return filepath.Join(dir, "last-report-"+agent) }
func LastReport(dir, agent string) string {
	// The marker is a regular file only, opened without blocking: a FIFO
	// planted at its path reads as no marker instead of holding the reader.
	raw, err := platform.ReadRegularTextFile(LastReportPath(dir, agent))
	if err != nil {
		return ""
	}
	return strings.TrimRight(raw, "\n")
}

// ChildGuardConfig reads only the configuration layers preceding session state.
// It neither resolves a session nor initializes state.
func ChildGuardConfig(env platform.Env, cwd string) Config {
	ctx := Config{Entries: make(map[string]ConfigEntry)}
	if dir, _ := platform.SkillDirSourceOrEmpty(env); dir != "" {
		loadConfigFile(filepath.Join(dir, "config.defaults"), "defaults", &ctx)
	}
	loadConfigFile(EffectiveUserConfigFile(platform.Current(), env, UserSelection{}), "user", &ctx)
	if file := ProjectConfigFileUsed(env, cwd); file != "" {
		loadConfigFile(file, "project", &ctx)
	}
	return ctx
}

// StateDirForRead resolves the state dir for a passive reader — the update
// notice of doctor and init — with no side effect: no mkdir, no .gitignore
// append (the path resolves over a read-only environment clone), and nothing
// created on refusal. The same admissions as stateDirRefuse apply (a state dir
// inside the installed skill and a former state dir waiting for the setup
// move), and the directory must already exist. "" means the reader has no
// admitted state dir and must stay silent: a reader can never create protected
// state or block the setup migration.
func StateDirForRead(ctx *Config, env platform.Env, cwd string) (dir string) {
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); !ok {
				panic(value)
			}
			dir = ""
		}
	}()
	if StateInSkill(ctx, env, cwd) != "" {
		return ""
	}
	if _, _, waiting := FormerStateWaiting(ctx, env, cwd); waiting {
		return ""
	}
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	path := StateDirPath(ctx, readEnv, cwd)
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return ""
	}
	return path
}

// effortEffectiveColumn is the roster column SOH-784 added after the
// config-dir column 21: the verified effective effort of a worker, written by
// a fresh pi spawn footer check and refreshed by model-set. A row that lacks
// the column reads as empty.
const effortEffectiveColumn = 22

// RosterEffortEffective reads the verified effective effort column of a
// roster row; a row without the column reads as empty.
func RosterEffortEffective(fields []string) string {
	if len(fields) <= effortEffectiveColumn {
		return ""
	}
	return fields[effortEffectiveColumn]
}

// RosterRecordEffortEffective writes the verified effective effort of one
// worker in one locked write, expanding the row to the column when it is
// missing (SOH-784: the fresh spawn path records the footer level on the row
// it just appended). Rows older than that column keep every other field.
func RosterRecordEffortEffective(dir, name, effort string) {
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		for i, line := range lines {
			f := strings.Split(line, "\t")
			if f[0] != name {
				continue
			}
			for len(f) <= effortEffectiveColumn {
				f = append(f, "")
			}
			f[effortEffectiveColumn] = effort
			lines[i] = strings.Join(f, "\t")
		}
		atomicRoster(filepath.Join(dir, "agents.tsv"), lines)
	})
}

// RosterUpdateEffortEffective refreshes the verified effective effort of one
// worker in one locked write, only on rows that already carry the column
// (SOH-784: model-set refreshes a recorded row). A row without the column
// keeps its width and reads as empty. An empty column only holds the place of
// the account column after it (SOH-997) and stays empty.
func RosterUpdateEffortEffective(dir, name, effort string) {
	WithRosterLock(dir, func() {
		lines := mustRosterLinesForWrite(dir)
		for i, line := range lines {
			f := strings.Split(line, "\t")
			if f[0] != name || RosterEffortEffective(f) == "" {
				continue
			}
			f[effortEffectiveColumn] = effort
			lines[i] = strings.Join(f, "\t")
		}
		atomicRoster(filepath.Join(dir, "agents.tsv"), lines)
	})
}
