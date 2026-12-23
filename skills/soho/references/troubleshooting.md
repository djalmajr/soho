# Troubleshooting and lessons learned

## `wait` or `collect` warns that a worker left a local commit or switched branches

- **Symptom:** `wait` or `collect` prints `left a local commit` or `switched ... from branch ...` and settled `wait` JSON includes `head_moved`; status and exit code remain unchanged.
- **Cause:** the tree recorded after dispatch changed branch or moved to a HEAD absent from all local `refs/remotes/*` refs; the check reads ref containment, without fetching or reading commit contents (only the new HEAD's subject line, to name the commit), and remote-ref freshness limits that distinction. The worker and the orchestrator commit with the same Git identity, so the warning cannot prove who made the commit: when the subject is your own commit, ignore it.
- **Do:** inspect the recorded tree before integrating and let the orchestrator decide how to keep or undo the change. Never ask the worker to reset it automatically; workers still must not commit. Exclusive creation of `<sidecar>.git-checked` permits one comparison attempt, and `git_checked` in the sidecar records a successful comparison. Existing markers, creation failures and unavailable Git are silent; the permanent marker prevents retries even if the creator dies before warning. `clean` removes it with its sidecar.

`spawn` skips Codex's active startup update menu with one `Escape` and reads the screen again; a persistent menu remains `blocked_at_startup` (exit 7), while a menu quoted above the composer receives no key. Update Codex yourself when no Codex agent is running.

Observed failures while building and validating this skill (2026-09-20, Herdr 0.9.1, macOS). Each entry: symptom → cause → what the skill does now → what you should do. Read this before changing the script or adding a kind.

## Worker says it wrote the report, file never appears

If a Codex worker opened with `spawn --cwd` registers copies or processes in another repository's state directory, check `[shell_environment_policy] include_only` in `$CODEX_HOME/config.toml` (default `~/.codex/config.toml`): `doctor` warns for Codex roles or lanes when no pattern allows `SOHO_REGISTRY_DIR`; add `"SOHO_*"` yourself so commands inherit the pane's resource-registration hint.

- **Symptom:** the agent replies with the report path; `collect` falls back to terminal output; `ls` shows nothing. Codex prints `zsh: operation not permitted: …/.agents/…`.
- **Cause:** Codex's `workspace-write` sandbox allows the repo root, `/tmp` and `$TMPDIR` but **denies its own config roots `.agents/` and `.codex/`** (tested: `.claude`, `.cache`, `.tmp`, `.worktrees`, `node_modules/.cache` and `.soho` are writable).
- **Now:** state lives in `<repo>/.soho/`. Never move it under `.agents/`. With `SOHO_DIR`, make sure every kind can write there.

## A working worker has no new output

`wait` samples working output at most once per minute for its idle alert, ignores timer, spinner, token/context and clock changes, and warns once per task per process after `idle_alert_minutes` (default `20`, `0` disables); its terminal JSON includes `idle_alerts`. The alert also writes `wait/<agent>.idle-alert`, so `status` shows it while the task lasts: the state stays `working`, the cause column reads `idle: no new output for <N> min`, and a JSON row gains `idle_minutes`. Read the pane with `herdr agent read <agent> --source visible` (under `transport=hc`, `hc read <agent>`) to decide whether a long command is stuck; the alert sends no input and does not stop the worker. A state or substantive output change resets the observation timer. The older `stuck_warn_minutes` probe warning remains independent and can also appear.

## `dispatch --wait` returns `done` while the worker is still working

- **Symptom:** `wait_status: done`, `report_exists: false`; the pane shows the agent still calling tools (Codex during MCP calls).
- **Cause:** Herdr waits for a *lifecycle state*, not a turn. Integrations flicker `idle`/`done` mid-task. `agent get .revision` does **not** change with the screen, so it is useless as an activity signal (tried; failed).
- **Now:** `dispatch` keeps polling for the report file until the agent is not `working` **and** the visible screen checksum has been stable for `SOHO_SETTLED_GRACE` seconds (45), or the timeout is spent.
- **Do:** never `release --close` before the report exists. Closing the pane kills the worker mid-task; two test runs were lost this way.

## `agent start` returns `agent_not_ready` (exit 7)

- **Cause:** a startup dialog: Codex update prompt, login, workspace trust.
- **Now:** `spawn` records the agent, returns focus to the pane that had it when focus is still on the new pane, prints the visible screen, exits 7. Ask the user, then `herdr agent send-keys <name> …` and `herdr agent wait <name>`. The roster entry is valid; `dispatch` works after the dialog is cleared.

| Recognized dialog | Grok first-run trust | Codex hooks review |
| --- | --- | --- |
| Hint names the key; ask the user first | `y`: Yes, proceed (y) | `2`: Trust all and continue |

## Codex CLI updates itself at start; the pane exits right after `spawn`

- **Symptom:** the pane exits right after `spawn`; the screen shows the update lines (`Updating Codex via …`, `Please restart Codex`).
- **Cause:** the codex CLI can update itself at start and then exit — the process that Herdr started is not the one that runs the session.
- **Now:** right after a successful start, `spawn` watches a 5 s window. When the kind's update marker is on the screen it waits for the agent to go gone (until the spawn timeout) and relaunches it once, in the same pane with the same args (`'<name>' (<kind>) updated itself at start and exited; started it again`). An agent that exits right after start **without** the marker — or on the relaunch — makes `spawn` exit 4 with the last screen lines (up to 5, ` / `-joined); the pane stays open for inspection and no roster line is written.
- **Do:** on the second exit, read the screen — usually an interrupted update or a login prompt; verify the codex CLI by hand before spawning the team.

## Codex with `mcp: none`: `timed out waiting for agent startup` and an empty screen

- **Symptom:** the `spawn` of a `codex` worker with `mcp: none` ends with `timed out waiting for agent startup (cli:agent:start)` and `last screen lines:` empty. The pane closed before codex drew anything.
- **Cause:** `mcp: none` turns off each enabled server of `codex mcp list --json` with `-c mcp_servers.<name>.enabled=false`. codex 0.163.0 refuses the whole config when an override names a server that is not under `[mcp_servers.*]` of `~/.codex/config.toml` (it comes from another layer, such as a plugin): ``invalid transport in `mcp_servers.<name>` ``.
- **Now:** `spawn` runs `codex <overrides> mcp list --json` once before it opens the pane. A server the check names is taken out of the overrides and the check runs again; the worker opens with the others off and `spawn` warns once (stderr and `friction.log`): `codex cannot turn off MCP server(s) <a, b> for '<name>' (they are not defined in its config.toml); they stay on, the others are off`. A check that fails without naming a server, or times out, warns `codex could not list its MCP servers (override check …)` and the worker keeps the user's servers.
- **Project servers (DJA-418):** an override that names a server defined only in the project's `.codex/config.toml` passes the check (`codex mcp list` accepts it), but the TUI dies at bootstrap: `Error: account/read failed during TUI bootstrap: … failed to load workspace requirements (code -32603)`. codex reads the project's config from its process cwd, so `spawn` lists the servers twice: in the worker's cwd (`--cwd`, or the spawn's) and in an empty temporary directory, removed right after. A server on in the first listing and absent from the second gets no override and no check, and `spawn` warns once (stderr and `friction.log`): `codex cannot turn off MCP server(s) <a, b> for '<name>' (they are defined only in the project's .codex/config.toml); they stay on, the others are off`. This warning is separate from the plugin one; both can appear. A second listing that fails warns `codex could not list its MCP servers (neutral listing …)` and the worker keeps the user's servers. When the temporary directory itself sits under a project with its own `.codex/config.toml` (a `TMPDIR` inside a repository), the second listing would not be neutral: `spawn` warns `codex could not list its MCP servers (neutral listing: the temporary directory is inside a project with its own .codex/config.toml)` and the worker keeps the user's servers; point `TMPDIR` elsewhere. A relative `CODEX_HOME` takes the same path (`neutral listing: CODEX_HOME is not an absolute path`), because codex would resolve it against each process's own directory.
- **Last screen lines:** a start that fails, or an agent that exits right after start with an empty screen, reads the pane itself (`herdr pane read <pane> --source recent-unwrapped --lines 40`), so `last screen lines:` shows what the CLI printed even when the agent never registered.
- **Do:** to run with those servers on without the warning, `--mcp inherit` on the `spawn`, or `lane.<lane>.mcp=inherit`.

## Peer `send` exits 15: reconcile delivery before retrying

Exit 15 means delivery is uncertain: the prompt was submitted once, but the supported receipt checks did not prove consumption. It may still be in the composer or an unobservable queue. A recognized queued outcome is separate: exit 0 and `queued` mean the CLI accepted it for a later turn, not that the model processed it. Stalled Codex queue success checks available recent history for refusal first; stalled Claude/Pi queues retain uncertainty, and a matching readable refusal wins with exit 18. See [Peer messages](../../../docs/guide.md#peer-messages) for receipt scope, bounds and provider policy.

Read the target pane and reconcile this attempt's exact message ID or a receiver reply before retrying; uncertainty is not proof of nondelivery and never triggers an automatic text resend. The ordinary exit 15 diagnostic appends `screen saved to <state>/wait/send-<id>.screen` only after saving its last successfully read visible screen. This is the last observed frame, which may precede a later redraw. Assignment uncertainty instead labels its saved snapshot `pre-submit screen saved to ...`; it describes the screen before submission and cannot prove the assignment arrived.

An absent artifact path is expected when no screen was available, saving failed or the directory was unsafe. HC assignment delivery has no screen; CLI `send` is unsupported under HC, and NOWRITE creates no artifact. Do not infer delivery or fabricate a diagnostic from a missing file. Keep saved screen contents private: Unix diagnostics use 0600 files and an owned 0700 directory, while Windows inherited ACL access needs separate native validation. Read the reported file locally and the metadata-only delivery status, then decide whether another submission is necessary after reconciliation.

## `send` exits 18 with `refused the message (refused-…)`; a pane holds a refused peer message

- **Symptom:** `soho: send: <target> refused the message (refused-…); the refused text stays in its input until someone clears it` (exit 18), `refused` in `peer-messages.tsv`; the target's screen shows `UserPromptSubmit operation blocked by hook:` and a line `[soho:peer-refused:<id>] <result>` (an older receiver prints the previous `[soho:peer-refused] #<id> <result>` line, which `send` recognizes too). Afterwards that pane's input box holds `[Pasted text #1 +N lines]`.
- **Cause:** there is no authentication — peer messages travel only between one developer's own machines, and the receiver's hook (Claude Code, Codex or pi, installed by `soho setup`) refuses only two things: `refused-inbound-off` (the target project has `inbound=off`: it is the project's policy, and no sender configuration overrides it), and `[soho:peer-refused] prompt-too-large` (the prompt is over 4 MiB: send it in smaller parts). `send` exits 18 for the size refusal too when the line is new (more of them than before the prompt, or a new transcript entry).
- **Do:** read the receiver's `peer-inbound.tsv` (user configuration directory) and run `soho doctor` there. Fix the cause: set the target project's `inbound` back on (it is read in the target's own configuration), or send the prompt in smaller parts. `Ctrl+C` in the pane clears the refused text from the input; until then the next message joins it and both are refused. Never press Enter on it, and `send` never does. `doctor` also names the leftovers of the earlier signed design — `inbound_auth`/`inbound_allow` lines in a configuration file, a `peer-keys/` directory and a `peer-inbound-seen.tsv` under the user configuration directory: delete them.

## Focus jumps while you are typing

- **Cause:** `herdr agent start` focuses the pane it starts, even after a `--no-focus` split. Spawn used to follow that by focusing the caller pane and tab, including after you had already moved.
- **Now:** spawn remembers the focused pane and puts focus back there only when it is still on the pane just started. Any other focused pane is left alone. `regrid` does not run `tab focus` on the caller's tab; if a move changed focus, it is put back on the pane that had it before the regrid.

## Worker refuses a command from the brief

- **Symptom (Codex):** `rm -f style commands are not permitted` although approvals are `-a never`.
- **Cause:** the worker CLI has its own command guard (here a Codex `approvals_reviewer` guardian). It is independent of Herdr and of this skill.
- **Do:** briefs must not depend on destructive shell idioms; let the worker choose the tool. If a guard blocks something essential, report it as `skipped + reason`, do not fight it.

## A worker sandbox cannot run a required external runtime

A runtime that works in the orchestrator shell can still be missing or denied in a sandboxed worker. `full` tool approvals do not lift the Codex `workspace-write` sandbox. Request a minimal capability probe explicitly in the brief, keep the exact command and error, and stop repeating identical denied attempts. Run the blocked gates externally against the same source revision and attach command/hash/log evidence in an amendment. The reviewer must verify that evidence; unresolved `[partial]` gates still fail the effective verdict. A reason-bearing `[env]` item records an environment-only limit and the exact host command without that verdict change; the softer env warning still requires host, CI or native proof, and failing checks remain partial. See [Windows Codex runtime gates](kinds.md#windows-codex-runtime-gates).

## Worker spends its first minute reading rules

- **Cause:** the role is the first *message*; the worker's harness still loads the project `CLAUDE.md`/`AGENTS.md`, hooks and memory first. Codex on this machine read every ai-memory `_rules/*` page before touching the brief.
- **Do:** budget 1–3 minutes of startup per worker in `--timeout`; do not treat it as a hang.

## Doctor or inventory advises missing orchestrator registration

- **Symptom:** `an apparent orchestrator is not registered; run soho init in its pane`. Inventory prints it once on stderr after successful JSON output; doctor emits a normal warning for its current strict project and runtime caller session. Init's pre-registration check skips this suggestion without suppressing its other warnings.
- **Cause:** in a project and session opted into `inventory=show` or `hidden`, a local unambiguous known-kind terminal matches `orchestrator_name` or its hyphen suffix, has no raw roster row claiming its pane and no valid record bound to that exact terminal, and answers a fresh known live state. A record on another pane does not cover this terminal. An ordinary terminal with the matching name can trigger the heuristic; it is not caller verification.
- **Do:** run `soho init` from the pane intended to orchestrate. The advisory itself never registers, repairs, writes state or reads the unregistered terminal's screen. It checks existing source/record bindings and fresh state during the invocation, leaving a window for later terminal changes. Off mode, unsafe or corrupt sources, and gone, unknown or unavailable state suppress advice; silence alone does not prove registration.

## `roster`/`clean` print nothing and exit non-zero

- **Cause:** `set -o pipefail` plus `grep -v '^#'` on a roster with only the header. Fixed by `roster_rows()` (`|| true`). Keep using it for any new roster read.

## Hook-trust and workspace-trust bypass flags

- Adding Codex `--dangerously-bypass-hook-trust` (and similar) to the `approvals: full` mapping was rejected by the Claude Code auto-mode safety classifier while editing this skill, and it is a real risk on repos you do not own. The mapping deliberately excludes them. Users pass such flags after `--` when they accept the risk.

## Orchestrator never noticed the workers were done

- **Symptom:** workers finished in 20 s; the orchestrator polled for two minutes.
- **Cause:** a hand-written loop watching `agent get` for a specific state (`blocked`) instead of the report file. The file is the contract.
- **Now:** `dispatch` (default wait), `wait <agents…>`, `status <agents…>`. Never poll state by hand.

## `wait --wake` armed, but the orchestrator was not woken, or woke with no report

- **Symptom:** after `soho wait <agent> --wake` and the end of the turn nothing arrived; or the note arrived and `soho wait <agent>` shows a status other than `done`.
- **Cause:** the armed child runs the wait's probe (`wait … --observe`) and exits with its code — 0 when every agent settled `done`, 9 at its timeout with no report, 6, 7, 11, 14 or 15 for a worker that ended, blocked, ran out of quota or failed — and that exit note is the only wake. The child is started with `outlive_parent: false`, so it is meant to end with the orchestrator's program (Core's behavior, not checked in this repository); an armed wake does not survive the orchestrator's terminal. A live child of the same name that the orchestrator recorded answers `already-armed` and starts nothing; when another orchestrator's live terminal holds the name, the new child takes the next free suffix (`-2`, `-3`, …) and the `armed` line names it. The child gets the orchestrator's state root only through `SOHO_STATE_DIR`: when the orchestrator's environment sets `SOHO_STATE_DIR` or `SOHO_DIR`, the child receives the orchestrator's resolved root as an absolute path (a relative value is resolved first), so it reads the same roster; when it does not, the child resolves the project's `state_dir` or the default from the orchestrator's working directory. No other `SOHO_*` variable is forwarded (for example `SOHO_WAIT_POLL_MS` or `SOHO_DIR` alone): the child polls at its defaults. A state root that is not absolute or holds a CR or LF makes `--wake` exit 2 before it starts anything.
- **Now:** `--wake` prints one JSON line, `armed` with the child's terminal and name or `already-armed`; an agent whose report is already complete gets an `already-complete` line and is not armed, and when no agent is left the line is `not-armed` and no child starts, so no note will come; on the legacy TUI it exits 2 and starts nothing. Every candidate name the arming search visits gets the finished-removal step first: a finished child of that name that belongs to the orchestrator is removed best effort, so a re-arm after the orchestrator's own suffixed child finished arms again instead of answering `already-armed`.
- **Do:** when the note reports the agent done (exit 0), run `soho wait <agent>` once: it shows the real status and settles a done report. That wait may still exit 16: the wake never runs the `Hard verify:` lines. On a checkpoint note (exit 9, no report yet) do not run the foreground wait: arm `--wake` again with a longer `--timeout`. On `already-complete` or `not-armed`, run `soho wait <agent>` now. On `already-armed` the earlier child is still running (`hc get <name>` with the name the line gives) and its note will come. On the legacy TUI wait in the foreground.

## `approvals: ask` did not block

- **Cause:** `ask` is the CLI's own default. On a machine where Claude Code runs with `defaultMode: auto`, nothing prompts. Forcing a prompt requires the native flag (`-- --permission-mode manual`).

## Install a specific source revision

Use a verified native release binary, or build an explicitly selected checkout with Go. Skill loader installers are separate external tools; their branch/ref limitations do not require a project runtime fallback. Keep source revision and binary hashes with installation proof.

## `spawn` fails with `agent_pane_busy` right after the split

- **Cause:** the new pane's shell had not reached its prompt (zsh init with plugins takes 1–3 s) when `agent start` ran.
- **Now:** `spawn` retries `agent start` once per second for 15 s on that error before giving up.

## Three workers ended up stacked in one column

- **Cause:** always splitting the caller pane; after the first right split the caller is narrow, so every later split goes down.
- **Now:** `spawn` splits the largest pane among caller + workers along its longer side (2x2 with three workers on a wide tab). `layout=tab` moves workers to their own tab when the caller must stay large.

## One column became a stack of strips while another stayed whole (2026-09-21)

- **Seen:** after a few `release --close`, the operator's tab had the caller full height on the left and 3–4 thin strips on the right.
- **Cause:** the anchor was chosen by counting columns (`group_by(x)`), not by area, and released panes were never re-placed in `layout=split`.
- **Now:** the anchor is the candidate with the largest **area** (fractions of the tab, rounded to 2 decimals so 107/106-column pairs tie; a worker wins a tie over the caller), halved on its longer side; a pane that would end below `split_min_pane` is never split. After every spawn/release, `regrid` rebuilds the caller's tab as an exact grid over caller + workers, caller top-left in the least crowded column. Panes of other origins in the tab keep their slot in the split tree. `layout-plan` prints the decision (`anchor`, `direction`, `reason: largest-area|full|min`, grid).
- **Capacity:** `max_workers` (default 3, orchestrator not counted) live workers at once; `spawn` past it exits 8 with the live names — release a finished worker or reuse an idle one. `split_max_panes` (default 4, caller included) per tab. Beyond it, or when nothing can be halved above `split_min_pane`, the worker goes to a herd tab (`<state>/herd-tab`: `tab_id`, label, `auto|manual` per line, dead tabs pruned on read). `release --close` in the caller's tab frees the slot; workers are not pulled back from herd tabs.
- **Declared columns:** `pane_columns` (like `1,2,3`) declares the caller tab's columns: the regrid builds that shape over caller + workers (the caller alone in its first declared column), `pane_overflow` sends the panes beyond the declared total to the last declared column (`last-column`), to new columns to its right (`new-column`) or to a herd tab by capping the caller tab at the declared total (`tab`); `last-column`/`new-column` leave the caller tab uncapped, and while the first declared column is a lone row the caller is not an anchor candidate. An empty or invalid `pane_columns` is the default grid; `soho doctor` reports the declaration.

## Herd tabs were all called `herd`, `herd-2`… (2026-09-21)

- **Seen:** with two waves running, the operator could not tell which tab held what and renamed one by hand to `wave 2`; the next regrid would have renamed it back.
- **Now:** automatic labels are composed from the roles in the tab (`herd_label`, default `{roles}` → `impl+rev`, `impl+rev 2`; cut to `herd_label_max` = 16) and recomputed after every spawn/release/regrid. `spawn --tab-label "wave 2"` / `tab-label "wave 2"` pin a manual label. Before recomputing, the skill compares the live label with the last one it wrote (stored in `<state>/herd-tab`): a difference means a rename done in Herdr, and the tab becomes `manual`. `tab-label --auto` reverts.
- **Gotchas:** the state file stores an unknown label as `-` (a tab-separated empty field is swallowed by `read`); `--tab-label` always places the worker in that herd tab even when the caller's tab has room; a `--tab-label` that matches an `auto` tab adopts it as manual. The old one-column state file is migrated on first read: a live label still matching `herd`/`herd-N` is `auto`, anything else is treated as a hand rename.

## `regrid` in the caller's tab: Herdr refuses same-tab moves

- **Measured:** `herdr pane move P --tab <its own tab> --split … --target-pane C` returns `changed: false, reason: same_tab`.
- **Now:** the workers are moved to a temporary tab (`herd-park`) first — the caller's tab collapses to the caller alone — then moved back around the caller with computed ratios; the park tab closes itself when its last pane leaves. Pane ids are preserved inside a workspace and foreground processes survive (measured with `sleep` and live agents). If a move back fails, the error names the park tab: the workers are alive there; `herdr pane move <pane> --tab <caller tab> --split down --target-pane <caller>` brings one back by hand.
- **Gotcha (fixed):** BSD `seq 1 0` prints `1 0` instead of nothing, so a column with a single row crashed pass 2 (`cells[idx]: unbound`); the grid loops are arithmetic now. `regrid` failures inside `spawn`/`release` run in a subshell and only warn (see `friction`).

## Worker in a worktree cannot write the report

- **Cause:** the report path is under the main repo; sandboxes limit the worker to its own cwd (+ `/tmp`).
- **Now:** only a codex worker whose approvals are not `unsandboxed` and whose cwd cannot hold the state dir uses `$TMPDIR/soho/<ws>/reports/` for its brief, report and task report; other workers keep composed briefs in state `briefs/` and report/task-report files in state `reports/`. `report_volatile: true` identifies the scratch route, and wait/status create a mirror only when the task settles as done with a non-empty scratch report, using a temporary file plus an exclusive link through the state-rooted destination directory. Existing destinations are never replaced, linked/non-directory state `reports/` is refused, and no digest record or refresh is used. If scratch is gone, they recover the protected mirror.

## `wait` reported `blocked` once for a worker that went on working

A stable report with a working pane stays pending in `wait` and blocking `dispatch`; an `idle` or `done` edit task also stays pending when its recorded Git delta or untracked files have mtimes newer than the report, restricted to effective Owned files when present. Both holds use `report_working_max` (default `600`, `0` restores immediate completion); exceeding the cap prints a warning, and missing metadata, Git/stat failures or missing/unreadable panes preserve completion. A complete report for the recorded role (the reviewer first line, the validator's validation line, or a `## Files changed` section, per role) that keeps the same bytes while the pane works settles sooner, after `settled_grace` (default `45`), with a stderr line naming that reason (or at the cap with the cap line when `report_working_max` is the smaller bound); a still-changing report, an incomplete shape, a role whose contract names no shape and an unknown role keep the cap. Once settled, the same report identity skips later files checks, while the pane check remains. `status` uses the same evidence and existing stability timer read-only and answers the same decision: while the pane works, a report complete for the recorded role reads as final once that timer passes `settled_grace` and any other stable report once it passes `report_working_max`; until either ceiling it shows `working` with `report draft: pane working` or `report draft: files changed after it`. It mirrors scratch reports only on `done`. A new `dispatch` with pre-send state checks enabled refuses a `working` or `blocked` target with a current task-report path (exit 10), even when that report exists and may be a draft; wait for the worker, send an amendment with `--amend`, or explicitly allow typing mid-turn with `--queue`. A second `--queue` while the target's earlier queued prompt is still pending is refused the same way (exit 10, nothing sent, the pending marker and task state untouched): wait for the worker (`soho wait <agent>`) before queueing the next brief; a marker whose seq changed or an idle worker never blocks. A `wait` done after the cap confirms the report, not that the pane is free: check the pane (`herdr agent get <agent>`) and dispatch once it is `idle` or `done`.

- **Cause:** approval UIs flash briefly; a single `blocked` sample is not proof.
- **Now:** two consecutive probes (≈6 s) are required. With `auto_approve=on` the default option is sent and the wait continues.

## Evidence references in a report: what `wait` checks

A report can point at the source line behind a test or mutation claim with explicit entries: ``- Test reference: `relative/path:line` → `test name` `` under a column-zero level-two `## Tests and checks` heading, and ``- Mutation reference: `relative/path:line` `` under `## Mutations` (both titles match case-insensitively). The markers, the single spaces and the ` → ` arrow are literal. The location is one backtick-quoted `path:line`: a non-empty slash-separated tree-relative path (no leading slash, backslash, colon or control character, and no empty, `.`, `..` or `.git` component) with a bare positive decimal line. A test name is non-empty, with no control character and no surrounding whitespace. The section ends at the next ATX heading, nested ones included; fenced code, HTML comments, indented or quoted lines, prose, entries under the wrong heading and reports without these sections are ignored. At most 64 entries are processed, valid or malformed: a further entry only sets `truncated`.

`wait` checks the parsed entries against the worktree recorded by the accepted dispatch, read-only, and adds an `evidence_references` object to its settled line: `checks` (one object per entry in report order, with `report_line`, `kind`, `path`, `line` and `result`), `malformed_lines` (one-based report lines of the malformed entries) and `truncated`. A result is one of five fixed strings: `verified`, `file-not-found`, `line-not-found`, `test-name-mismatch` and `not-checked`. `verified` means the file and the line exist and, for a test reference, that the line carries the exact, case-sensitive test name as literal text; the file is resolved through the worktree's Git inventory, never through the report's own spelling. It is a claim check, not execution evidence: nothing named by the report runs. `not-checked` is an abstention, not a pass or a failure: there is no usable accepted dispatch context (a missing, stale or foreign sidecar, another report's pointer, a role that is not an edit role, an unaccepted submission, a `not-received` arrival), or the audit cannot check that entry (ambiguous path, Git metadata, symlink, special file, unstable identity, non-text file, or a line past the bounded read). `file-not-found` is a path absent from the inventory, `line-not-found` a line past the end of an existing file, and `test-name-mismatch` an existing line without the exact name.

A malformed or contradicted entry adds a nonfatal warning to stderr: it carries report line numbers and the fixed result words, never source content, and changes neither the status, the exit code nor the verdict. `not-checked` warns nothing. A report with no entries has no field; the field appears on a normal `wait` settlement and is forwarded unchanged by a blocking `dispatch` and by its duplicate-dispatch result, while the `--observe` probe of `--wake` never carries it. The report text itself is never executed: the `Verify:` lines of the brief are a separate path, run once by `wait` for the roles it covers.

## A report omits worktree changes it did not cite (`uncited_changed`)

The settle diff audit compares the report's `## Files changed` claims with the changes it attributes to the task in the recorded worktree. Claims come only from `Files changed` sections: the backticked entries of `Files changed`, `Arquivos alterados`, `Arquivos modificados` and `Arquivos mudados` (case-insensitive, any heading level), normalized to tree-relative paths, an entry outside the tree dropped. An exact claim covers its file; a claim with a trailing separator covers the files under it only when that directory exists in the tree, and by whole path component (`src` does not cover `src2/a.go`).

The change set is the worker-attributable one: content changes since the recorded head that happened after the dispatch (or differ from the dispatch snapshot), new untracked files and snapshot-only changes. A change made before the task, a file whose content did not change and committed drift (which joins the comparison only afterwards) are not part of it, and only the recorded worktree is read. When a changed file has no claim, the `wait` line gains `uncited_changed`, the complete sorted list, and stderr gets the warning `report of '<agent>' omits worktree changes it did not cite: <names>` (the warning names at most ten, then `… (+N more)`).

Only `Files changed` sections make claims: naming a file in another section never covers it, and a report without a recognized section reports nothing. A recognized section with no valid claim leaves every changed file uncited. The audit runs once per recorded edit task, and it says only that the report's own file list omitted a task-attributed change, not whether that change is right or in scope.

## `wait` returned `settled-no-report` while a worker's background shell was still running

- **Symptom (claude):** `wait` returns `settled-no-report` (exit 6) about `settled_grace` seconds after the worker's turn ends; the screen shows `✻ Cooked for 7m 37s · done 2:47 PM · 1 shell still running` or `… · 2 monitors still running`, and the footer ends with `· 1 shell` or `· 2 monitors`. Both tasks can be listed with a comma (`… · 1 shell, 1 monitor still running`, footer `· 1 shell, 1 monitor · ← 3 agents`), and a narrow pane can wrap the summary so that `running` sits alone on the next line (`done 7:28 PM · 1 shell, 1 monitor still` / `running`). The report appears minutes later.
- **Symptom (opencode, GitHub #549):** the same verdict on the same case, and the prompt footer counts the live children beside the shortcut of the first child session: `↓ 1 shell` (plural `↓ 2 shells`), with the script and subagent counters ahead of the shell counter when those run too (`↓ 1 script · 1 subagent · 2 shells`) and the usage or the shortcut hint of the same row after it. A custom shortcut or another layout renders different text, so the shipped pattern misses it; set `background_patterns.opencode` for the footer that worker prints.
- **Cause:** Herdr sees the worker idle, but the worker still has a task of its own running: Claude Code resumes by itself when the background shell or Monitor ends and writes the report then. OpenCode counts the same live tasks in its footer and can also stay idle once the shell ends, because nothing wakes it; then the footer stops counting and the regular `settled-no-report` outcome returns, which is the right answer for a worker that never wrote a report.
- **Now:** `background_patterns.claude` and `background_patterns.opencode` (both shipped; one RE2 regular expression per kind) are checked right before `wait` would return `settled-no-report`. The claude pattern, another kind's pattern, and any explicit override of `background_patterns.opencode` match against the last 15 non-empty lines of the visible screen, each line alone or joined to the next one by a space (a wrapped line). The shipped opencode default is anchored to the footer row: the last non-empty line, or that row joined with the line above it only when the match itself spans that wrap, so a transcript line quoting the counter, even immediately above the footer, does not hold a report-less worker. Either way the wait keeps waiting for the report until `--timeout`, and prints once per `wait` and agent `'<agent>' is idle with a background task still running ("<match>"); waiting for its report`. `status` is unchanged.
- **Do:** other kinds have no pattern: wait for the report file (a `settled-no-report` is not proof that the worker ended), or set `background_patterns.<kind>` for the text that kind prints. An expression that does not compile is ignored and `doctor` warns. Workers should wait for their own background gates before ending the turn.

## A foreground browser or server blocks a worker

- **Symptom:** the worker stays `working`, the pane shows browser or server output, and `wait` reports a stuck screen, an idle alert or a timeout/checkpoint (a chatty foreground process keeps the screen moving, so the stuck-screen warning is the outcome you may not get). When the sampled screen shows browser or server output, `wait` adds `Browser or server output is still visible. If a foreground process is blocking the turn, use soho procs stop <pid> for a verified process you started and registered`. A stuck-screen warning or idle alert includes the advisory in its message. At a checkpoint or timeout, the next line names the affected worker. Verify the PID before stopping a process.
- **Inspect:** read the worker screen with `herdr agent read <agent> --source visible` or, under `transport=hc`, `hc read <terminal-address>` using the worker's address from the roster. Use `soho procs` to check any PID the worker registered for this task.
- **Recover:** if the worker can act, have it stop its own registered child with `soho procs stop <pid>`. Keep the worker tracked while investigating. If you decide to abandon the slice, follow the [abandon flow](#a-worker-sits-stuck-without-a-report-the-abandon-flow). Leave unverified PIDs alone. Retry with an approved nonblocking tool or a detached process, immediate PID registration, and a bounded readiness check.

## Codex worker: `wait` returned `settled-no-report` and the pane shows `Hooks need review` or the hooks table

- **Now:** with `hooks_review=trust` (default) `spawn`, `dispatch` and `send` approve the screen before typing (`<command>: trusted <n> codex hook(s) …` on stderr); with `hooks_review=block` they type nothing and exit 7 (`spawn`, `dispatch`) or 17 (`send`); a `wait` that still ends `settled-no-report` carries the screen in `screen` and says `agent '<agent>' is on codex's hooks review screen; …` — answer it (`2. Trust all and continue`) or set `hooks_review=trust`, then dispatch again.

## `auto_approve` loops on the same dialog

- **Symptom:** with `auto_approve=on` the worker keeps re-asking the same dialog (a prompt the default "yes" does not resolve).
- **Cause:** the dialog is not an approval the default option answers; sending the key again brings it back unchanged.
- **Now:** after each auto-approve, the visible screen (digits and progress glyphs normalized) is hashed with a repetition count (`<state>/wait/<agent>.approve-screen`): the same dialog a **third** time in a row stops the auto-approval — `auto_approve: the same dialog came back 3 times for '<agent>'; leaving it blocked` — and the wait ends `blocked` (exit 7) with the dialog in the JSON `dialog` (the last 20 non-empty visible lines). A different dialog resets the counter; `max_auto_approvals` still bounds the total answers per dispatch.
- **Do:** read the pane and answer by hand (`herdr agent send-keys`), or `release --close` the worker if the dialog is hopeless.

## Nested orchestrator on Codex: `Operation not permitted`

- **Cause:** the Codex `workspace-write` sandbox blocks the Herdr control socket, so every `herdr …` call from inside a Codex pane fails.
- **Do:** run nested orchestrators on `claude` (validated), or Codex with its sandbox disabled via `args.codex` if you accept that.

## Codex worker: `listen EPERM` on 127.0.0.1

- **Cause:** with `approvals: full` a Codex worker runs `-s workspace-write`, whose sandbox denies network access — binding a local port included. A test that starts a server (`node:http` on `127.0.0.1:0`, a local database on a port, a local workers runtime) fails with `listen EPERM: operation not permitted`, and the worker can report the slice as done without ever running it (verified with `codex sandbox` 0.156: EPERM by default, `listen ok` with the key below).
- **Do:** in the brief, say that such tests do not run in the Codex sandbox: the worker marks the item `partial` and the orchestrator runs them. If you accept network access (not only localhost), give it only to the readers: `role.<role>.args=-c sandbox_workspace_write.network_access=true` (with `lanes=off`, and only when that role is configured with kind codex — see "A claude worker resumed the orchestrator's conversation") or `lane.<name>.args=-c …` (lanes on, for workers whose effective kind matches the lane kind. Doctor warns about scoped keys that the current lane mode cannot apply). `args.codex=-c sandbox_workspace_write.network_access=true` stays the option that applies to every worker of the kind.

## Codex worker: `git mv` and `git checkout -- <file>` fail on `.git/index.lock`

- **Symptom:** a codex worker's git commands that rewrite the index fail on `.git/index.lock` (`operation not permitted`) although the repo root is writable.
- **Cause:** the `workspace-write` sandbox allows the repo root but **cannot write under `.git`**; `git mv` and `git checkout -- <file>` both write the index.
- **Now:** the composed prompt of a codex worker carries the note `Your sandbox cannot write under .git: do not run git mv, git checkout, git add or git commit. Describe renames and restores in the report; the orchestrator runs them.` (absent when the opening args carry `danger-full-access`).
- **Do:** the worker describes renames and restores in the report; the orchestrator runs them. The same sandbox denies network — see "Codex worker: `listen EPERM` on 127.0.0.1".

## QA worker stopped at sign-in

- **Cause:** the orchestrator wrote guessed credentials into the brief. The seed script (`scripts/seed-dev.ts`) defines the real ones.
- **Do:** verify every credential, URL, port and fixture named in a brief before dispatching (`git grep`, read the seed). Cheap for you, expensive for a worker that has to stop.

## Roster column mix-ups

- `agents.tsv` columns are: name, pane, kind, role, family, created_pane, cwd, started, and, on lines written by a current `spawn`, model, approvals, roles, lane, burst (column 13, `burst` for a temporary worker of the flex mode, else empty) and args (column 14, the configured native args the worker opened with), followed by opening effort and MCP choice. The oldest rows stop at `started` (8 columns). Column 4 is the current role. `roles` is a comma-separated history (`scouter,implementer`). Column 12 is the lane (`build`, `explore`, `review`, `read`). `reuse_workers` once compared the family with the cwd. Read columns by name in comments when adding code.
- With `lanes=off` and `multi_role=on`, cross-role reuse requires matching kind, cwd, resolved model, recorded opening effort and configured native args, plus a compatible MCP choice and approvals at least as high as requested. Grouped reuse requires exact approvals. A worker with edit history cannot take a review role.

## Orphan lines in the roster (a line of an agent that died)

- **Named lane spawn:** when a compatible idle worker has a different name, a new explicit name requires room in both the lane and the caller-adjusted `max_workers`. At capacity, spawn preserves the existing worker and reports the binding limits. Dispatch to the existing worker, request reuse by its current name, or release a slot before retrying with `--fresh`.
- **Dispatch after an older rename:** an old name exits 3 and sends nothing. Valid bounded history may suggest the current name. Use the current roster name explicitly.

- **Symptom:** `roster` shows a line whose pane is dead or whose name is used by another live agent; the worker count seems off.
- **Cause:** a worker exited without `release`; its roster line stayed.
- **Now:** a name is only free for a spawn when no live agent uses it, so a line left with a name (or with the pane a new spawn reuses) belongs to an agent that exited: `spawn` removes it (`replaced the stale roster line of '<name>' (pane <pane>)`) — a reused name does not accumulate lines. A line whose name is alive in **another** pane shows `gone` in `roster` and `status`, not the other agent's state. `max_workers` counts a line only when a live agent with the same name sits in the line's pane (a line without a known pane falls back to the name, counted once); a stale line counts nothing.
- **Do:** `release <name> --close` a dead worker when you see it; the next spawn of the same name cleans up by itself.

## `regrid` produced a full-width bottom row instead of a grid

- **Cause:** filling column 0 (down splits) before creating the other column heads; the later right split only divided the top-left pane.
- **Facts about `herdr pane move` (measured):** pane ids are preserved inside a workspace; `--split down --target-pane X` splits only X; `--ratio` is the share kept by the target; the source tab closes itself when its last pane leaves (`closed_tab_id`). Never close the old tab by hand: a pane that failed to move would die with it.
- **Now:** two passes — all column heads with right splits (ratio 1/remaining columns), then each column's rows with down splits.

## `worker_context=lean` (partial, measured 2026-09-20)

- Claude worker: 22 s to report instead of ~40 s, no ai-memory reads; the project `CLAUDE.md` is still injected by the harness (`--bare` would skip it but only works with an API key, not OAuth).
- Codex worker: 53 s instead of 2.5–4 min, but `-c project_doc_max_bytes=0` did not stop the `# AGENTS.md instructions` injection and the worker still read the global ai-memory rules because `~/.codex/AGENTS.md` tells it to. Open: find the effective Codex switch (or trim the global AGENTS.md). `codex exec` does not accept `-a`; use `--ask-for-approval` there.

## Validating a new or updated kind

1. `herdr agent` must list the kind; the executable must be in `PATH` (`soho kinds`).
2. Add the executable, family, effort, model and approval mappings in `internal/kinds/kinds.go` and a row in `kinds.md`.
3. Smoke: a 15-line read-only brief (`scouter`) asking for one constant and its reader in the current repo. `spawn --approvals full --effort <ceiling+1>` (expect a clamp warning) → `dispatch` (waits on the report) → `collect` → `release --close`. Watch for: startup dialogs, report written to the right path, focus still on the pane that had it before spawn, `friction` empty afterwards.
4. The caller's tab holds at most `split_max_panes` panes (4 → 2×2 on a 213×57 tab); later workers overflow into herd tabs labelled after their roles (`impl+rev`) or `--tab-label`.

## `setup` rerun emptied AGENTS.md (fixed)

**Seen:** the second `setup` run printed `awk: newline in string` and the target file ended up with zero bytes. **Cause:** BSD awk (macOS) rejects a multi-line string passed with `-v`, and the temp file was moved into place regardless of the awk exit status. **Fix:** the block is read by awk from a temp file, the rewrite aborts on awk failure, and the result must be non-empty and contain the end marker before it replaces the target. **Rule for the script:** never `mv` a generated file over user content without checking that generation succeeded and produced what you expect.

## Lane busy (exit 10) and `spawn planner` (exit 12)

- **Symptom:** `spawn implementer` prints `{"status":"busy","lane":"build","name":"build"}` and exits 10 while the build pane is still working.
- **Cause:** the lane has reached its worker capacity.
- **Do:** `wait build`, then dispatch the next brief. `spawn planner` exits 12 on purpose: plan in the orchestrator session.

## Quota (exit 11)

- **Symptom:** `wait` / `status` / `dispatch` returns status `quota` and exit 11. The JSON has `lane`, `kind`, `model`, `match`, and `renewal` when the screen printed a time.
- **Cause:** the agent is not `working`, the report is missing, and the last ~20 visible lines contain a provider quota error as a whole sentence (`hit your usage limit`, `Individual quota reached`, `quota exceeded`, `You exceeded your current quota`, `RESOURCE_EXHAUSTED`, `429 Too Many Requests`, `rate limit exceeded`, `You've hit your … limit`, `You have reached your … usage limits`). A line that is source (`return`, `func` / `function`, an assignment, a `//` / `#` / `/*` comment, or the phrase in quotes) does not match. `You've hit your stride` does not match. Neither does the same text while the agent is `working`.
- **Do:** ask the user (switch the lane's kind/model, wait for renewal, take the slice, or pause). On resume, include `git diff` of the partial work in the next brief. The line is logged in `friction`.

## Provider authentication failure (exit 14)

- **Symptom:** `spawn` exits 14 with a sanitized authentication error, or `dispatch`, `wait`, or `status` returns `provider-error` with a sanitized `cause` such as `Error: 401`, `Incorrect API key`, or a revoked refresh token.
- **Cause:** the CLI stopped on a terminal authentication error. Unlike a transient timeout, the first reliable observation is enough; repeating the same prompt will not repair the credentials. `spawn` leaves the pane open but does not register a worker that failed during startup. An authentication screen already present before `dispatch`, with no evidence of a new attempt, results in `not-received` (exit 15).
- **Do:** read the pane, repair the CLI's authentication, then start or dispatch again. Keep credentials out of reports and friction notes.

- **Provider content filter:** a stopped codex pane shows `This content can't be shown` and `We take extra care with some cybersecurity requests`. The latter line alone, starting after its box prefix in the bottom ten non-empty lines, makes `wait`, `status`, or a waiting `dispatch` return `provider-refusal` (exit 14) on the first observation while the pane is not working. This is a provider-side content filter: switch the reviewer's assistant; resending does not help. No automatic retry is sent.
- **Lost codex server connection:** a pane shows `Server connection could not be restored` or `Automatic reconnect could not restore this session`, possibly with a ticking `Reconnect failed` timer that keeps Herdr's state `working`. A line starting with either terminal message in the bottom ten non-empty lines makes `wait`, `status`, or a waiting `dispatch` return `provider-error` (exit 14) on the first observation, including while working. Run `soho reopen <agent> --force`, then dispatch the task again with a resume note; the worktree keeps its diff. An ordinary `Reconnecting… 2/5` retry is not a terminal stop. No automatic retry is sent.
- A `Model unavailable on <plan>` refusal in the provider detector's last ten non-empty lines ends `wait` or a waiting `dispatch` with `provider-error` (exit 14), preserving the sanitized line as `cause` without retrying; the detector is kind-agnostic (the shape was first recorded on Cursor plans, a kind retired in 0.5.0), and on a plan that rejects fixed-setting variants the fix is the model without an effort suffix.

## The nudge gets the same error back (exit 14, `session_unusable`)

- **Symptom:** `wait` returns `provider-error` with `session_unusable: true`, the number of `nudges` and `next`; its `cause` starts with `the session answered the nudge with the same error:`.
- **Cause:** usually a history that the provider refuses, so a new message gets the same error. soho saw the error come back after its own nudge, no more than that. It reads from the screen the error line, the nudge (bare, or in one `<hc from="…">` wrapper), and the same error as the first content after it, with nothing else after it. One line that ends in a duration after `·` or `for` may close each turn. It reads no provider text and changes no model or assistant; any other screen keeps the nudge budget.
- **Passing errors:** an error that speaks of a rate limit or too many requests, HTTP 408, 425, 429 or 5xx as a status, overload or capacity, the network, name resolution or a connection, a time out, a stream that ended early, a failure inside the server, a temporary problem or trying again, or no space left on the device is not read as this state: the nudges and the other results of `wait` stay as they are, and the warning of a spent nudge budget names the last error. The reading is by general words: a passing error worded another way still ends here.
- **Limit:** the screen does not tell the assistant's words from the CLI's error. An answer with the same shape (the same error-looking line before and after the nudge, with nothing after it) is read as this state.
- **Do:** look at the worker's screen, then run the command in `next` (`soho reopen <agent> --redispatch`); `wait` never runs it, and reopening loses the context of the session. The `nudged …` warning and `status` name an error the screen ends with (`last error on screen:`); soho skips the composer of claude, codex, pi and opencode; text it does not recognize below the error hides it.

## `doctor --fix` will not pick 3 or 4

- **Symptom:** `doctor --fix` exits 2 and the config file is unchanged.
- **Cause:** the file has no `panes=` and `--panes` was not passed. The script does not choose a team size.
- **Do:** on the legacy transport (`transport=herdr`), ask the user, then `doctor --fix --panes 3` or `--panes 4` (native Core workers have no panel, so `doctor` gives no pane-count advice there). That writes the preset lanes, sets `max_workers` to the lane count and `split_max_panes` to `panes`, and turns `reuse_workers` on. A destination with local `max_workers=0` keeps it and sets `split_max_panes` to `panes` plus `flex_extra` in flex mode. Repair compares the lane roles' kinds and models using values from that file and applicable role frontmatter. When the roles agree and migration preserves their settings, repair can write `lane.<name>.kind` or `.model` and remove the corresponding role keys. For the preset build lane, kind migration also requires an explicit kind on at least one of its roles in the file being repaired. Shared defaults stay implicit on a fresh configuration. When roles disagree, repair leaves the keys, lists `role=kind`, and tells you to ask and run `setup --lane <name>=<kind>[:<model>[:<effort>]]`. `role.planner.*` is always removed. Full-line comments stay. `max_workers` written here does not count as the user having chosen a lane kind. `setup --panes 4 --lane build=grok:grok-4.7:high` writes the same keys plus the lane's kind, model and effort, except that for a preset (strict or flex) with local `max_workers=0` it derives the split cap at runtime instead of persisting `split_max_panes`.

## No compatible idle worker (exit 13)

- **Symptom.** When the lane is full and its idle workers have different settings, `spawn` exits 13 and prints `{"status":"kind-mismatch",...}` with the session and requested values. The human-readable message names the worker and where the requested values came from. After admission to open a worker, spawn exits 13 if every model in the inherited `lane.<name>.models` list is at `model_cap`. A full lane with only working workers reports busy (exit 10).
- **Cause.** Reuse requires the recorded kind, resolved model, opening effort, approvals, MCP, cwd and configured native args to match the resolved request. A historical row missing its effort column uses the original effort precedence. When the lane has a free slot, a mismatch opens a fresh worker and prints the differences on stderr.
- **Do.** For a full lane, release the incompatible worker with `release <name> --close` or raise `lane.<name>.panes`. For a full model list, release a worker on a capped model or raise `model_cap`.

## First run and `explain` (2026-09-23)

- `doctor` prints `first_run: true` or `first_run: false` on its own line. `init` puts the same boolean in its JSON. True means neither the project file nor the user file sets any of `multi_role`, `role.<role>.kind`, or `lane.<name>.kind`, and the state root has no roster data row. A team choice in either file makes it false. A header-only `agents.tsv` is still a first run. `max_workers` alone is not a team choice.
- Before any spawn on a first run, the orchestrator says what the panels are (in the user's language) and waits for a yes. `setup --detect` adds an English `summary` on every kind so that question can name only the assistants that are installed.
- `explain` is plain text for a person, not JSON. With roster rows it names each panel's lane, current role, assistant, model, and one of: working, idle, waiting for report, out of quota. With no rows it prints one paragraph on what the team is and how to start. It does not open or close panels.

## `wait` of several lanes

- **Symptom:** one lane is `quota` and another is `blocked` or `gone`, and the exit changes with the order of the names.
- **Now:** the exit is the most severe status in the wait: 4 (`unavailable`), then 11 (`quota`), then 14 (`provider-error` or `capacity`), then 15 (`not-received`), then 16 (`done` with a `Hard verify:` check that did not pass), then 7 (`blocked` or `question`), then 6 (`gone` or settled). `wait build review` and `wait review build` return the same code.

## Prompt stuck in the input box of a CLI that was still opening

- **Symptom:** `dispatch --no-wait` exits 15 (`prompt to '<agent>' was not received after an Enter on the text left in its input box`) and a later `wait` on the same agent hangs until the agent finally starts — a manual Enter unblocks it.
- **Cause:** a freshly opened CLI is still starting; it accepts the prompt into its input box and swallows the Enter the dispatch sent, so the prompt never reaches the model. The dispatch's arrival check ended `not-received`, and the old `wait` had no way to know about it.
- **Now:** a `not-received` dispatch records the moment and the agent's `state_change_seq` in `<state>/wait/<agent>.not-received`. A `wait` retries one Enter per `prompt_check_seconds` window while the prompt is still visible in the input box, up to 3 retries; the agent starting to work, blocking, or its state having changed since the marker (a different `state_change_seq`) clears the markers and the wait goes on as usual; after the 3 retries — or when the prompt is no longer in the input box with the agent not working — the wait exits 15 with `not-received`. `status` reports `not-received` (exit 15) read-only, never sending a key, and a moved seq clears the report there too. A new dispatch clears the markers.
- **Do:** on a 15, read the pane (`herdr agent read <agent> --source visible`) and dispatch again — the CLI is usually ready by then.

## Prompt to an agent that was already working shows no sign of arriving

- **Symptom:** `prompt to '<agent>' was typed while it was working and shows no sign of it yet: its CLI may run it when the current turn ends. Do not send this brief to another worker; run soho wait <agent>, or interrupt the agent and cancel the brief.` A `dispatch --no-wait` exits 15 (`not-received`) right after it.
- **Cause:** the prompt text was typed into the pane of an agent that was busy (a foreground command, a long turn). A CLI such as Claude Code queues it and runs it when the turn ends, and a working codex (just after `spawn --fresh`) can take it without showing it. Either way the arrival is not proved, but the text is there: it may run later.
- **Now:** the dispatch records the new task (`task-<agent>` and the pane title, `<role>: <task>`) before it exits, so `status`, `wait` and the pane show it. The blocking `dispatch` records the same `<state>/wait/<agent>.not-received` marker and the same warning, adds `Waiting for its report as soho wait would.`, and keeps waiting for the report (same `--timeout`); the JSON and the exit are those of that wait. Every other `not-received` (a dialog, an auth error, text stuck in the input box, an unreadable or unconfirmed input region, a resend) still ends the dispatch with 15 and leaves the task title as it was, because the prompt certainly did not enter.
- **Do:** with `--no-wait`, run `soho wait <agent>` to get the end signal. Do not send the same brief to another worker: both would take the slice. To drop it, interrupt the agent and cancel the brief.

## Running native tests

- Use Go 1.25 or newer. Run the focused package/test named by the brief while editing, then gofmt, `go vet ./...`, `go test ./...` and `go test -race ./...` after integration.
- Native fixtures must use isolated HOME/config/cache/temp roots and executable Go fakes; external runtime availability must not hide missing coverage behind a skip.
- Assert exit codes, machine-readable fields, table columns, error messages and side effects directly. Document intentional contract changes; do not generate whole expected command output from the implementation merely to obtain a pass.
- Native platform evidence is required for affected process, locking, installation and terminal contracts. Cross-compilation and headless checks cannot establish native terminal behavior.

## Two edit agents in one tree: one worktree per worker (or per branch)

- **Symptom:** two agents with an edit role work in the same cwd; builds and test runs see each other's changes in progress.
- **Cause:** one shared working tree; nothing isolates the two.
- **Now:** `spawn` (a new worker and a reuse alike) warns per other live edit-role agent in the same cwd: `'<a>' and '<b>' both edit <cwd>: builds and test runs see each other's changes in progress; give each a git worktree (spawn --cwd <worktree>) to isolate them` — the extra `agent list` read happens only when a candidate exists. `dispatch` tells the worker whose tree is shared (one `agent list` read, never a call per agent): the composed prompt (brief and amendment) adds `Another worker edits this same tree now: run the global checks the brief asks for, but report failures in files you do not own as outside your slice (name the files), not as [partial] items of yours.` (a Herdr failure listing the agents skips the line: it is advisory).
- **Do:** one worktree per worker (or per branch): `git worktree add .worktrees/<slug>` (or `herdr worktree create`), then `spawn <role> --cwd <worktree>`; the roster stays in the main repo and the brief and report are routed through `$TMPDIR/soho/<ws>/reports/` (mirrored back into the state dir on `done`). Merge with `git -C <worktree> diff | git apply` (or cherry-pick). A reviewer can read and test in a worktree of the branch under review. Rust projects: give each worktree its own `CARGO_TARGET_DIR` so the target directories do not collide. The orchestrator's own mutation checks follow the copy rule in the next entry.

## A mutation check in the shared tree breaks another worker's tests

- **Symptom:** a worker's mutation check (a temporary change to make one test fail), restored within seconds, breaks the tests of another worker running in the same tree.
- **Cause:** the other worker runs tests that import the mutated file. The `Owned files` warning covers who edits, not who executes.
- **Now:** the `implementer` runs the mutation check in a throwaway copy of the project outside the repository (such as under `/tmp`) whenever other workers may share the tree; in-place mutation is allowed only when alone in the tree, and restores only after the file's sha256 still matches (a changed file is someone else's edit: not restored, and reported). The `reviewer` mutates only in a throwaway copy — it never edits the repository.
- **Do:** the same rule applies to the orchestrator, who also mutates. When a brief needs an in-place mutation, make the tree single-user first (release the other edit agents) or run the check in a copy.

## A mutation copy reuses the source tree's build output

- **Symptom:** a mutation check runs in a throwaway copy, but its build reads or writes artifacts under the original project tree.
- **Cause:** the copy inherited a shared build-output environment variable, a Cargo `target-dir` setting, or a symlink into the source tree.
- **Now:** give the copy its own build output (for example, `CARGO_TARGET_DIR=<copy>/target`) and run `soho mutation-guard <copy>` before mutating. If the guard fails, do not mutate.
- **Do:** report the shared-artifact configuration. Never automatically clean a shared cache or the source tree's build output as recovery.

## `doctor` warns mutation copies will lack the installed dependencies

- **Symptom:** `doctor` prints `mutation copies of this project will lack its installed dependencies (found <lockfile>); set copy.setup in .agents/soho.conf (for example the install command) or use mutation-copy --link`, naming the first of `bun.lock`, `bun.lockb`, `package-lock.json`, `pnpm-lock.yaml` or `yarn.lock` found at the project root.
- **Cause:** the project root carries a known dependency lockfile and the project file declares no `copy.setup`; a mutation copy excludes ignored files, so the installed dependencies are not in it unless they are installed there or linked in. The warning stays silent outside a Git project and once `copy.setup` is declared in the project file (an environment value never counts).
- **Do:** either set `copy.setup=<install command>` in `.agents/soho.conf` and create copies with `soho mutation-copy --print-path --prepare`, or link the installed dependencies in with `soho mutation-copy --link <relpath>=<target>`; see [preparing a mutation copy](mutation-copies.md#prepare-a-mutation-copy-with-copysetup).

## `mutation-copy --prepare` fails: `prepare failed`, exit 6

- **Symptom:** stderr prints `mutation-copy: prepare failed (<reason>); log: <path>` and the command exits 6, with `<reason>` naming what ended the run (a non-zero exit, a signal, `timed out after <n>s`, an interruption, or a process tree that could not be proved ended); stdout stays empty in both output modes.
- **Do:** read the log at the named path — the prepare log under the state directory's `prepare/` directory, named for the copy — fix the declared `copy.setup` command or pass a larger `--prepare-timeout <seconds>` (1 to 3600, default 600), and rerun; a copy the command itself created is removed on this failure, while a caller-owned `--dest` is kept, and a successful rerun re-runs the isolation guard before printing the path.

## The orchestrator cannot commit while workers edit the same tree

- **Symptom:** a pre-commit hook that checks the whole tree (typecheck, related tests) fails on another worker's work in progress (a test in its red step, a half-made edit), not on the approved slice.
- **Do:** commit from a clean worktree.
  1. `git worktree add --detach ../<repo>-commit HEAD`, and install the dependencies there once.
  2. Copy only the approved files, checking each sha256 against the one the review saw.
  3. Commit there: the hook runs without anyone's work in progress.
  4. In the main tree, check `git merge-base --is-ancestor HEAD <sha>`, then `git reset -q <sha>`. The mixed reset moves the branch and the index without touching the working tree, so the workers keep going.

## A worker sits stuck without a report (the abandon flow)

- **Symptom:** a worker is `working` for many minutes (a high-effort model thinking) without writing anything; two `ctrl+c` presses queue answers instead of interrupting, and the lane stays stuck.
- **Cause:** the model is inside one long reasoning or tool phase; keys are queued, not injected.
- **Now:** after `stuck_warn_minutes` (20) of an unchanged screen (apart from counters) while `working`, the wait logs one friction line ("may be stuck in one tool call") and goes on; nothing is sent and nothing is killed automatically.
- **Do:** try `hc interrupt <terminal-address>` under `transport=hc`, using the worker's roster address. In legacy Herdr, use `herdr agent send-keys <agent> esc` (or `ctrl+c`). Check the worker after the attempt. If you still need to abandon the task, close a SoHo-created worker with `soho release <agent> --close --force` and log what happened with `soho friction add "<text>"`.

## Pi compact reports a terminal failure before dispatch

A fresh Pi compaction failure under legacy Herdr can produce a warning followed by the dispatch JSON result with `compact: failed`. That branch requires completed phase cleanup and a new check of the same idle session and empty composer. If dispatch instead reports that the brief was unsent, inspect the worker before retrying. A compact timeout does not authorize sending.

## Exit 137 with no cause: the skill's own process was killed from outside

Before sending `/compact`, `--compact` skips a codex worker whose readable pre-send context footer is below 10%, because the footer-drop proof requires a base of at least 10%.

A codex footer drop from a baseline of at least 10% to below 10% and below that baseline also proves compaction when the same observation reads idle or done and the last 15 non-empty screen lines contain no `• Compacting context (` marker, including a scrolled 11% to 6% drop without a visible `Context compacted` line.

On a scrolled pi screen that hides `Compacted from`, compaction also counts when a pre-send footer of at least 10% drops to half or less or becomes `?/<window>`, the same observation reads idle or done, and no `Compacting context` marker is visible; after confirming thinking off, pi proof polling reserves the larger of 15 seconds or 10% of the total deadline for a thinking restoration attempt, but never more than half of the time left after the Enter, so a short `compact_timeout` still polls for the proof.

- **Symptom:** a `dispatch` (or a foreground `wait`) dies with exit 137 and no cause line; it looks like the wait timed out, but the skill's own timeout exits 9 with a `timeout` JSON line and a friction suggestion. A standalone `soho compact` timeout records local diagnostics in `<stateDir>/wait/compact-<agent>-<UTC yyyymmddThhmmssZ>.screens` without printing the path; `dispatch --compact` appends the path to its timeout warning when the write succeeds and `SOHO_NOWRITE` is off. Each save keeps the agent's five newest captures and removes older ones; `clean`, `release` and `gc` leave them alone. Codex 0.164's windowless `Context 0% used` footer also proves compaction from a baseline of at least 10% when the same observation reads idle or done and the last 15 non-empty screen lines contain no `• Compacting context (` marker.
- **Cause:** an external kill — the process was SIGKILLed, usually by the time cap of the command that called it. The 137 cause the skill prints is for a killed `herdr agent get` child, not for the skill process itself, which cannot write a cause once it is dead.
- **Now:** a `herdr agent get` killed by a signal (exit ≥ 128) is retried after 1 s and 2 s before counting; the skill process itself cannot catch its own SIGKILL.
- **Do:** the prompt may have gone out — run `status <agent>` (or `wait <agent>`) before repeating, so a brief is not sent twice. Under a command-tool cap (10 minutes for a Claude Code orchestrator) on the legacy TUI, use `dispatch --no-wait` followed by `wait <agent> --timeout 290000` in the foreground, repeated while it reports a checkpoint; never a background task of the harness. On native Core the prompt never blocks (hc standard v7 (d)): `dispatch --no-wait` arms `wait <agent> --wake` itself (arm it by hand when `dispatch_wake=off`, for a worker you did not dispatch, or after a `--queue` dispatch, which arms none) and you end the turn, and a long run is an hc child whose exit note wakes you; on the note run `wait <agent>` once only if it reports the agent done, and arm `--wake` again on a checkpoint (exit 9).

## `wait` exits 9 (timeout) while the worker is still working

- **Symptom:** `wait` exits 9 with a `timeout` line; the pane shows the agent still calling tools and no report has appeared.
- **Cause:** the wait's timeout — the role's effective timeout (the frontmatter `timeout`, else `dispatch_timeout`, × 1.5 for `xhigh`, × 2 for `max`) or the explicit `--timeout` — is shorter than the work. A timeout is not a failure.
- **Now:** the `timeout` line carries `elapsed_ms` and `state` (the last probe tag, `working` or `pending`), and each timed-out agent gets a friction line: `timeout waiting for '<agent>'; it may still be working (state: <state>). Run: soho wait <agent> --timeout <2×>` — the suggestion doubles the timeout this wait used.
- **Do:** check with `status <agent>`; on the legacy TUI re-run `wait <agent> --timeout <2×>` (or `--any` to wake per report). On native Core, arm `wait <agent> --wake --timeout <2×>` again after a 9 note instead of running a foreground wait. If the process instead died with 137 and no cause line, it was killed from outside — see the exit-137 entry.

## A claude worker resumed the orchestrator's conversation

- **Symptom:** a `spawn --kind claude` worker opened the orchestrator's own conversation (same cwd, the worker's approvals) and acted as the orchestrator: release, spawn, dispatch, file edits.
- **Cause:** a codex flag in `role.reviewer.args` (`-c sandbox_workspace_write.network_access=true`) was appended to whatever kind played the role. To claude, `-c` is `--continue`, which resumes the most recent conversation of the cwd. The start also timed out and the pane stayed open with the agent running.
- **Now:**
  - scoped args (`role.<role>.args`, `lane.<name>.args`) reach a worker only when the spawn runs the kind configured for that role or lane; otherwise they are dropped, with a warning;
  - `spawn` refuses resume flags for claude from any source before a pane opens;
  - a start that fails in a pane the spawn opened closes that pane.
- **Do:** put CLI-specific flags in `args.<kind>` (`args.codex=-c …`). Check any `role.<role>.args` or `lane.<name>.args` against the kind that role or lane runs.

## A worker's `send` or `collaborate event` is refused by the policy

- **Symptom:** a worker inside an assignment gets `send: no worker_messages rule allows … to … with type …` (exit 2), or `collaborate start` fails naming a direction the policy does not allow; the ordinary worker `send` is refused the same way even before the policy is consulted.
- **Cause:** the policy is off (`worker_messages` defaults to `off`), no enabled rule matches the sender **and** the destination **and** the type, the rule is directional (a `from→to` rule does not authorize the reverse), the scope is not the assignment, or the destination's `inbound=off` prevails over every rule.
- **Now:** the rules live under `worker_messages.rules.<name>.from|to|types|scope|enabled` and are taken whole from the highest layer that sets them (`enabled=off` deactivates an inherited rule; a partial higher-layer rule is a visible error, not a merge). The known types are `review.ready`, `review.question`, `review.finding`, `review.result`.
- **Do:** configure the directions the cycle needs (both of them: `collaborate start` checks `author→reviewer review.ready` and `reviewer→author review.finding` + `review.result` before publishing), with `scope=assignment` and `worker_messages=policy`. Check the target project's `inbound` key: it is read where the target lives, not where the sender is. The full reference is `references/orchestration.md`.

## `collaborate event` exits 15 (uncertain delivery)

- **Symptom:** the event command prints `delivery uncertain: …; inspect before any new attempt` and exits 15; the next event on the assignment is refused while the delivery stays `pending` or `uncertain`.
- **Cause:** the result of submitting the prompt could not be confirmed (the short arrival window ran out, the CLI's queue could not be read). The event itself **is** persisted with its report hash and revision — only the delivery is uncertain.
- **Now:** there is no automatic resend and no exactly-once: after an uncertain result the orchestrator inspects and resumes explicitly.
- **Do:** read the counterpart's pane and the persisted assignment (`collaborate status <id> --json`): if the counterpart already acted on the event, let the cycle continue from its state; otherwise the orchestrator decides — retry the event (it is idempotent: a repeated event id is not re-delivered), publish `escalate`, or `stop` the assignment. Never retype the report to force it through.

## A collaboration command cannot resolve the native binary

All workflow commands run in the same Go executable. There is no interpreter fallback. Verify the installed binary and the explicit native `SOHO_BIN` override, if set. The override must be an absolute regular native executable and is validated before worker compact, spawn or prompt effects. Run `soho capabilities --json` to inspect the native protocol capabilities; install a verified compatible release when the command is absent. Preserve assignment history while resolving the executable.

## Capacity: the team's footprint and the disk warning

A long-lived team accumulates disk (registered mutation copies that only `release` or `gc` remove, the state dir, the workspace scratch) and the running registered processes hold memory. `explain` makes it visible with one line, `Footprint: <total> logical size (copies <size> in <n>, state <size>, scratch <size>); <k> registered processes using <rss> of memory.` (or `…; no registered process running.`), shown when at least one registered copy is on disk, a registered process is running, or the total reaches `footprint_warn_gb` (default 5; 1 GB = 1024^3 bytes; `0` turns the limit off; an unreadable RSS shows `(<u> unreadable)`). `doctor` adds the warning `footprint: … is at or above footprint_warn_gb=<n>; run 'soho gc' or release idle workers with --close` at or above the limit. When the footprint is large: `soho gc --yes` removes the orphan and unregistered (this project's) copies and their prepare logs, `soho release <worker> --close` drops the workers whose reports you already collected, and `soho copies` / `soho procs` show what is still registered.

## A job reports `git sync failed: <step>`

- **Symptom:** the job's friction log (`friction.log` in the job's folder) has `job: git sync failed: remote head` (or `head`, `commits`, `status`, `push`, `checkpoint`, `pr`).
- **Cause:** a git or gh call of the job's sync failed. The line itself stays fixed (it is also what the events and the report carry); the cause is the line right after it, `job: git sync <step> failed: <detail>`: how the subprocess ended (`exit 128`, `timed out`, `executable not found`) and the last three lines of its stderr, or `unexpected output` when the command succeeded but printed something the sync cannot read.
- **Do:** read that second line; a network failure (`Could not resolve host`) is the machine's connection to the remote, not the job. The detail is redacted before it is written (URL userinfo, GitHub tokens and the usual secret patterns become `[redacted]`) and cut at 400 bytes; a cut by the job's own cancel writes no detail line.
- **Repeats and recovery:** the sync retries every 30 s, so an outage repeats the same failure. Only the first failure of a cause (the message and its detail line together) writes the two lines; the same cause right after it writes nothing and counts. `job: git sync <step> failed <n> more time(s) with the same cause` then says how many more passes failed that way: it comes before the lines of a new cause, before the recovery, and when the job ends, so the count is not lost. `job: git sync recovered after <n> failed attempt(s)` marks the first sync pass that ran every step without a git error after a failure, `<n>` being every failure since the last clean pass, written or counted. A refused push (the job blocked for `push_rejected`) is not a recovery, and a pass cut by the job's cancel neither counts nor recovers.
- **Preparation does the same:** `soho job start` ends with `job: preparation failed: <step>` (exit 22; `gh authentication`, `clone`, `fetch`, `unknown base`, `push access`, `checkout`, `worktree`, `workspace`) and, when the step ran a git or gh call that failed, a second stderr line `soho: job: preparation <step> failed: <detail>` with the same detail (exit, last three stderr lines, `unexpected output` for output it cannot read). When the job already has its folder, that line (without `soho: `) is also in the job's `friction.log`; when the checkout was still missing there is no folder yet and only the stderr has it. A step that refuses without a failed call (`checkout dirty`, `checkout locked`) has no detail line. The events, the `motivo` and the report keep the fixed message. The detail is redacted and cut the same way, so a failed `fetch` shows `https://[redacted]@github.com/…`, never the token.

## Shared Codex executor: inherited pane identity is ambiguous

Start or resume Codex orchestrators with `--no-daemon` only when the installed Codex supports it — `soho spawn` adds the flag to a codex worker only when `codex --help` lists it, and `--remote` in the args turns it off — never unconditionally. After an identity mismatch, stop before acting and verify the intended pane and project; resume the intended session with `codex resume --no-daemon <session>`. Do not copy another pane's identity or set delegation just to bypass a refusal.

A complete successful ancestry read containing at least two exact executable basenames `codex` or `codex.exe` (case-insensitive, using native path semantics) produces the dedicated shared-executor mismatch even when the chain reaches the claimed shell. Executable lookup reads kernel paths and filesystem identity metadata, never argv or environment. A valid lower-case UUID `CODEX_THREAD_ID` may suggest exactly one other pane whose Codex `agent_session` has kind `id` and that UUID; this is diagnostic only and never verifies the claim. Invalid or absent metadata, ambiguous matches, malformed responses or lookup failures give no suggestion. These separate reads do not promise race-free process identity.

Deliberate delegation (`SOHO_DELEGATED_PANE` equal to `HERDR_PANE_ID`) is accepted first without identity reads; it does not repair a shared daemon for later nondelegated commands. An unavailable shell PID or failed/incomplete ancestry remains unknown under the existing policy. Intentional nested `codex exec` can also trigger the two-executable guard; `caller_check=warn` is an explicit exceptional choice, never the default and never set automatically by this task.

Herdr restore may launch a resume without `--no-daemon`. Coordinate real restart/restore proof and any daemon or pane actions with Djalma; this guidance does not claim repaired restoration behavior or a tested `daemon_auto_start=false` configuration.

The dedicated refusal says `HERDR_PANE_ID='<id>' cannot identify this Codex executor` and supplies the resume command (or `<session>` when no valid UUID is available). It does not assert that the process tree missed the shell. The ordinary shell-miss and Claude continuation case below is separate.

## `spawn`, `send`, `regrid`, `title` or `init` refuses: the pane is live but this process is not in it

- **Symptom:** `soho: <command>: HERDR_PANE_ID='<id>' is a live pane but this process does not run in it (its process tree does not reach the pane's shell <pid>); the id was inherited from another process, such as a forked session. Nothing was changed. Run soho from the pane that hosts this agent (a Claude Code background session runs with HERDR_PANE_ID set to the pane that shows it), or set caller_check=warn` (exit 2, plus a friction entry); `doctor` adds the matching warning. When this process is a Claude Code session the line also says `This process is Claude Code session <S>; the pane hosts session <A>, and no continued-in record links them.` and, when exactly one other pane shows session `<S>`, `This Claude Code session is shown in pane '<P>'; run with HERDR_PANE_ID=<P>.`
- **Cause:** `caller_check` (default `refuse`) verified that this process actually runs in the pane `HERDR_PANE_ID` claims: the parent chain of the calling process does not reach the pane's `shell_pid` (read once per process from `herdr pane process-info --pane <id>`). A forked session — an agent or shell that inherited another process's `HERDR_*` environment — claims a live pane it does not host, and acting on it would open panes in the wrong tab or send messages from the wrong sender. A Claude Code **background session** is the usual honest case: its process does not descend from the shell of the pane that shows it, and the `HERDR_PANE_ID` it inherits can belong to another pane (in the case seen, a pane of another project), so the refusal is right about that value.
- **What is checked:** only when the tree misses the shell, `soho` compares sessions. `S` is this process's `CLAUDE_CODE_SESSION_ID` (a lower-case UUID, otherwise nothing changes). `A` is the pane's `agent_session` from `herdr pane get <pane>` (agent `claude`, kind `id`, a lower-case UUID). `A == S`, or the transcript of `A` (`<claude dir>/projects/*/<A>.jsonl`, exactly one file; `CLAUDE_CONFIG_DIR`, else `<home>/.claude`) ending in a `continued-in` record whose `continuedInSessionId` is `S` (at most 2 hops, the last 64 KiB, at most 4 destinations per hop), makes the pane verified: the command acts and writes no line. Only record types and session ids are read, never message content. Anything else — no `S`, `pane get` failing, a missing or ambiguous transcript, a longer chain — keeps the refusal. The check is a guard against an id inherited by accident, not a security boundary: a process that sets its own environment can set `CLAUDE_CODE_SESSION_ID` too. The `continued-in` record and `CLAUDE_CODE_SESSION_ID` are Claude Code internals, measured on Claude Code 2.1.302 and 2.1.303.
- **Do:** run the command from the pane that shows this session (the line names it when it is the only one), or with `HERDR_PANE_ID=<that pane>`; soho never switches pane by itself. A new `soho init` in the pane that hosts this agent fixes the inherited environment. Or set `caller_check=warn` to keep acting with the warning logged, or `off` to disable the check. Deliberate delegation by another pane is `SOHO_DELEGATED_PANE=<pane>` (the panel plugin sets it itself for the focused pane); an unreadable `shell_pid` or a failed ancestry read never refuses.

## A command from a Claude Code background job refuses: `HC_TERMINAL_ID` was inherited from the daemon

- **Symptom:** `soho: <command>: this process is a Claude Code background job; HC_TERMINAL_ID='<id>' was inherited from the daemon that started it and is not verified; run 'soho bind <terminal>' with the terminal that shows this session`, exit 2.
- **Cause:** under `transport=hc` the job runs with the terminal id of the process that started the Claude Code daemon. Acting with it would spawn, dispatch or record state in the name of another terminal, so `caller_check=refuse` stops the command before any effect.
- **Do:** from the job, run `soho bind <terminal>` with the terminal that shows this session (the one the desktop shows for the job), then repeat the command. `soho doctor` lists the bindings. `caller_check=warn` keeps acting with the warning, and `off` disables the gate.

## `settled-no-report` after removing a worktree

- **Symptom:** a worker settles without a report after its worktree was removed, and Codex hooks fail with `No such file or directory`.
- **Cause:** the worker pane still uses the removed directory. Dispatch checks its roster cwd before task writes or input, doctor warns for live workers, and wait adds the missing cwd to a settled-no-report cause; permission errors are not classified as a removed directory.
- **Fix:** release the old worker with `soho release <agent> --close`, then use `soho spawn <role> --cwd <existing-directory>` and dispatch the brief again. Check that the intended worktree exists before spawning.

## Grok may execute configured Claude hooks

- **Symptom:** `soho doctor`, `soho setup` or a fresh Grok `spawn` prints `grok may execute the same configured Claude hooks; set [compat.claude] hooks=false in Grok config or GROK_CLAUDE_HOOKS_ENABLED=0 to opt out`.
- **Cause:** xAI documents that Grok scans global and project Claude hooks by default. Soho reads the visible Claude hook files and the documented compatibility setting; it does not launch Grok or read hook commands into the warning.
- **Do:** set `[compat.claude] hooks=false` in Grok config or `GROK_CLAUDE_HOOKS_ENABLED=0` when those hooks must not also run under Grok. With no configured hooks, an effective opt-out or an unprovable config layer the warning stays quiet; the warning check itself edits neither Grok config nor Claude hook files.

## `doctor` warns: the session's orchestrator record names another terminal

- **Symptom:** `soho doctor` (transport=hc) prints `orchestrator record of session <s> names <A>; this terminal is <B>: an incomplete handoff or a second terminal in the session; run 'soho handoff <B>' from <A>, or close <B>`.
- **Cause:** the session's private orchestrator record (`<state>/orchestrator.json`) names terminal A, and this doctor runs in terminal B — live and outside the session's worker roster. Either a `soho handoff` left the record behind (the target was labeled but the record was not rewritten), or B is a second terminal opened with the same session.
- **Do:** from A run `soho handoff <B>` to move the orchestration to B, or close B. A roster worker, a `wake-` child, an orchestrator child that is not an assistant, a finished terminal and a terminal of another project never trigger the warning; a failed terminal listing prints one `unverified` note instead.

## `doctor` warns: the session has two live non-worker terminals

- **Symptom:** `soho doctor` (transport=hc) prints `session <s> has two live non-worker terminals (<caller>, <other>); only one orchestrates: close <other>, or run 'soho handoff <other>' to move the session there`.
- **Cause:** the session's record names this terminal, and another live terminal resolves the same session — usually the old orchestrator's terminal still open after a handoff, keeping its `soho.session` label. Roster workers, `wake-` children, orchestrator children that are not assistants, finished terminals and terminals of another project never count.
- **Do:** close `<other>`, or run `soho handoff <other>` from this terminal to move the orchestration there; until then only one terminal should dispatch, wait or release the session.

## `queue run` waits forever

- **Symptom:** `soho queue run` prints `waiting: position N of M; slot held by …` lines and never starts the command.
- **Cause:** another heavy job holds the only slot; or the slot is held by a descendant of an earlier queued command that is still alive — the slot descriptor is inherited, so it stays held while any descendant holding it lives, even if the `queue run` supervisor or its main command is gone.
- **Fix:** run `soho queue status` (or `soho queue status --json`) to see who holds the slot (label, project, pid, since and age) and who is waiting ahead of you; a slot shown `held` with `-` cells (or whose pid is no longer running) is held by a detached descendant of an earlier command: find the process that still holds the queue's slot lock file open (for example with `lsof` on the queue directory's `slots/` files) and stop it (there is no queue command that stops another caller's job); the slot frees when the last holder dies. Interrupting your own wait with SIGINT, SIGTERM or SIGHUP removes your ticket without touching anyone else's turn. See [heavy-queue.md](heavy-queue.md).

## Max hold warning from `queue run`

- **Symptom:** stderr prints `soho queue: <label> has held the slot for <age>, over max hold <limit>` (repeating every 15 minutes), and `queue status` shows the hold as over its limit.
- **Cause:** the command has held its slot past `queue_max_hold_minutes` (default 60), or past the per-call `--max-hold`.
- **Do:** nothing is stopped by the warning alone — it repeats until the command ends; let a legitimate long suite finish, or interrupt the run. To end a run at the limit instead, call it with `--max-hold <duration> --stop` (SIGTERM, then SIGKILL after a 10-second grace and exit 124 — the background grace ends early when the process group empties, and a SIGTERM during the grace (or a SIGINT, in the background) kills the run at once and exits 128 plus the signal instead); to silence the warning for this machine or this call, set `queue_max_hold_minutes=0` in the user configuration file or pass `--max-hold 0`. See [heavy-queue.md](heavy-queue.md).
