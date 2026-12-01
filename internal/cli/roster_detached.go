package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	herdrtext "github.com/djalmajr/soho/internal/text"
)

// detachedHcTimeout bounds each read-only hc get of a roster row's address.
const detachedHcTimeout = 2 * time.Second

// runDetachedRoster decides from the invocation shape and the caller's
// transport identity whether roster --json takes the read-only detached path,
// and prints it when it does. Under hc a caller without HC_TERMINAL_ID has no
// terminal; under herdr a caller without HERDR_ENV is outside Herdr. Every
// other shape keeps the existing command and its refusals. The configuration
// comes from core's read-only seam: no caller lookup, no transport call, no
// skill materialization and no state write, including on the decision itself.
func runDetachedRoster(argv []string, env platform.Env, cwd string) bool {
	_, jsonMode, ok := rosterArgs(argv)
	if !ok || !jsonMode {
		return false
	}
	cfg, err := core.LoadReadOnlyConfig(env, platform.StateProjectRoot(env, cwd), "", core.UserSelection{})
	if err != nil {
		return false
	}
	var detached bool
	if core.TransportMode(&cfg.Config, env) == "hc" {
		detached = env.Get("HC_TERMINAL_ID") == ""
	} else {
		detached = env.Get("HERDR_ENV") != "1"
	}
	if !detached {
		return false
	}
	cmdRosterDetached(cfg, env)
	return true
}

// cmdRosterDetached prints the state-root-wide, read-only roster. It uses the
// already resolved state root and never resolves a caller, initializes state,
// logs friction or calls a worker transport for the herdr rows.
func cmdRosterDetached(cfg core.ReadOnlyConfig, env platform.Env) int {
	ctx := &cfg.Config
	agents := detachedRosterAgents(cfg.StateRoot, env)
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O(
		"workspace", "",
		"scope", "server",
		"settings", jsonjs.O(
			"layout", core.Cfg(ctx, "layout", "split", env),
			"reuse_workers", core.Cfg(ctx, "reuse_workers", "on", env),
			"multi_role", core.Cfg(ctx, "multi_role", "on", env),
			"auto_approve", core.Cfg(ctx, "auto_approve", "off", env),
		),
		"agents", agents,
		"others", []any{},
		"detached", true,
		"state_root", cfg.StateRoot,
	)))
	return 0
}

// detachedRosterAgents reads every workspace directory under root, in readdir
// order, and projects each roster row into the panel's agent fields with an
// added workspace field. A row whose role no effective lane of the row's own
// project admits carries status "not-in-roster" and gets no transport probe,
// the same admission the attached roster applies (SOH-559); its raw fields
// stay in the answer for the lifecycle consumers. A missing root, an empty
// root, a workspace without a roster and a row without an address are all
// reads of what exists, not errors: nothing is created to make them present.
func detachedRosterAgents(root string, env platform.Env) []any {
	agents := []any{}
	admitter := newDetachedLaneAdmitter(env)
	entries, err := os.ReadDir(root)
	if err != nil {
		return agents
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		workspace := entry.Name()
		dir := filepath.Join(root, workspace)
		for _, line := range core.RosterRows(dir) {
			fields := strings.Split(line, "\t")
			col := func(i int) string {
				if i < len(fields) {
					return fields[i]
				}
				return ""
			}
			name, address, kind, role := col(0), col(1), col(2), col(3)
			if name == "" {
				continue
			}
			status := "unknown"
			switch {
			case !admitter.admitted(workspace, dir, col(6), role):
				status = "not-in-roster"
			case detachedHCAddress(address):
				if state, ok := detachedHCStatus(env, address); ok && state != "" {
					status = state
				}
			}
			// The panel's report and task fields keep the in-terminal rules:
			// a publishable path is a regular file with content, and no
			// report path is JSON null rather than an empty string.
			report := "none"
			var reportPath any
			if path := core.LastReport(dir, name); path != "" {
				if info, serr := os.Stat(path); serr == nil && info.Size() > 0 {
					report = "ready"
					if info.Mode().IsRegular() {
						reportPath = path
					}
				} else {
					report = "pending"
				}
			}
			task := ""
			if raw, rerr := os.ReadFile(filepath.Join(dir, "task-"+name)); rerr == nil {
				if text := strings.TrimRight(herdrtext.ToWellFormedUTF8(string(raw)), "\n"); text != "" {
					task = text
				}
			}
			agents = append(agents, jsonjs.O(
				"name", name, "role", role, "previous_role", detachedPreviousRole(col(10), role),
				"kind", kind, "pane", address, "tab", "", "state", "unknown",
				"report", report, "cwd", col(6), "task", task,
				"model", col(8), "effort", col(14), "status", status,
				"report_path", reportPath, "task_s", nil, "activity_s", nil,
				"workspace", workspace,
			))
		}
	}
	return agents
}

// detachedLaneAdmitter decides lane membership for the rows of one detached
// walk with the attached roster's own helpers: the row's recorded cwd first
// goes through platform.StateProjectRoot — the same canonical-root helper the
// detached entry and the attached flow use, so a worktree's or a project
// subdirectory's row is judged by the root that owns the state, never by a
// divergent config below the checkout. The role then goes through
// core.ResolveLegacyRoleName (legacy aliases, project role files and
// lane-named retired roles keep the precedence, resolved at that root) and
// core.RoleAdmitted (the effective lane set, with lanes=off admitting
// everything). The decision reads the root's own project layer and that
// workspace's session layer through core's read-only seam, and applies them
// only when the identity verifies: the resolved root must be an existing root
// whose own state arithmetic lands on the very workspace directory being
// walked. A row whose cwd is empty, gone (a historical project) or belongs to
// a project whose state lives elsewhere keeps the detached server roster's
// contract — no other project's configuration is applied to it, and it stays
// admitted so its raw fields and probed status are unchanged. Every distinct
// (workspace, resolved root) pair loads at most once per walk; the seam and
// the root helper read no terminal, transport or provider.
type detachedLaneAdmitter struct {
	env     platform.Env
	configs map[string]detachedRowConfig
}

// detachedRowConfig is one verification outcome: ctx nil means the row's
// project identity did not verify against the walked directory; root is the
// canonical root the row's cwd resolved to either way.
type detachedRowConfig struct {
	ctx  *core.Config
	root string
}

func newDetachedLaneAdmitter(env platform.Env) *detachedLaneAdmitter {
	return &detachedLaneAdmitter{env: env, configs: map[string]detachedRowConfig{}}
}

// admitted reports whether the row's effective lanes admit its role. Rows
// with an unverified identity are admitted so the pre-SOH-559 answer stands.
func (a *detachedLaneAdmitter) admitted(workspace, dir, cwd, role string) bool {
	if cwd == "" {
		return true
	}
	root := platform.StateProjectRoot(a.env, cwd)
	entry, loaded := a.configs[workspace+"\x00"+root]
	if !loaded {
		entry.root = root
		if ro, err := core.LoadReadOnlyConfig(a.env, root, workspace, core.UserSelection{}); err == nil && ro.StateDir == dir {
			entry.ctx = &ro.Config
		}
		a.configs[workspace+"\x00"+root] = entry
	}
	if entry.ctx == nil {
		return true
	}
	name := core.ResolveLegacyRoleName(entry.ctx, a.env, entry.root, role)
	return core.RoleAdmitted(entry.ctx, name.Role, a.env)
}

func detachedPreviousRole(history, role string) string {
	if history != "" && history != role {
		return history
	}
	return ""
}

// detachedHCAddress reports whether a roster address names an hc terminal.
// Herdr pane ids carry a workspace prefix and a colon ("ws:p1"); an hc
// address is the single terminal token ("t7", "machine/t7") the client hands
// to hc as one argv element. Addresses with control characters are not valid
// argv elements and stay unknown.
func detachedHCAddress(address string) bool {
	return address != "" && !strings.Contains(address, ":") && !strings.ContainsAny(address, "\x00\r\n")
}

// detachedHCStatus performs the path's one read-only get for a row and maps
// its record with the in-terminal roster's own stateOf rule, exposed as
// hcbackend.StatusOfRecord: finished (or a not-found get) is gone, a live
// record's reported status passes through, and a live record without one is
// unknown. Another failed get, a timeout, a missing hc and an unparseable
// answer leave the row's status unknown without mapping the record.
func detachedHCStatus(env platform.Env, address string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), detachedHcTimeout)
	defer cancel()
	raw, err := hc.New(env).Run(ctx, "get", address)
	if err != nil {
		var hcErr *hc.Error
		if errors.As(err, &hcErr) && hcErr.Exit == hc.ExitNotFound {
			return "gone", true
		}
		return "", false
	}
	value, err := jsonjs.Parse([]byte(raw))
	if err != nil {
		return "", false
	}
	record, ok := value.(*jsonjs.Object)
	if !ok {
		return "", false
	}
	return hcbackend.StatusOfRecord(record), true
}
