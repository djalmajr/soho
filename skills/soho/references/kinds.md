# Herdr kinds and model families

The hooks per assistant, and what to commit, are listed in [What each assistant gets](../SKILL.md#what-each-assistant-gets).

After `soho setup`, Codex checks peer messages through the project's `.codex/hooks.json` (`UserPromptSubmit` → `soho hook reminder --codex`, which checks before it reminds). The project and its `.codex/` layer must be trusted by Codex for project hooks to load. New or changed hooks show `Hooks need review` once for that configuration; `hooks_review=trust` (the default) approves the owner's configured hooks on workers. No hook-trust bypass flag is installed.

`trust_cwd=on` (default; `SOHO_TRUST_CWD` overrides the file layers) adds a session-only Codex `-c` inline `projects` table trusting the repository root on fresh spawn and reopen, after effort/MCP arguments and before owner arguments. Linked worktrees use the main repository root. No Codex configuration is written and worker reuse ignores this override. `off`, including invalid values, adds nothing; doctor warns on invalid values. Resolution uses Git's common directory with repository-selection environment variables removed and a 5 s timeout per Git call. Unsupported layouts, volume roots, home or its ancestors, roots inside `~/.herdr-jobs`, control characters and Unix roots owned by another uid are refused with one stderr warning; the worker starts normally and Codex may show its folder dialog. Windows skips the Unix uid check. These checks run before agent start and do not lock the filesystem against subsequent changes. This key does not bypass hook trust or change `hooks_review`.

After `soho setup`, pi checks peer messages with the managed `.pi/extensions/soho-inbound.ts` input extension and `soho hook inbound --pi`. It checks every input source containing `[soho:peer]`, without a shell, and consumes blocked input before it reaches the model; ordinary input runs no helper. The same file gives the model the reminder and `doctor` warnings once per new session (`session_start` with reason `startup` or `new`, delivered by the first `before_agent_start`); a failure warns and the session goes on. A missing, unsuccessful or timed-out helper warns and continues without checking; the deadline is ten seconds. Setup updates only files carrying its first-line ownership marker, preserves unmarked files with a warning, and respects `--plan`, `--no-hooks` and `--local`. Doctor checks the exact installed extension content; it cannot detect project trust. Pi loads project extensions only after trust is granted: approve the project interactively and use `/trust` to save the decision before starting workers. Declining trust skips the extension; in print/JSON/RPC modes an unresolved default `ask` also skips protected resources. Spawn is unchanged and does not add an approval override. On native Core, spawn leaves the pi trust dialog open and reports a blocked start; answer it there or pass `--approve` after `--` to trust project-local files for that run. Sources: Pi 1.3.0 `docs/security.md:29-55,61-79`, `docs/configuration.md:3,34`, and `docs/extensions.md:46-50`.

`herdr agent start --kind <kind>` launches the agent CLI with that name. Run `herdr agent` to list the kinds your installed Herdr supports. The family column describes the model provider for roster and metrics output. For `agy`, the family follows the resolved model ID, with Google as the fallback.

| Kind | Executable | Family | Effort ceiling | Effort flag | Model flag | `approvals: full` | MCP off flag |
|---|---|---|---|---|---|---|---|
| `claude` | `claude` | anthropic | max | `--effort <low…max>` | `--model` | `--permission-mode bypassPermissions --settings '{"enableAllProjectMcpServers":true}'` | `--strict-mcp-config` (a list keeps the servers with the cannot-limit warning) |
| `codex` | `codex` | openai | max, then the model's own levels (`xhigh` when `~/.codex/models_cache.json` does not list the model) | `-c model_reasoning_effort="<level>"` | `-m` | `-s workspace-write -a never` | `-c mcp_servers.<name>.enabled=false` per enabled server (the spawn lists them with `codex mcp list --json`, 10 s timeout; a list keeps the named servers and turns the rest off the same way); for `none` or a list it also adds `-c features.apps=false` (Apps integrations, not an MCP server) |
| `grok` | `grok` | xai | xhigh | `--reasoning-effort <xhigh|high|medium|low>` (alias `--effort`) | `--model` | `--permission-mode bypassPermissions --always-approve` | — |
| `agy` | `agy` | by model | high | `--effort <low|medium|high>` | `--model` | `--dangerously-skip-permissions` | — |
| `gemini` | `gemini` | google | high | `--effort` (assumed like agy) | `--model` | not mapped | — |
| `cursor` | `cursor-agent` | by model (a family segment `anthropic|openai|xai|google|alibaba` in the id; else the LAST segment's `grok-*` → xai, `gpt-*`/`*codex*` → openai, `claude-*` → anthropic, `gemini-*` → google, `qwen*` → alibaba) | xhigh | none: suffix of the model id (`grok-4.7-xhigh`) | `--model` | `--trust --force --approve-mcps` | — |
| `pi` | `pi` | by model | max | `--thinking <off…max>` | `--model <provider/id[:thinking]>` | nothing (pi has no approval prompts) | `--no-mcp` (a list adds it only when none of its names is in `pi mcp list --json`); doctor warns in legacy contexts when the Pi visible to it documents no `--no-mcp`; the target Herdr pane can resolve another Pi, so the warning is advisory and changes neither argv nor policy |
| `opencode` | `opencode` | by model | — | not mapped on the TUI (`--variant` is only in `opencode run`) | `-m <provider/model>` | `--auto` (edits: not mapped) | — |
| `omp` | `omp` | by model | max | `--thinking <level>` | `--model <provider/id>` | `--approval-mode yolo` | interactive launch requires explicit `inherit` |
| `copilot` | `copilot` | mixed | — | not mapped | not mapped | not mapped | — |

Soho checks whether Grok may run configured Claude hooks and treats an absent compatibility setting as enabled. When the check finds configured hooks and compatibility is enabled, `doctor` and eligible `setup` invocations each print a warning. Setup skips the check for `--probe`, `--detect`, and `--roles`. Fresh Grok `spawn` uses the same warning once per session state directory when it can record the warning marker. Set `hooks = false` under `[compat.claude]` in Grok config or set `GROK_CLAUDE_HOOKS_ENABLED=0` to opt out. The check stays quiet when there are no configured hooks, compatibility is disabled, or a configuration read is inconclusive. It reads Grok and Claude configuration files without modifying them.

`mcp` (`inherit`, `none` or a comma-separated list of server names, default `inherit`) decides which MCP servers the worker keeps. The `--mcp inherit|none|a,b` flag takes precedence, followed by `role.<role>.mcp`, `lane.<name>.mcp`, the role frontmatter `mcp:`, and `inherit`. A name is 1 to 64 of `[A-Za-z0-9_-]`; the spaces around each name are trimmed and duplicates count once; an invalid value (a name outside the rule, a tab or line break, `none` or `inherit` inside a list, an empty name) exits 2 before any pane with `spawn: invalid --mcp '<value>': <detail>`, `config set` and `setup --plan --set` refuse it the same way, and the `doctor` warns for an invalid file value with the same detail. `none` translates to the `MCP off flag` column, inserted right after the effort args and before the configured (`args.<kind>`, `role.<role>.args`, `lane.<name>.args`) and user args (after `--`). A list keeps the named servers and turns the rest off per kind: codex builds the off args from the same live listing (`codex mcp list --json`, 10 s timeout, only `name` and `enabled` are read; the transport command lines may carry credentials and never reach the argv, the logs or the roster) with `-c mcp_servers.<name>.enabled=false` for every enabled server not in the list, in list order, and warns once for a list name the listing does not report (`spawn: codex has no MCP server named <name> for '<agent>'`) while the spawn goes on; pi runs `pi mcp list --json` in its own PATH and env (10 s timeout, only `name` is read) and adds `--no-mcp` when none of the names is present, warns `spawn: pi cannot limit its MCP servers to the requested list per process; '<agent>' keeps the user's MCP servers` when at least one is, and warns `spawn: pi could not list its MCP servers (<reason>); '<agent>' keeps the user's MCP servers` when the read fails (pi not on the PATH, timeout, nonzero exit, non-JSON output); claude needs the server definition in JSON, which the spawn does not have, so it keeps the servers with the cannot-limit warning; the other launchable kinds have no per-process way and keep the servers with the `none` no-flag warning. Interactive OMP launches refuse implicit inheritance, `none`, and server lists. When the codex listing fails (not on the PATH, timeout, nonzero exit, non-JSON output) the spawn goes on without MCP args and prints the one-line warning `spawn: codex could not list its MCP servers (<reason>); '<agent>' keeps the user's MCP servers`; with nothing left to turn off it adds nothing and warns nothing. Three things are distinct: configured native MCP servers (what `mcp` selects and the warnings describe), Apps integrations (codex `features.apps`, a separate stable flag from `mcp_servers.<id>.enabled`) and other tool namespaces a harness may inject. `none` does not promise an empty harness tool catalog. For codex with `none` or a list the spawn adds the process-only `-c features.apps=false` right after the effort args, ahead of the per-server args, the configured args and the user args; it is independent of listing success, an empty list and the stay-on exceptions, and `inherit` and every other kind keep their argv. Whether the remaining namespaces can be controlled is not established. A later native argument that sets `features.apps` keeps its precedence (documented limit, not isolation), a reused session does not gain the argument retroactively, and no configuration is written. A launchable kind without a flag (`—`) prints the one-line warning `spawn: <kind> cannot turn MCP servers off per process; '<agent>' keeps the user's MCP servers` and inherits the user's servers. In legacy Herdr contexts `soho doctor` makes one bounded `pi --help` query (2 s) against the absolute Pi it finds on its own PATH only when the project's effective roles or lanes use Pi, including a lanes-off configured Pi documenter; a non-Pi project and `init` do not run the query. It reads both output streams: a complete Pi usage token plus at least one real option declaration is required to conclude Pi help lacks `--no-mcp`, and then the advisory names that executable and says the target Herdr pane can resolve another Pi. Unsupported and inconclusive stay distinct: a prefix-sharing wrapper such as `Usage: pip`, an empty `Options:` block, an indented example invocation, an unpunctuated short alias, a banner, an indented diagnostic, prose, a generic `Usage:` line and a missing, failed, timed-out or empty read are inconclusive and print no advisory. The check is advisory only: spawn and reopen never probe, and neither MCP policy nor argv changes. `inherit` and an absent choice change no argv, byte for byte. The effective choice is field 16 (counting from 1) of the worker's roster row; `reopen` reads it and passes `--mcp <value>` to the respawn, so a worker keeps the MCP it was opened with. Reuse requires the same choice: an idle worker opened with the other value is not reused (`lanes=off` opens a new worker; a lane opens a new pane when it has a slot, else exits 13 with `spawn: lane '<lane>' has no idle worker matching MCP '<value>' (idle: '<agent>' was opened with MCP '<other>'); release it or raise the lane's panes`), and a row without the field matches any request. The `ui-reviewer`, `sub-orchestrator`, `planner`, `reviewer`, `implementer`, `critical-implementer`, `tasker`, `scouter`, `researcher`, `documenter`, `security-reviewer`, `tester` and `validator` roles ship with `mcp: none`; `designer` ships with `mcp: open-pencil` and `inspector` with `mcp: playwright,chrome-devtools`; `job-orchestrator` keeps no `mcp:` key and inherits.

Where supported, `mcp: none` disables MCP servers. Access to the shell, files, network and credentials follows the executor's permissions. For fresh macOS or Linux Core workers, repeat `spawn --fresh --env-drop NAME` to remove up to 16 names from the initial environment after any login profile. Routing names and conflicts with `--env-from` are refused. `reopen` reapplies the stored removal names to the replacement. Values supplied with `--env-from` apply only to the individual launch. A shell started later can read its own profile and restore a removed value. Use a restricted execution environment when a task requires isolation.

## Session-end events

`soho release --close` closes terminals created by SoHo through the active transport. Native Core requests a terminal kill, which sends a hangup and can escalate, then removes the record. A terminal closure is evidence that the terminal ended. Verify the hook's receipt before relying on any handoff, cleanup, or memory work it triggers. Hook configuration, trust, and timeouts follow the assistant CLI.

| Kind | Upstream event and normal-exit behavior | Evidence from `soho release --close` |
|---|---|---|
| `claude` | Claude Code 2.1.332 ran `SessionEnd` on normal interactive exit in isolated tests on macOS and Linux. [Claude Code hooks](https://code.claude.com/docs/en/hooks#sessionend) | On both hosts, an idle worker recorded `SessionStart` and `SessionEnd` by the time `soho release --close` returned, and Core 0.1.22 had removed its terminal record. The tests used a local command hook and no model request. In later macOS controls, release removed the worker and returned success before either a 350 ms hook or a 1.8 s hook started, even with the private Claude Code hook budget set to 3.5 s. |
| `codex` | `SessionEnd` runs synchronously for the main thread. On macOS and Linux, Codex 0.172.0 with `--no-daemon` ran a local `SessionEnd` hook on normal interactive exit after a startup receipt. [Codex hooks](https://learn.chatgpt.com/docs/hooks#sessionend) | On macOS and Linux, idle Codex 0.172.0 workers with `--no-daemon` recorded `SessionStart`, then `soho release --close` removed their Core 0.1.22 terminal records without a `SessionEnd` receipt. Separate `hc kill` controls on both hosts ended with `SIGHUP` and also recorded only `SessionStart`. A macOS signal control also terminated Codex 0.172.0 with `SIGTERM` and recorded only `SessionStart`. To let the hook run before cleanup on the verified setup, enter `/exit` in the idle worker, wait for its process to exit, then run `soho release <worker> --close` from the orchestrator. On both hosts this sequence recorded `SessionEnd` before release and removed the finished terminal and its roster entry. A manual Ctrl+D with an empty editor also exited normally on both hosts. In a macOS control the worker still reported idle with a draft, and Ctrl+D deleted a character from it. A separate macOS control sent `/exit` via `hc send --if idle`. The empty composer exited normally and ran the hook. With an idle draft, the command was inserted at the cursor and the combined text was submitted as ordinary input. In an isolated macOS run with an explicit Unix app-server connection, archiving an open thread ran its hook and moved its rollout to the archives. The attached TUI stayed live in the archived-thread view. [App-server archive](https://learn.chatgpt.com/docs/app-server#archive-a-thread) |
| `grok` | Grok 1.0.92 ran `SessionEnd` on normal interactive exit via `/quit` in isolated tests on macOS and Linux. [Grok hooks](https://github.com/xai-org/grok-build/blob/main/crates/codegen/xai-grok-pager/docs/user-guide/10-hooks.md) | On both hosts, an idle worker recorded `SessionStart` and `SessionEnd` by the time `soho release --close` returned, and Core 0.1.22 had removed its terminal record. The tests used a local command hook and no model request. In later macOS controls, release returned success while the 350 ms hook had yet to start. A 1.8 s hook started before return but finished after the terminal record was removed. |
| `agy` | The documented `Stop` hook belongs to the execution loop. The published event catalog has no process-exit event. [Antigravity hook events](https://antigravity.google/docs/hooks#supported-events) | Hook delivery on CLI exit or release is unverified. |
| `gemini` | The official Gemini CLI 0.71.0 bundle exited normally with `/quit` on macOS (Node 24.3.0) and Linux (Node 26.13.1). Each control completed two matching `SessionEnd` callbacks after one `SessionStart`. The macOS control also completed both callbacks with a 1.8-second delay. Gemini documents best-effort delivery on CLI exit or session clear. [Gemini CLI hook reference](https://github.com/google-gemini/gemini-cli/blob/v0.71.0/docs/hooks/reference.md#sessionend) | With legacy Herdr 0.9.5 and Soho at revision `8f543350`, idle workers' fast callbacks completed before `soho release --close` returned on macOS and Linux. In the 1.8-second controls, the callbacks started before release returned and completed about 1.6 seconds later on macOS and 1.7 seconds later on Linux. Release removed the panes and roster entries on both hosts. Soho refuses a managed Gemini worker under `transport=hc` before launch because Gemini lacks the native status report. The Linux control returned exit 4 against Core 0.1.22. Use `transport=herdr` to launch a managed Gemini worker. |
| `cursor` | The CLI documents `sessionEnd` support and an interactive exit key. In an isolated macOS control, Cursor CLI 2026.10.22-27dcf5f exited before opening a session after its loopback endpoint rejected the API-key exchange. The process recorded neither lifecycle event. [Cursor CLI hooks](https://prod.cursor.com/changelog/cli-jan-16-2026), [Cursor CLI controls](https://cursor.com/docs/cli/using) | Release hook delivery is unverified. |
| `pi` | Extensions receive `session_shutdown` when Pi tears down its interactive runtime. Pi 1.6.1 also handles POSIX `SIGHUP` and `SIGTERM` and begins extension cleanup before restoring the terminal. [Pi extension lifecycle](https://github.com/earendil-works/pi/blob/v1.6.1/packages/coding-agent/docs/extensions.md#session_shutdown), [Pi interactive shutdown](https://github.com/earendil-works/pi/blob/v1.6.1/packages/coding-agent/src/modes/interactive/interactive-mode.ts) | Fresh managed Core launches on macOS and Linux load a private shutdown extension when Pi supports `-e`. Ordinary `release --close` asks that extension to exit the identified session and waits up to five seconds for normal departure before removing the terminal record. A refusal or timeout keeps the terminal and recovery state. Explicit `--force` uses the Core hard close and can interrupt hooks. In earlier controls without the managed channel, isolated idle Pi 1.6.1 workers under Core 0.1.22 completed a 350 ms callback before `soho release --close` returned. A callback scheduled for 1.8 s began during release but was interrupted when Core escalated to `SIGKILL`. Both releases removed the terminal record and roster entry. To let a slower callback finish on this setup, enter `/quit` in the idle Pi worker, wait for it to exit, then run `soho release <worker> --close`. The 1.8 s callback completed before process exit on both hosts. With legacy Herdr 0.9.5 and Pi 1.6.1, the macOS control completed a 350 ms callback before release returned. Two Linux controls produced different results with the same delay. One completed the callback before returning, and one closed the pane after recording only the startup event. A manual Ctrl+D at the empty composer completed the callback before normal process exit in the isolated controls on both hosts. |
| `opencode` | In standalone mode, OpenCode 2.4.0 on macOS and 2.4.1 on Linux each emitted `location.shutdown` for its working directory and ran the server plugin cleanup after interactive `/exit`. A separate macOS run completed a 1.8-second cleanup callback before the TUI exited normally. The open session remained stored. Explicit session deletion emitted `session.deleted` in a separate control. [OpenCode server plugin events](https://opencode.ai/docs/build/plugins/server/#events) | On both hosts, an idle standalone worker under Core 0.1.22 emitted `location.shutdown` and completed a short plugin cleanup before `soho release --close` returned. On macOS, release started the same 1.8-second callback and removed the terminal before it completed. Release returned success and both processes were gone with the callback still incomplete. The open session remained stored. A manual `/exit` gives the standalone server time to clean up. Separate macOS controls using OpenCode’s internal exit command still returned exit 0 even when the long server callback had no completion receipt. |

The hook and terminal each have their own completion condition. In local macOS and Linux controls, Claude Code cancelled a 1.8-second `SessionEnd` callback during normal exit with its default 1.5-second budget. With a 3.5-second budget set in the test launch only, the callback completed before departure on `/exit`, `SIGINT`, and `SIGTERM`. Grok started the same 1.8-second callback on `/quit`, `SIGINT`, and `SIGTERM`, but the controls recorded no completion. A terminal exit code alone cannot establish that an end hook ran or finished. [Claude Code SessionEnd budget](https://code.claude.com/docs/en/hooks#sessionend)

## Approvals per assistant

`soho spawn --approvals <mode>` (or `approvals`, `role.<role>.approvals`, `lane.<lane>.approvals`) takes `ask`, `edits`, `auto`, `full` or `unsandboxed`, in that order of increasing trust. Each cell is what spawn passes to the assistant's CLI, arguments joined by spaces, or the warning spawn prints; `no flags` means the CLI's own default, and for `pi` it means its tools run without prompts.

For Codex, `full` keeps the `workspace-write` sandbox (`.git` read-only) and only `unsandboxed` uses `danger-full-access`.

<!-- approvals-table:start (rendered from KindApprovalArgs by internal/kinds/approvals_table_test.go) -->
| `approvals` | `claude` | `codex` | `grok` | `agy` | `gemini` | `cursor` | `pi` | `opencode` |
|---|---|---|---|---|---|---|---|---|
| `ask` | no flags | no flags | no flags | no flags | no flags | no flags | no flags | no flags |
| `edits` | `--permission-mode acceptEdits` | `-s workspace-write -a on-request` | `--permission-mode acceptEdits` | `--mode accept-edits` | `--mode accept-edits` | `--trust --auto-review` | warning, no flags | warning, no flags |
| `auto` | `--permission-mode auto` | `--approve-for-me` | `--permission-mode auto` | `--mode auto` | warning, runs as edits: `--mode accept-edits` | `--trust --auto-review` | no flags | `--auto` |
| `full` | `--permission-mode bypassPermissions --settings {"enableAllProjectMcpServers":true}` | `-s workspace-write -a never` | `--permission-mode bypassPermissions --always-approve` | `--dangerously-skip-permissions` | `--dangerously-skip-permissions` | `--trust --force --approve-mcps` | no flags | `--auto` |
| `unsandboxed` | `--permission-mode bypassPermissions --settings {"enableAllProjectMcpServers":true}` | `-s danger-full-access -a never` | warning, runs as full: `--permission-mode bypassPermissions --always-approve` | warning, runs as full: `--dangerously-skip-permissions` | warning, runs as full: `--dangerously-skip-permissions` | `--trust --force --approve-mcps --sandbox disabled` | warning, runs as full | warning, runs as full: `--auto` |
<!-- approvals-table:end -->

`approvals: edits` maps to claude `--permission-mode acceptEdits`, codex `-s workspace-write -a on-request`, grok `--permission-mode acceptEdits`, agy `--mode accept-edits`, cursor `--trust --auto-review`. `pi` and `opencode` have no edits mode: spawn warns, the mode is a no-op (pi) or refused in the mapping (opencode).

`approvals: unsandboxed` is the owner's explicit choice above `full`, never the default. Codex maps it to `-s danger-full-access -a never`; Cursor uses `--trust --force --approve-mcps --sandbox disabled`; Claude keeps the `full` mapping. Grok, agy, gemini, pi and opencode retain their `full` arguments and warn `<kind> has no separate sandbox switch; approvals=unsandboxed runs as full`; that fallback does not establish sandbox removal. `doctor` warns for each effective `approvals`, `role.<role>.approvals` or `lane.<lane>.approvals` key set to `unsandboxed`, identifying the owner's choice. Initial prompts and amendments omit all Codex sandbox notes when roster column 10 records `unsandboxed`; native args appended after the approval mapping can still change the CLI's sandbox.

Not bypassed by the skill (pass after `--` if you accept it): Codex `--dangerously-bypass-hook-trust`; first-visit workspace-trust dialogs.

## Codex sandbox limits (`-s workspace-write`)

`approvals: auto` selects automatic approval review below `full` in the order `ask < edits < auto < full < unsandboxed`: Claude and Grok `--permission-mode auto`, Codex `--approve-for-me`, Cursor `--trust --auto-review`, agy `--mode auto`, OpenCode `--auto`, and no flag for pi. Gemini uses `--mode accept-edits` and warns `gemini has no verified auto mode; approvals=auto runs as edits`. Codex's flag already selects the `workspace-write` sandbox, so Git, network and Windows runtime sandbox notes still apply. `doctor` warns only about `unsandboxed`, not `auto`. The shipped default is `auto`; choose `approvals=ask` explicitly to use the CLI's normal prompts.

`auto` (`--approve-for-me`), `edits` (`-s workspace-write -a on-request`) and `full` (`-s workspace-write -a never`) run the Codex worker in the `workspace-write` sandbox, which allows the repo root, `/tmp` and `$TMPDIR` but:

- **cannot write under `.git`** — `git mv` and `git checkout -- <file>` fail on `.git/index.lock`;
- **has no network** — binding a local port included: a test that starts a local server fails with `Operation not permitted`;
- **cannot run a browser e2e on macOS, even with network** — Chromium dies with `bootstrap_check_in … MachPortRendezvousServer … Permission denied (1100)`, and a tool that writes under `~/Library/Preferences` (a dev server's registry) fails with `EPERM`. `network_access=true` does not lift either: browser e2e runs outside the sandbox (the orchestrator) or on another kind.

The composed prompt of a codex worker says so: Git/network notes, absent when the opening args grant the access (`danger-full-access` or `--dangerously-bypass-approvals-and-sandbox` drop both; an arg ending in `network_access=true`, such as `-c sandbox_workspace_write.network_access=true`, drops the network note) — the worker must not run `git mv`, `git checkout`, `git add` or `git commit` (renames and restores go to the report; the orchestrator runs them), and it marks network tests `[partial]` (the orchestrator runs them). The Herdr control socket is a local port: from a sandboxed codex pane every `herdr` call fails with `Operation not permitted`, so a nested orchestrator must not be a sandboxed codex. Grant network only to the readers that need it: `role.<role>.args=-c sandbox_workspace_write.network_access=true` for one role or `lane.<name>.args=-c …` for workers who inherit group args and match the group kind; `args.codex=-c sandbox_workspace_write.network_access=true` applies it to every codex worker. Codex workers also start with `-c check_for_update_on_startup=false` unless native args set that key. When the installed Codex supports it, codex workers start with `--no-daemon` so their commands run with their own pane's environment; `--remote` in the args turns it off, and a worker started before this change must be released with `--close` and spawned again.

## Cursor: the strict model list, with one pass-through

The model spec of a cursor spawn is strict: `resolveModel` dies 2 before a pane is created when the spec matches no id of `cursor-agent --list-models` (the CLI rejects ids absent from the list, including unsupported parameterized ids). The step that appends the effort suffix (`<id>-<effort>`) is a second query of the list: when it does not confirm the resolved id, the model passes through **unchanged** with the warning `cursor model '<m>' not in --list-models; passing it through unchanged` instead of failing the spawn; the intermediate warning is `cursor has no '<m>-<effort>'; using '<m>' (effort = model default)`. A model that already ends in an effort suffix is used as-is; a different suffix is ignored with `cursor model '<m>' already encodes effort '<e>'; --effort <f> ignored`.

### Windows startup evidence

On Windows, a native `interactive_ready=true` signal can coexist with an undrawn Cursor TUI or an active workspace-trust dialog. Spawn also assesses the visible screen: an empty, unreadable or launch-only screen remains unverified during the startup observation window, while an active trust dialog is blocked. A final blocked or unverified assessment returns `blocked_at_startup` (exit 7), preserves the pane for inspection and includes `startup_evidence` with its state, reason and source. Other kinds and platforms retain their existing readiness contract.

A short Windows Cursor viewport can clip the trust question while retaining its choices and navigation hint. Such startup evidence is unverified with reason `screen-incomplete`; spawn and dispatch refuse input, and wait will not retry or auto-approve that fragment. Enlarge the panel and inspect the complete question before answering it.

Dispatch checks the same boundary before sending a brief or amendment, including when arrival checks are disabled. Wait does not send retry or auto-approval keys into an active Cursor workspace-trust dialog. Read the visible pane and resolve the startup condition explicitly before retrying; these checks do not grant trust. A successful non-interactive `setup --probe` checks a different execution mode and does not establish that the interactive TUI drew.

Validated on 2026-09-20 with a read-only scouter brief on every kind above except `gemini` and `copilot` (not installed on the test machine). The generic kinds (`pi`, `opencode`) are verified from their `--help` output only (2026-09-23): the skill never runs them against real providers in tests.

Kinds `herdr agent start` also accepts that this skill does not map yet (`kilo`, `kimi`, `qwen`, `droid`, `amp`, `kiro`, `devin`, `cline`, `hermes`, `letta`, `mastracode`, `qodercli`, `maki`, `muse`): family unknown, no model/effort/approvals flag translation.

The native family table is in `internal/kinds/kinds.go` (`KindFamily`; `AgentFamily` adds the model-id inference for multi-model harnesses such as cursor, pi, opencode and omp). For those kinds the family comes from the model id, in order: (1) a segment that is a family name (`anthropic`, `openai`, `xai`, `google`, `alibaba`) sets the family (`openrouter/anthropic/claude-x-1` → anthropic); (2) else the LAST segment matches the id patterns (`claude-*`, `gpt-*`/`*codex*`, `grok-*`, `gemini-*`, `qwen*` → alibaba) — `my-provider/gpt-5` → openai, `custom/qwen-model` → alibaba; (3) else unknown. The provider name never decides the family: `custom-grok-gateway/my-model` is unknown, not xai. Extend it when you add a kind with a stable model family.

Grok effort levels verified on 2026-09-21 (grok 1.0.40, models `grok-4.7`, `grok-4.7-build-fast`, `grok-4.6`): `--reasoning-effort xhigh` is accepted by all three; `extra-high`, `x-high`, `extra_high` are rejected with "use one of: xhigh, high, medium, low". Which assistant runs which role is a per-user or per-project choice in the configuration, not a ranking of providers (see SKILL.md, "Which assistant for which work").

## Windows Codex runtime gates

A sandboxed Codex worker on Windows may be unable to locate or execute a required Node/Bun runtime even when the host shell can run it. `approvals=full` still selects `workspace-write`; it is not proof of runtime availability inside the worker sandbox. Initial briefs and amendments include a Windows runtime note for sandboxed Codex. Network access alone does not remove this note; native full sandbox bypass does.

To request capability evidence, add a `## Runtime capability probe` section to the brief and name the required version commands, such as `node --version` or `bun --version`. The worker runs each required probe once in its actual sandbox and records the exact command, exit result and output. A missing or denied runtime is a constraint, not a reason to repeat the same failed command, install a runtime, or change the sandbox. A host PATH check cannot substitute for this evidence.

The orchestrator runs blocked gates externally against the same source revision and sends the command, source hash, result and log in an amendment. The reviewer checks that evidence before reporting the gate resolved. Any gate still marked `[partial]` keeps `verdict_effective=fail`; an apparent static pass does not erase missing verification. Prefer this evidence workflow to changing trust or sandbox settings solely to make a review pass.

## Generic kinds (pi, opencode)

Herdr also accepts `--kind pi|opencode`. The skill supports them as **generic** kinds: it knows the executable, the "by model" family, and how to pass model, effort and approvals — but ships **no default model** for them (there is no `model.pi.*` or `model.opencode.*` in `config.defaults`). You choose the model (a `provider/id`) in your user or project config; with none set, the CLI uses its own default. Flags verified 2026-09-23 (pi 0.84.2, opencode 1.18.29):

`soho models pi` runs `pi --list-models` and parses the `provider`, `model` and capability columns into `provider/model` ids; `soho models opencode` runs `opencode models`, whose lines are already `provider/model`. Both use the 20 s CLI listing with `SOHO_MODELS_TIMEOUT` as the override and are always fresh: neither reads nor writes the one-hour models cache used by other CLI kinds, and a stale cache left by an earlier version is ignored. Model resolution (`soho model`, spawn, doctor) does not run either listing and does not read or write that cache; a `provider/model` spec passes straight through to the CLI. A non-zero exit, timeout, missing executable or a listing that parses to no ids prints exactly one stderr line, `soho: models: <kind>: <command> <reason>` (`failed (exit N)`, `timed out`, `not found` or `listed no models`), and exits 1; other kinds keep the empty listing and exit 0. Formats were captured read-only from both commands on 2026-11-20.

- `pi`: `--model <provider/id>` (optional `:<thinking>` suffix), `--thinking off|minimal|low|medium|high|xhigh|max`, `-p/--print`, `--no-session`. It has no tool-approval dialog; restrict tools with `--tools`/`--exclude-tools`. Compaction summarizes with the same model: keep pi's `compaction.reserveTokens` at or above the model's `maxTokens` plus a margin, or a compaction near the context limit fails (`generation hit the token cap`, then a context-length error). A pi already open keeps the value it started with; reopen it to pick up a new setting. Provider errors such as `402 Insufficient account funds` with `Retrying (n/m)` on the screen mean the worker is not making progress.

Some pi models show a thinking level other than the one asked for; a fresh spawn reads the worker's footer and reports the shown level as `effort_effective` in its JSON (with a warning when it differs from the requested effort).
- `opencode`: the TUI takes `-m provider/model` and `--auto` (approves permissions not explicitly denied). `--variant` (provider effort) exists only on `opencode run`, so the TUI maps no effort: spawn warns, it does not fail. It draws on the alternate screen: while it works, Herdr refuses a `recent` read (`agent_not_idle`), so the skill reads its visible screen instead; the dispatch finds its prompt there with the wrapped path joined back from opencode's message box.

### Configuration examples (fictional names)

User config (`~/.config/soho/config`) or project file (`.agents/soho.conf`) — one model and effort per kind, plus a whole lane on a generic kind:

```ini
# model per kind (provider/id) and effort (ladder: low|medium|high|xhigh|max)
model.pi.worker=my-provider/my-model
effort.pi=max
model.opencode.worker=my-provider/my-model
# defaults for builders (member roles can override them)
lane.builders.kind=pi
lane.builders.model=my-provider/my-model
lane.builders.effort=high
```

`setup --lane builders=pi:my-provider/my-model:high` writes these group defaults in one call. Set a role key to override the corresponding default, or choose a kind at spawn.

```bash
$S spawn implementer --kind pi
$S spawn implementer --kind opencode
```

What `--approvals full` changes per kind: `pi` — nothing (pi has no approval prompts; its tools run as-is, and `edits` is a no-op with a warning); `opencode` — `--auto` (`edits` is not mapped; warning). With `ask`, pi does not prompt at all, and opencode asks per its permission policy.

### Custom OpenAI-compatible providers

`pi` — `~/.pi/agent/models.json` (the key from an environment variable. `xhigh`/`max` appear only when the model declares a `thinkingLevelMap`; the budgets come from `thinkingBudgets` in `~/.pi/agent/settings.json`, and `maxTokens` must leave room above the largest budget you use — see [Reasoning models on your own server](#reasoning-models-on-your-own-server)):

```json
{
  "providers": {
    "my-provider": {
      "api": "openai-completions",
      "baseUrl": "https://api.my-provider.example/v1",
      "apiKey": "$MY_API_KEY",
      "models": [
        {
          "id": "my-model",
          "name": "My Model",
          "reasoning": true,
          "contextWindow": 200000,
          "maxTokens": 40960,
          "input": ["text"],
          "thinkingLevelMap": {
            "off": null, "minimal": null, "low": "low",
            "medium": null, "high": "high", "xhigh": "xhigh", "max": "max"
          }
        }
      ]
    }
  }
}
```

`opencode` — `opencode.json` (the key from an environment variable via `{env:VAR}`; the TUI has no effort flag, so a reasoning budget goes in the model's `options`, which an OpenAI-compatible provider passes in the request body):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "my-provider": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "My Provider",
      "options": {
        "baseURL": "https://api.my-provider.example/v1",
        "apiKey": "{env:MY_API_KEY}"
      },
      "models": {
        "my-model": {
          "name": "My Model",
          "limit": { "context": 200000, "output": 40960 },
          "options": { "thinking_token_budget": 31744 }
        }
      }
    }
  }
}
```

### Caveats

- **Family metadata is by model.** A `provider/id` has a known family only when its id is recognizable: a family segment (`anthropic/...`) or a last segment matching a known id pattern (`*/gpt-*`); the provider name itself never counts.
- **Effort the CLI does not support** (opencode's TUI) is dropped with a warning; pi accepts the whole ladder up to `max`.
- **Confirm the model on screen after `spawn`**: these CLIs print the resolved model/provider, and a typo in the `provider/id` is only visible there (or when the first prompt fails).

### Reasoning models on your own server

Traps seen when a generic kind runs a reasoning model served by your own OpenAI-compatible endpoint (for example vLLM with a reasoning parser). CLI flags and config fields change often: confirm them with `--help` rather than trusting a version named here.

- **Leave room for the answer.** The request's `max_tokens` covers reasoning, the answer and the tool calls. With a reasoning budget close to it (31744 of 32768) the answer and the tool calls come out truncated. Rule: `maxTokens` (pi) or `limit.output` (opencode) at least the budget of the level you use + 8192; for a 31744 budget, 40960.
- **Reasoning knobs.** Such servers often have no `reasoning_effort`; the reasoning is controlled per request with `chat_template_kwargs.enable_thinking` (on/off) and `thinking_token_budget`. With nothing in the request the usual default is *thinking on, no budget*, bounded only by `max_tokens`. In pi set `compat.supportsReasoningEffort: false`, `compat.supportsThinkingTokenBudget: true` and the `compat.thinkingFormat` your model's chat template uses, so each effort level becomes a budget from `thinkingBudgets`. In opencode put `thinking_token_budget` in the model's `options` (above); without it the server default applies and the skill's effort is dropped with a warning.
- **Keys by reference.** `"apiKey": "$MY_API_KEY"` in pi and `"apiKey": "{env:MY_API_KEY}"` in opencode — never the literal key in the file. For bare `!printenv VAR` pi keys on Core with `login_shell=off`, doctor checks whether the variable is set in the Core environment with `hc exec`.
- **Small writes.** Models whose tool calls are parsed from XML-like markup can print the closing tags of a large single write as plain text; the CLI takes it as the final answer, no tool runs and the worker stops with `settled-no-report` (tool-call markup on screen). Ask in the brief for one file per tool call and at most a few hundred lines per call.
- **A dead provider looks like a finished worker.** The wait reports it as `provider-error` (exit 14) with the screen line as the cause (for example `Request timed out`, `Retry failed after N attempts`, `Connection error`, `503: {…}`, `401`, `Incorrect API key`, or a revoked refresh token; the exact patterns are in `internal/provider/provider.go`) when no capacity marker is on the line. A terminal authentication failure is reported on the first observation; other provider errors require two matching observations. A plain 503 is not retried; only the capacity markers below are. A running worker keeps the provider address it started with: after changing the endpoint in the CLI's config, release the old worker (`release <name> --close --force`) and spawn a new one.
- **A provider content filter stops a review.** `wait`, `status`, and a waiting `dispatch` report `provider-refusal` (exit 14) on the first observation of a non-working pane whose bottom ten non-empty lines contain a line starting with `We take extra care with some cybersecurity requests`, after stripping the box prefix and spaces, case-insensitively. A mid-sentence quotation does not match. Switch the reviewer's assistant; resending does not help. This is a provider-side content filter, and no automatic retry is sent.
- **A server at capacity refuses at once.** A gateway that serves a fixed number of concurrent requests per model answers the rest at once instead of queueing them, usually with an error whose type names a capacity limit (`"type":"…capacity…"`), `overloaded`, or status 529 (exact patterns in `internal/provider/provider.go`). When the worker's last error line carries one of those markers, the wait treats it as transient: it sends the worker "continue" up to `provider_retries` times, `provider_retry_delay` seconds apart, and only then reports `capacity` (exit 14). Give pi room of its own too — `"retry": { "maxRetries": 8, "baseDelayMs": 5000 }` in `~/.pi/agent/settings.json` (the default is 3 tries from 2 s) — and count the live workers on that server across **every** workspace against its limit before opening another.
- **First open in a new folder (pi).** pi asks to trust a folder the first time it opens there; `spawn` waits on that dialog (exit 7). For temporary worktrees, use an already trusted folder or accept once by hand.
- **Stale local state after a self-update (opencode).** opencode updates itself; afterwards an existing repository may fail with `Unexpected server error` in the TUI or `no such column: …` in `opencode run` while a fresh folder works. That is local state, not the binary or the config: move `~/.opencode`, `~/.config/opencode`, `~/.local/share/opencode`, `~/.local/state/opencode` and `~/.cache/opencode` to a backup, reinstall, redo the provider and `herdr integration install opencode`. `herdr agent start --kind opencode` then stops timing out at startup.
- **Context.** For pi and opencode, `dispatch` warns at or above `context_warn_percent` (default 60, 0 off) and refuses with exit 10 at or above `context_fresh_percent` (non-negative integer, default 0/off), before any task file or prompt is written or sent. With `--compact`, compaction runs first and the post-compaction footer decides. Pi's reading comes only from the footer below its input box (`40.3%/262k` reads as 40); opencode keeps its existing footer format. An unreadable footer never refuses. Retry a refused dispatch with `dispatch --compact`, release the worker with `release <name> --close` and spawn a fresh worker, or pass `dispatch --allow-full-context` to send anyway; that flag bypasses only the refusal and warnings still print. Soho never releases the worker automatically. Keep briefs short and clear the session between slices (`/new` in pi; for opencode, release and spawn again).
- **pi or opencode?** In one side-by-side run (same task, same self-hosted reasoning model, run in parallel) opencode finished about 30% sooner, while pi's diff followed the specification more closely and flagged an edge case the reviewer later confirmed. One run is a hint, not a benchmark.


### OMP configuration and probe

The kind registry and setup detection include `omp`. The model is passed through as `--model <provider/id>`, an explicit Soho effort maps to `--thinking` through `max`, and the model ID determines the displayed family. The upstream approval values for Soho `ask`, `edits` and `full` are respectively `always-ask`, `write` and `yolo`. The available probe selects `always-ask` explicitly. Soho adds no default model, automatic fallback, or integration installation. In isolated tests with legacy Herdr 0.9.5, OMP 19.1.1 on macOS and 19.2.0 on Linux both honored `--thinking high` over `defaultThinkingLevel: auto`. The managed dispatch requested high effort directly. The matching native launch with automatic effort enabled asked the classifier first and requested medium effort for the same prompt. [OMP CLI reference](https://github.com/can1357/oh-my-pi/blob/main/docs/cli-reference.md#launch-flags)

Legacy `spawn` accepts OMP when the winning MCP setting explicitly says `inherit`, the model is an exact `provider/model` ID, an effort is configured or supplied, and approvals are `ask`, `edits`, or `full`. It generates one `--approval-mode` option and refuses extra native arguments from configuration or after `--`. Fresh launches pass an absolute `--config` path for the packaged `templates/omp-managed-v3.yml`. Roles that declare `mode: read-only` use the packaged `templates/omp-managed-read-only-v1.yml`, which adds OMP approval denials for `write`, `edit`, and `ast_edit`. These denials are limited to the named tools. Shell, MCP, and other extension tools retain their own permissions. Soho verifies the selected file bytes before opening a pane and during reopen preflight. When the role's declared mode changes, reopen the worker to apply the matching policy. The overlay sets `retry.modelFallback: false` for retry-driven fallback, `contextPromotion.enabled: false` to prevent overflow-driven model promotion, and `task.maxRecursionDepth: 0` to omit `task` from the root tool list. The requested model and effort, approval mode, and inherited MCP servers retain their existing mappings. Reuse requires a versioned roster receipt linking the overlay and recorded approvals to the terminal and OMP session confirmed during startup, along with the generated approval option and explicit MCP choice. Soho checks the same name, kind, pane, terminal and native session during selection and again just before the roster update. Workers with a receipt for an older policy asset or incomplete identity need reopening before reuse and still occupy capacity. A verified idle worker with mismatched settings can produce the usual full-lane mismatch result. Same-kind reopen preserves recorded approvals and checks the overlay before closing the old pane. OMP watches the overlay, so policy updates need a new filename and installations must retain published versions while workers use them. A fresh legacy launch that displays OMP's provider sign-in wizard reports a blocked worker and leaves its pane available for setup. Explicit `soho compact` and `dispatch --compact` verify a fresh collapsed soft-compaction divider and wait for an idle or done state from the named target. A fresh `Nothing to compact` result allows dispatch to proceed. A terminal compaction error or insufficient proof stops dispatch. The headless probe uses `--no-tools` and runs separately from the legacy Herdr integration. In an isolated Linux run with OMP 19.2.0 and Herdr 0.9.5, manually adding `--no-tools` left the interactive worker without the session identity the managed launch requires. [Herdr OMP integration](https://herdr.dev/tui/docs/integrations/#omp)

Fresh Core launches require the same explicit MCP, model, effort, and approval choices and a verified managed policy and observer. Soho registers the worker after its private observer identifies a session for the exact Core terminal, PID, and launch generation. Core reuses no OMP worker and refuses OMP reopen before closing the existing terminal. For OMP dispatch, compact, and same-name reopen, use `transport=herdr`.

On legacy Herdr, a manual `/new` inside an OMP pane starts a different native session in the same terminal. The old launch receipt cannot qualify that session for reuse. Use `soho reopen <agent>` to start a fresh managed worker under the same name and record its new session. Legacy dispatch can confirm arrival from exactly one new composed-brief marker in the same regular OMP journal when the worker identity and roster row still match; the journal observation stays within the dispatch budget.

### Harnesses evaluated and not supported
- `fx` — Herdr has no `fx` kind; running it would need a per-pane workaround (no `agent prompt`, reported state that outlives the process). Revisit if Herdr gains a native kind.

## Probing a kind (`setup --probe`)

`setup --probe [--kind K --model M] [--timeout SECONDS]` answers "is this kind/model actually usable right now?" with one tiny non-interactive prompt per kind/model — no pane, no Herdr, no TTY, short timeout (`SOHO_PROBE_TIMEOUT` or `--timeout`, whole seconds ≥ 1, default 20 s; codex and agy default to 60 s; 0 is a usage error). Flags confirmed with each CLI's `--help` on 2026-09-23:

| Kind | Probe command | Notes |
|---|---|---|
| `claude` | `claude -p <prompt> [--model M]` | print mode |
| `codex` | `codex exec -m M <prompt>` | non-interactive subcommand |
| `grok` | `grok -p <prompt> --model M` | `-p/--single` prints and exits |
| `agy` | `agy -p <prompt> --model M` | `-p` = `--print` |
| `gemini` | `gemini -p <prompt> --model M` | assumed like agy (not installed on the 2026-09-23 test machine) |
| `cursor` | `cursor-agent -p <prompt> --model M` | print mode |
| `pi` | `pi -p --no-session <prompt> --model M` | `--no-session` keeps the probe ephemeral |
| `opencode` | `opencode run <prompt> -m M` | non-interactive run |
| `omp` | `omp -p --no-session --no-tools --approval-mode always-ask [--model M] -- <prompt>` | requires explicit `setup --probe --kind omp` |

The Agy probe sends an explicit model with a recognized effort suffix, such as `gemini-4-hydrogen-low`, and a provider-qualified ID directly to inference. Bare aliases and literal effort bases such as `gemini-4-hydrogen` use the Agy catalog. An exact listed ID wins, and unmatched selectors pass through unchanged. Catalog discovery and the prompt share the effective probe timeout. The JSON reports the model passed to the prompt.

Result per kind/model: `ready` (exit 0), `no-auth` (a login message — the user should log in before the probe is retried), `quota` (the same provider messages the wait detects, reusing that detection), or `error` (a timeout is an error). The `cause` never copies CLI text: it is a fixed category — `not installed`, `timeout after <N>s`, `not authenticated`, `quota exhausted` (with `; renews <date/time>` only when the renewal line carries a clock time, ISO date, or duration), or `exit <code>`; credential-shaped fragments are redacted (`redact_secrets`, including `sk-`/`pk-`/`rk-` hyphen keys). The CLI output itself is never printed. Without `--kind` it probes the other known kinds with the model `spawn` would use (`model.<kind>.worker`, then `model.<kind>`, else the CLI's own default; the rows carry `source: "configured"`), plus up to 5 own models of each installed `pi`/`opencode` from `--detect` (`source: "custom"`, in detect order; the rest are listed in `skipped_custom` as `{kind, id}` and probeable with `--kind K --model provider/model`). A missing executable is `error` with cause `not installed`.

## Custom providers: where `setup --detect` reads them

For the generic kinds, `setup --detect` lists the models the user declared in their own provider files, as `custom_models` (`provider/model`, with the highest declared reasoning level when there is one). Only ids and levels are read; `apiKey`, headers and env values never leave the files:

- **pi** — `~/.pi/agent/models.json` (or `$PI_CODING_AGENT_DIR/models.json` when that variable is absolute or starts with `~/`, as pi itself reads it): `providers.<name>.models[].id`, max level from the model's `thinkingLevelMap` (the highest non-null `low|medium|high|xhigh|max`).
- **opencode** — `opencode.json`: the project file first (its entries win on duplicate ids), then `$OPENCODE_CONFIG`, then `${XDG_CONFIG_HOME:-~/.config}/opencode/opencode.json`, then `~/.opencode/opencode.json`; each file is read in both formats — the current `providers.<name>.models.<id>` and the deprecated `provider.<name>.models.<id>` — and a model present in both counts once, with the current format winning. opencode declares no per-model reasoning ladder, so `max_effort` is `""`.

Malformed files degrade to an empty list (not a failure). The probe and spawn pass a `provider/model` straight through to the CLI's model flag; `$S model pi my-provider/my-model` shows how it would resolve.

## Install notes

```bash
herdr integration install claude
herdr integration install codex
# grok and agy: screen detection only, no integration target needed

# The official `herdr` skill lives at skills/herdr in herdrdev/herdr and is
# the same text the binary prints with `herdr --skill`. Install it globally
# and update it together with Herdr:
# Follow Herdr's official skill installation instructions.
# Compare the installed skill with `herdr --skill` after updating Herdr.
# Offline fallback: herdr --skill > ~/.agents/skills/herdr/SKILL.md
```
