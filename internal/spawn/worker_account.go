package spawn

// SOH-997: the roster row says which account folders a worker was opened with,
// so a later spawn, dispatch, release, send or reopen uses the account of the
// worker and not the one of whoever calls. Only the variables of
// workerAccountVariables are ever written: worker.env and --env-from can carry
// keys and tokens, and nothing else of them reaches the row.

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	accountColumn = 23 // After the effective effort column 22.
	accountPrefix = "account:v1:"

	// accountValueLimit is the longest folder the row keeps. A longer value
	// is recorded as set, without the value.
	accountValueLimit = 4096
)

// workerAccountVariables lists the variables that choose the account of an
// assistant or the folder of its state, with the kinds that read each one. No
// kinds means every kind. standard is the folder below the home that the
// assistant uses without the variable. Claude has none here: it keeps its
// account file beside ~/.claude without the variable and inside the folder
// with it, so ~/.claude given in full is another account. The one of fx is not
// known to soho.
var workerAccountVariables = []struct {
	name     string
	kinds    []string
	standard string
}{
	{"CLAUDE_CONFIG_DIR", []string{"claude"}, ""},
	{"CODEX_HOME", []string{"codex"}, ".codex"},
	{"PI_CODING_AGENT_DIR", []string{"pi", "omp"}, ".pi/agent"},
	{"COPILOT_HOME", []string{"copilot"}, ".copilot"},
	{"FX_HOME", []string{"fx"}, ""},
	{"GROK_HOME", []string{"grok"}, ".grok"},
	{"XDG_CONFIG_HOME", []string{"opencode", "crush"}, ".config"},
	{"XDG_DATA_HOME", []string{"opencode", "crush"}, ".local/share"},
	{"XDG_STATE_HOME", []string{"opencode"}, ".local/state"},
	{"HOME", nil, "."},
	{"USERPROFILE", nil, "."},
}

// accountVariablesOf names the variables that a worker of kind reads.
func accountVariablesOf(kind string) []string {
	var names []string
	for _, variable := range workerAccountVariables {
		if variable.kinds == nil || slices.Contains(variable.kinds, kind) {
			names = append(names, variable.name)
		}
	}
	return names
}

type accountState int

const (
	// accountOpen: no channel sent the variable and soho does not know what the
	// worker got. The login shell may set it, and HOME is the one of Core.
	accountOpen       accountState = iota
	accountFolder                  // a channel sent the recorded folder
	accountAbsent                  // nothing sent it, or --env-drop removed it
	accountUnrecorded              // a channel sent a value the row does not keep
)

type accountEntry struct {
	state  accountState
	folder string
}

// WorkerAccount is the account field of one roster row. The zero value is a
// row without the field: the account is not known.
type WorkerAccount struct {
	known   bool
	entries map[string]accountEntry
}

// Chosen reports whether a channel chose an account folder for the worker.
func (a WorkerAccount) Chosen() bool {
	for _, entry := range a.entries {
		if entry.state != accountAbsent {
			return true
		}
	}
	return false
}

var errStoredAccount = errors.New("invalid stored worker account")

// encode writes the field: the prefix, then one item for each variable that
// soho knows about, in the order of the list. NAME=<folder> escapes the
// folder, NAME- says that the worker started without the variable and NAME?
// that it was set to a value that is not kept.
func (a WorkerAccount) encode() string {
	var items []string
	for _, variable := range workerAccountVariables {
		switch entry := a.entries[variable.name]; entry.state {
		case accountFolder:
			items = append(items, variable.name+"="+url.QueryEscape(entry.folder))
		case accountAbsent:
			items = append(items, variable.name+"-")
		case accountUnrecorded:
			items = append(items, variable.name+"?")
		}
	}
	return accountPrefix + strings.Join(items, ",")
}

// RosterWorkerAccount reads the account field of a roster row. A row without
// it, from an older soho or the legacy transport, gives the zero value.
func RosterWorkerAccount(fields []string) (WorkerAccount, error) {
	marker := fieldAt(fields, accountColumn)
	if marker == "" {
		return WorkerAccount{}, nil
	}
	raw, ok := strings.CutPrefix(marker, accountPrefix)
	if !ok {
		return WorkerAccount{}, errStoredAccount
	}
	account := WorkerAccount{known: true, entries: map[string]accountEntry{}}
	if raw != "" {
		for _, item := range strings.Split(raw, ",") {
			if name, escaped, found := strings.Cut(item, "="); found {
				folder, err := url.QueryUnescape(escaped)
				if err != nil || !accountFolderKept(folder) {
					return WorkerAccount{}, errStoredAccount
				}
				account.entries[name] = accountEntry{accountFolder, folder}
			} else if name, dropped := strings.CutSuffix(item, "-"); dropped {
				account.entries[name] = accountEntry{state: accountAbsent}
			} else if name, set := strings.CutSuffix(item, "?"); set {
				account.entries[name] = accountEntry{state: accountUnrecorded}
			}
		}
	}
	// An unknown name, a repeated one, another order or another spelling does
	// not come back the same.
	if account.encode() != marker {
		return WorkerAccount{}, errStoredAccount
	}
	return account, nil
}

func accountFolderKept(folder string) bool {
	return filepath.IsAbs(folder) && len(folder) <= accountValueLimit && !strings.ContainsRune(folder, 0)
}

// accountNames is values with the names of the list in their own spelling. On
// Windows a name has no case, so worker.env.codex_home is CODEX_HOME there.
func accountNames[M ~map[string]string](values M, goos string) M {
	if goos != "win32" {
		return values
	}
	out := make(M, len(values))
	for name, value := range values {
		out[name] = value
	}
	for _, variable := range workerAccountVariables {
		for name, value := range values {
			if name != variable.name && strings.EqualFold(name, variable.name) {
				delete(out, name)
				if _, exact := values[variable.name]; !exact {
					out[variable.name] = value
				}
			}
		}
	}
	return out
}

// openingAccount is what a worker of kind gets from this request. It compares
// with a start that no channel touches, never with the caller: native Core
// starts the worker from its own environment and passes nothing of the
// caller's, so a variable that only the caller has does not reach the worker.
//
// A channel is config_dir, the jail, --env-from, worker.env or the launch
// profile. Without one, a variable that kind reads is absent, except where
// soho cannot know: the login shell may set it, and HOME and USERPROFILE are
// the ones Core has. A variable of another kind is kept only when a channel
// sent it. On the legacy transport no channel applies and the worker gets the
// caller's values.
func openingAccount(o *spawnOptions, kind string, env platform.Env) WorkerAccount {
	goos := platform.Current()
	caller := accountNames(env, goos)
	native := env.Get("SOHO_TRANSPORT") == "hc"
	sent := map[string]string(accountNames(env, goos))
	if native {
		channels := *o
		channels.workerEnv = accountNames(o.workerEnv, goos)
		channels.envSnapshot = accountNames(o.envSnapshot, goos)
		sent = configDirOverrides(*o, kind, preSpawnEnvOverrides(&channels))
	}
	reads := accountVariablesOf(kind)
	account := WorkerAccount{known: true, entries: map[string]accountEntry{}}
	for _, variable := range workerAccountVariables {
		name, value := variable.name, sent[variable.name]
		if native && name == claudeConfigDirEnv && o.aiJail != "" {
			value = o.aiJail
		}
		if name == "FX_HOME" && kind == "fx" && o.mcp == "none" {
			// A private folder that soho makes for each launch, never a
			// chosen account.
			continue
		}
		read, home := slices.Contains(reads, name), variable.standard == "."
		switch {
		case envDropRemoves(o.envDrop, name, goos):
			if read {
				account.entries[name] = accountEntry{state: accountAbsent}
			}
		case accountFolderKept(value):
			account.entries[name] = accountEntry{accountFolder, value}
		case value != "":
			account.entries[name] = accountEntry{state: accountUnrecorded}
		case read && !home && (native && o.loginShell == "" || !native && caller.Get(name) == ""):
			account.entries[name] = accountEntry{state: accountAbsent}
		}
	}
	return account
}

// accountRowMarker is the roster field of a fresh worker. Native Core always
// gets one: a row without the field cannot be told from one of an older soho,
// and is reused for any account. The legacy transport applies no channel.
func accountRowMarker(o *spawnOptions, kind string, env platform.Env) string {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return ""
	}
	return openingAccount(o, kind, env).encode()
}

// accountRequest is the account that a request opens with, and the home that
// stands for the one of Core.
type accountRequest struct {
	account WorkerAccount
	home    string
}

func newAccountRequest(o *spawnOptions, kind string, env platform.Env) accountRequest {
	caller := accountNames(env, platform.Current())
	home := caller.Get("HOME")
	if home == "" {
		home = caller.Get("USERPROFILE")
	}
	return accountRequest{account: openingAccount(o, kind, env), home: home}
}

// matches reports whether the worker of a row has the account the request
// asks for, in the variables its kind reads. A row without the field matches,
// as before the field existed. A field that cannot be read, or a value the row
// does not keep, proves no account and does not match. Two sides that no
// channel touched match, also through the login shell, where soho cannot know.
func (r accountRequest) matches(fields []string, kind string) bool {
	held, err := RosterWorkerAccount(fields)
	if err != nil {
		return false
	}
	if !held.known {
		return true
	}
	for _, name := range accountVariablesOf(kind) {
		have, want := held.entries[name], r.account.entries[name]
		if have.state == accountUnrecorded || want.state == accountUnrecorded {
			return false
		}
		if have.state != accountFolder && want.state != accountFolder {
			continue
		}
		left := held.folderOf(name, r.home)
		if left == "" || left != r.account.folderOf(name, r.home) {
			return false
		}
	}
	return true
}

// folderOf is the folder that an account uses for one variable, in one
// spelling: the recorded folder, or the standard one below its home. It is ""
// when soho does not know the folder.
func (a WorkerAccount) folderOf(name, coreHome string) string {
	entry := a.entries[name]
	if entry.state == accountFolder {
		return accountSpelling(entry.folder)
	}
	for _, variable := range workerAccountVariables {
		if variable.name != name || variable.standard == "" {
			continue
		}
		home := coreHome
		if variable.standard != "." {
			if entry.state != accountAbsent {
				return "" // the login shell decides
			}
			for _, homeName := range []string{"USERPROFILE", "HOME"} {
				if own := a.entries[homeName]; own.state == accountFolder {
					home = own.folder
				}
			}
		}
		if home != "" {
			return accountSpelling(filepath.Join(home, filepath.FromSlash(variable.standard)))
		}
	}
	return ""
}

// accountSpelling is one spelling of a folder: clean, and with its links
// resolved when it exists. The row keeps the folder as it was given.
func accountSpelling(folder string) string {
	if resolved, err := filepath.EvalSymlinks(folder); err == nil {
		return resolved
	}
	return filepath.Clean(folder)
}

// over is env with the account on top: the recorded folders, and without the
// variables that the worker did not get. The result is a private copy.
func (a WorkerAccount) over(env platform.Env) platform.Env {
	out := accountNames(env, platform.Current()).Clone()
	for name, entry := range a.entries {
		if entry.state == accountFolder {
			out[name] = entry.folder
		} else {
			delete(out, name)
		}
	}
	return out
}

// LiveWorkerAccount is the environment a reader of a live worker's account
// uses: the caller's, with the account that the roster row records, and its
// config_dir, on top. It fails when the field cannot be read,
// or when a variable that kind reads was set to a value the row does not keep:
// the account is then unknown, and a reader must not take the caller's.
func LiveWorkerAccount(env platform.Env, kind string, fields []string) (platform.Env, error) {
	account, err := RosterWorkerAccount(fields)
	if err != nil {
		return nil, err
	}
	out := env
	if len(account.entries) != 0 {
		out = account.over(env)
	}
	configVariable, hasConfigDir := configDirEnvName(kind)
	configDir, configErr := RosterConfigDir(fields)
	hasConfigDir = hasConfigDir && configErr == nil && configDir != ""
	for _, name := range accountVariablesOf(kind) {
		if account.entries[name].state == accountUnrecorded && !(hasConfigDir && name == configVariable) {
			return nil, fmt.Errorf("%s was set to a value that is not an absolute path", name)
		}
	}
	if hasConfigDir {
		out = out.Clone()
		out[configVariable] = configDir
	}
	return out, nil
}

// LiveWorkerEnv is LiveWorkerAccount for a reader that needs an environment in
// every case. An unknown account gives one without the variables that kind
// reads, so no file of the caller's account is taken for the worker's.
func LiveWorkerEnv(env platform.Env, kind string, fields []string) platform.Env {
	out, err := LiveWorkerAccount(env, kind, fields)
	if err == nil {
		return out
	}
	out = accountNames(env, platform.Current()).Clone()
	for _, name := range accountVariablesOf(kind) {
		delete(out, name)
	}
	return out
}

// applyReopenAccount gives the replacement the account of the worker it takes
// the place of, over what worker.env says now. The caller's own values never
// take part: the worker did not have them. Only a variable that kind reads can
// refuse; the others go along without a check. The folders travel in the
// options and never in the arguments, which a failed reopen prints. It runs in
// the preflight too, so a refusal comes before the old worker is closed.
func applyReopenAccount(o *spawnOptions, kind string, account WorkerAccount, env platform.Env) {
	if !account.known {
		return
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		if account.Chosen() {
			platform.Die(fmt.Sprintf("reopen: '%s' was opened with another account, and only native Core can open it with that account again; use transport=hc", o.name), 2)
		}
		return
	}
	goos := platform.Current()
	values := map[string]string{}
	for name, value := range accountNames(o.workerEnv, goos) {
		values[name] = value
	}
	profile, _ := configDirEnvName(kind)
	reads := accountVariablesOf(kind)
	for _, variable := range workerAccountVariables {
		name := variable.name
		if name == profile && (o.configDir != "" || o.aiJail != "") {
			delete(values, name) // its own option carries it
			continue
		}
		read := slices.Contains(reads, name)
		switch entry := account.entries[name]; {
		case entry.state == accountFolder:
			if info, err := os.Stat(entry.folder); read && (err != nil || !info.IsDir()) {
				platform.Die(fmt.Sprintf("reopen: '%s' was opened with %s set to a folder that no longer exists; create the folder again, or release the worker and spawn a new one", o.name, name), 2)
			}
			values[name] = entry.folder
		case !read:
			// What worker.env says now goes along.
		case entry.state == accountUnrecorded:
			if now := values[name]; now == "" || filepath.IsAbs(now) {
				platform.Die(fmt.Sprintf("reopen: '%s' was opened with %s set to a value that is not an absolute path, so the roster does not keep it and worker.env no longer has it; release the worker and spawn a new one", o.name, name), 2)
			}
		default:
			delete(values, name) // no channel had sent it
		}
	}
	if len(values) == 0 {
		values = nil
	}
	o.workerEnv = values
}
