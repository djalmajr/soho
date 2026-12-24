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
// kinds means every kind.
var workerAccountVariables = []struct {
	name  string
	kinds []string
}{
	{"CLAUDE_CONFIG_DIR", []string{"claude"}},
	{"CODEX_HOME", []string{"codex"}},
	{"PI_CODING_AGENT_DIR", []string{"pi", "omp"}},
	{"COPILOT_HOME", []string{"copilot"}},
	{"FX_HOME", []string{"fx"}},
	{"GROK_HOME", []string{"grok"}},
	{"XDG_CONFIG_HOME", []string{"opencode", "crush"}},
	{"XDG_DATA_HOME", []string{"opencode", "crush"}},
	{"XDG_STATE_HOME", []string{"opencode"}},
	{"HOME", nil},
	{"USERPROFILE", nil},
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
	accountSame       accountState = iota // the worker got what its opener had
	accountFolder                         // the worker got the recorded folder
	accountDropped                        // the worker started without the variable
	accountUnrecorded                     // the worker got a value the row does not keep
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

// Differs reports whether the worker was opened with an account variable that
// its opener did not have.
func (a WorkerAccount) Differs() bool { return len(a.entries) != 0 }

var errStoredAccount = errors.New("invalid stored worker account")

// encode writes the field: the prefix, then one item for each variable that
// differs, in the order of the list. NAME=<folder> escapes the folder, NAME-
// says dropped and NAME? says set to a value that is not kept.
func (a WorkerAccount) encode() string {
	var items []string
	for _, variable := range workerAccountVariables {
		switch entry := a.entries[variable.name]; entry.state {
		case accountFolder:
			items = append(items, variable.name+"="+url.QueryEscape(entry.folder))
		case accountDropped:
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
				account.entries[name] = accountEntry{state: accountDropped}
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

// accountRequest is what an opening request says about the account: the
// environment the worker gets and the variables soho itself owns there.
type accountRequest struct {
	launch platform.Env
	caller platform.Env
	owned  string
}

// newAccountRequest reads the request before or after the launch is armed and
// gives the same answer. FX_HOME of an fx worker without MCP servers is a
// private folder that soho makes for each launch, never a chosen account.
func newAccountRequest(o *spawnOptions, kind string, env platform.Env) accountRequest {
	goos := platform.Current()
	options := *o
	options.workerEnv = accountNames(o.workerEnv, goos)
	options.envSnapshot = accountNames(o.envSnapshot, goos)
	request := accountRequest{caller: accountNames(env, goos)}
	request.launch = workerLaunchEnv(&options, kind, request.caller).Clone()
	if o.aiJail != "" {
		// The jail delivers its session directory through this variable.
		request.launch[claudeConfigDirEnv] = o.aiJail
	}
	if kind == "fx" && o.mcp == "none" {
		request.owned = "FX_HOME"
	}
	return request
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

// account is what the row records for a worker opened by this request.
func (r accountRequest) account(dropped []string) WorkerAccount {
	account := WorkerAccount{known: true, entries: map[string]accountEntry{}}
	for _, variable := range workerAccountVariables {
		name := variable.name
		got, had := r.launch.Get(name), r.caller.Get(name)
		switch {
		case name == r.owned:
		case envDropRemoves(dropped, name, platform.Current()) || got == "" && had != "":
			account.entries[name] = accountEntry{state: accountDropped}
		case got == had:
		case accountFolderKept(got):
			account.entries[name] = accountEntry{accountFolder, got}
		default:
			account.entries[name] = accountEntry{state: accountUnrecorded}
		}
	}
	return account
}

// accountRowMarker is the roster field of a fresh worker. Native Core always
// gets one, also when nothing differs: a row without the field cannot be told
// from one of an older soho, and is reused for any account. The legacy
// transport applies neither worker.env nor --env-from nor --env-drop.
func accountRowMarker(o *spawnOptions, kind string, env platform.Env) string {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return ""
	}
	return newAccountRequest(o, kind, env).account(o.envDrop).encode()
}

// matches reports whether the worker of a row has the account the request
// asks for, in the variables its kind reads. A row without the field matches,
// as before the field existed. A field that cannot be read, or a value the row
// does not keep, proves no account and does not match.
func (r accountRequest) matches(fields []string, kind string) bool {
	account, err := RosterWorkerAccount(fields)
	if err != nil {
		return false
	}
	if !account.known {
		return true
	}
	live := account.over(r.caller)
	for _, name := range accountVariablesOf(kind) {
		if name == r.owned {
			continue
		}
		if account.entries[name].state == accountUnrecorded || live.Get(name) != r.launch.Get(name) {
			return false
		}
	}
	return true
}

// over is env with the recorded folders and drops on top. The result is a
// private copy.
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
// uses: the caller's, with the account folders and drops that the roster row
// records, and its config_dir, on top. It fails when the field cannot be read,
// or when a variable that kind reads was set to a value the row does not keep:
// the account is then unknown, and a reader must not take the caller's.
func LiveWorkerAccount(env platform.Env, kind string, fields []string) (platform.Env, error) {
	account, err := RosterWorkerAccount(fields)
	if err != nil {
		return nil, err
	}
	out := env
	if account.Differs() {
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
// the place of, over what worker.env says now. The folders travel in the
// options and never in the arguments, which a failed reopen prints. It runs in
// the preflight too, so a refusal comes before the old worker is closed.
func applyReopenAccount(o *spawnOptions, kind string, account WorkerAccount, env platform.Env) {
	if !account.known {
		return
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		if account.Differs() {
			platform.Die(fmt.Sprintf("reopen: '%s' was opened with another account, and only native Core can open it with that account again; use transport=hc", o.name), 2)
		}
		return
	}
	goos := platform.Current()
	caller := accountNames(env, goos)
	values := map[string]string{}
	for name, value := range accountNames(o.workerEnv, goos) {
		values[name] = value
	}
	profile, _ := configDirEnvName(kind)
	for _, variable := range workerAccountVariables {
		name := variable.name
		if name == profile && (o.configDir != "" || o.aiJail != "") {
			delete(values, name) // its own option carries it
			continue
		}
		switch entry := account.entries[name]; entry.state {
		case accountFolder:
			if info, err := os.Stat(entry.folder); err != nil || !info.IsDir() {
				platform.Die(fmt.Sprintf("reopen: '%s' was opened with %s set to a folder that no longer exists; create the folder again, or release the worker and spawn a new one", o.name, name), 2)
			}
			values[name] = entry.folder
		case accountDropped:
			delete(values, name)
		case accountUnrecorded:
			if now := values[name]; now == "" || filepath.IsAbs(now) {
				platform.Die(fmt.Sprintf("reopen: '%s' was opened with %s set to a value that is not an absolute path, so the roster does not keep it and worker.env no longer has it; release the worker and spawn a new one", o.name, name), 2)
			}
		default:
			had := caller.Get(name)
			if name == profile && had != "" && o.loginShell == "" {
				// Native Core does not send the caller's own profile variable,
				// and the worker had this value.
				values[name] = had
			} else if values[name] != had {
				delete(values, name)
			}
		}
	}
	if len(values) == 0 {
		values = nil
	}
	o.workerEnv = values
}
