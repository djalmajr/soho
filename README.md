# soho

The standalone home of the `soho` skill and plugin. Role-based coding agents run in [Herdr](https://herdr.dev). The calling agent orchestrates workers in Herdr panes, sends self-contained briefs, waits for file-based reports, and owns integration and Git operations.

The name *soho* comes from **SO**ftware **HO**use: the calling agent runs a small software house of role agents — builders, reviewers, researchers — and keeps the planning, integration and release work to itself.

The repository contains:

- [`skills/soho/`](skills/soho/) — the agent skill, roles, templates and resources embedded in the native Go binary.
- [`plugin/`](plugin/) — an optional local Herdr plugin that exposes workspace-scoped actions (`doctor`, `roster`, `team`) through the same CLI, a unified session picker (`pick`) with filters, table/tree views and a read-only team view (`i`) of the selected local workspace. The read-only actions open the team panel, which inspects the focused project with the CLI running in `SOHO_NOWRITE=1`; only the panel's `x` and `g` confirmations run a write (a release or `gc --yes`), never without the on-screen confirmation.
- [`docs/guide.md`](docs/guide.md) — usage and configuration guide.
- [By intent](docs/guide.md#by-intent) — commands by intent in the guide.

## Install the binary and skill

The CLI and optional plugin use one native Go implementation. They require Herdr and the external agent CLIs you choose; this project has no Node.js, Bun or Bash runtime dependency. A released binary includes the skill's roles, defaults, references and templates. If no explicit or installed skill tree exists, it materializes a verified bundle in the user cache. Read-only mode only uses an already published bundle and never creates one.

Choose `soho_<os>_<arch>` (`.exe` on Windows) on the [releases](https://github.com/djalmajr/soho/releases) page. Supported targets are macOS, Linux and Windows, each for amd64 and arm64. Download `SHA256SUMS` from the same release and verify the exact artifact before running it. On Linux, use `sha256sum`; on macOS, use `shasum -a 256`; on Windows, use `Get-FileHash -Algorithm SHA256`. Compare the displayed digest with the matching filename in `SHA256SUMS`. On POSIX, make the verified artifact executable with `chmod +x`.

Run the verified download from a temporary directory to install it, supplying the appropriate artifact name for your platform:

```text
./soho_linux_amd64 install --version vX.Y.Z
```

```powershell
.\soho_windows_amd64.exe install --version vX.Y.Z
```

`--dir PATH` overrides `SOHO_INSTALL_DIR`; the default is `HOME/.local/bin` on POSIX or `LOCALAPPDATA/Programs/soho` on Windows. The native installer downloads the platform artifact and its matching `SHA256SUMS`, requires one valid checksum entry, verifies the bytes before replacement and cleans its own temporary files on failure. Without `--version`, it selects the latest stable release; request a prerelease explicitly. It prints PATH advice and does not change shell configuration or the registry. On Windows, when the destination is running (for example, the installed `soho.exe` running its own `install`) and cannot be replaced directly, the installer renames it to `soho.exe.old` (or the first free `soho.exe.old-<n>` when that name is taken), puts the verified binary in its place, prints that move, and moves it back if the new binary cannot be put in place. Next to each backup it creates a `<backup>.soho-install` marker with the backup's sha256, only if nothing (a file or a link) holds that name, which then counts as taken; the next install renames each marked backup to a check name, removes it only when it is a regular file whose bytes match a marker that is itself a regular file, and otherwise leaves it under the check name, next to its marker, and prints that path; it never renames it back. It never touches a `soho.exe.old*` file without such a marker (a backup whose marker could not be written stays, as the install's output says).

With Go 1.26 or newer, a source checkout is another bootstrap route:

```text
go run ./cmd/soho install --version vX.Y.Z
```

Run `soho env` once to resolve or materialize the embedded skill. To expose the skill to your agent's skill loader, copy the resource directory printed by `env` into that agent's supported skill directory, or keep an existing installed skill tree. `SOHO_SKILL_DIR` selects an explicit resource tree. No second legacy skill is installed.

Run `soho setup` once per project: it writes the delegation block and the hooks; in a git repository that tracks no soho file it writes the local setup instead (one stderr line says why, and `--target AGENTS.md` writes tracked files). The skill's [What each assistant gets](skills/soho/SKILL.md#what-each-assistant-gets) lists every hook per assistant and what to commit.

Use `soho setup --guard-hooks` to make hooks quiet when soho is absent. The guard needs `sh` (on Windows, Git Bash).

### Installing via skills.sh

The repository distributes one installable skill, [`skills/soho/`](skills/soho/), with its roles, references, templates, and defaults packaged as relative supporting resources. The external `skills` installer uses Node.js, but Soho itself retains Go as its sole runtime and tooling without adding any Node.js, Bun, or Bash dependency.

To inspect available skills in a local checkout (note: `skills` CLI does not support `--list` combined with `--json`):

```sh
npx skills add ./skills/soho --list
```

To install the skill globally into supported coding assistants from a permanent local checkout (do not point global installs at a disposable worktree):

```sh
npx skills add ./skills/soho --global --skill soho --agent codex claude-code -y
```

Pass the assistants you use to `--agent` (for example `codex`, `claude-code`, `opencode`, `pi`, or other agents supported by your `skills` CLI installation).

To install a specific release directly from GitHub matching your installed Soho binary version, replace `<tag>` with an existing release tag matching the installed Soho binary before running:

```sh
npx -y skills add "djalmajr/soho#<tag>" --global --skill soho -y
```

The `#` fragment selects a Git ref, whereas `@` in the `skills` CLI shorthand acts as a skill filter; double quotes prevent the placeholder from being interpreted as shell redirection.

Installing the skill registers prompt and role instructions with your assistant; it does not install or update the `soho` binary, and does not replace running `soho setup` once per project to write delegation markers and hooks.

### Update the stack

`soho update` keeps checking for a newer release of the running binary's channel, and prints the same lines as before. For the whole stack — binary, home skill, project block and hooks — use the new forms:

```sh
soho update --plan             # print one row per part (binary, home skill, marked block, hooks, plugin) and write nothing; --json adds a companion document (schema 1)
soho update --all             # install, then refresh the home skill (embedded bytes, offline): the newly installed binary after a binary change, the running binary when the binary did not change
soho update --all --project   # additionally refresh the project's marked block and hooks through the existing setup writers
```

`--plan` works offline for the local rows: the plugin row is never claimed to have a version — the plan and the apply output print the `herdr plugin install djalmajr/soho/plugin --ref <tag>` guidance. The home skill refresh writes only when the directory already exists, refuses a symlink or a non-directory, preserves files that are not in the bundle, re-verifies against the embedded bundle afterwards and never writes from a dev build; a missing home skill prints the npx advice instead. The plugin is never installed or run automatically.

The `--check` form is unchanged, and `doctor`/`init` still print the passive `update available` line.

All commands, including `collaborate`, `send` and `find`, run through the same Go CLI. The [guide](docs/guide.md#worker-collaboration) documents the review cycle and `worker_messages` policy, and the [ephemeral job contract](docs/job-contract.md) specifies the dispatcher-driven `job` family (ephemeral jobs on a machine, with a draft pull request kept by the job supervisor). [VALIDATION.md](VALIDATION.md) describes how a maintainer validates a pull request before merge with a real job run on the exact pull request head.

## Optional Herdr plugin

The plugin supports Herdr 0.9.1+ on Linux, macOS and Windows. Its actions and picker run the `soho` binary (the Go CLI), which must be on the Herdr server's `PATH` — install the verified native binary as described above. If the binary was installed after the server started, restart the server in a shell that sees it.

From a checkout of this repository, link it once:

```sh
herdr plugin link "$PWD/plugin"
herdr plugin action list
```

Or install it from GitHub, for example with the tag of the installed release:

```sh
herdr plugin install djalmajr/soho/plugin --ref <tag>
```

The `team`, `roster` and `doctor` actions open the team panel on the workspace currently focused in Herdr (which can differ from the invoking shell's `HERDR_*` variables): `team` and `roster` start on the team view, `doctor` starts on the doctor view, and `--view release` starts on the release view (`5` switches to it and `Tab` cycles back). The panel names the resolved workspace and cwd on its first line, and never refreshes by itself (`r` reloads). Its only writes are `x` (release the selected worker) and `g` (`gc --yes`), and only after their on-screen confirmation; every other CLI call runs with `SOHO_NOWRITE=1`. The release view shows the facts of the release round reported by `soho release-status` (the branch and its version, the release PR with state and draft flag, the newest `v*` tag, the scope items of the release PR body with their state and the extra merged PRs), and it is always read-only.

### Finding a session

The `pick` action ("Sessions: search, copy or focus") opens a centered native popup at 80% of the terminal width and height, including the border. The default scope shows all panes; `f` cycles All, Agents and Terminals while the list is focused. `t` cycles All, Working, Blocked, Idle, Done and Unknown status filters. Both filters combine with text search. The modal starts in Tree, grouped by machine and workspace. `v` switches between Tree and Table (Machine, Workspace, Pane, ID, Agent and Status columns), saving the last choice per user on each machine so it survives reopening across workspaces. Local panes appear first and remote results arrive progressively; failed machines show a status message. The list keeps the selected session visible, adapts to terminal resize, and anchors selection details and controls at the bottom.

With the list focused, `p` sorts pane names inside each workspace, `w` sorts workspace groups inside each machine, and `s` sorts panes by status (blocked, working, idle, done, unknown). Repeating a sort key reverses its direction. Machine groups remain local-first, then by machine label. `Tab` switches between search and list focus; in search, c/p/w/s/v/f/t/r are ordinary text. Search matches reference, name, kind, status, task, workspace and tab labels, cwd and machine case-insensitively. `↑`/`↓` select one session; `PgUp`/`PgDn` move by the visible page and the vertical mouse wheel moves three items per notch. Group headers are never selected. `c` copies the selected reference and keeps the modal open with confirmation in its status bar. `Enter` navigates to the selected pane and focuses it; `Esc` or `Ctrl-C` close. Switching view or sort preserves the selected full session reference. For a remote session, navigation focuses the pane on that machine's server; it does not switch the machine displayed by the local Herdr client. If navigation fails, the popup stays open and shows the cause without changing the clipboard. The copied text contains only the complete machine/pane reference:

```text
windows/w3:p
```

The copy contains no agent metadata, cwd or trailing newline. Tree rows end with the pane ID in parentheses, for example `build · working (w3:p1)`; the machine remains identified by its group heading. Long pane names are shortened to preserve the ID. Copy prefers the platform's native tool (macOS `pbcopy`; Windows PowerShell `Set-Clipboard`; Linux `wl-copy`, then `xclip -selection clipboard`, then `xsel --clipboard --input`) and, when none exists or they fail, writes OSC 52, which Herdr forwards to the user's terminal. The modal reports the clipboard result in its status bar; OSC 52 delivery depends on the terminal's clipboard support. `Ctrl+Enter` remains a compatibility alias for navigation.

To bind the action to a key, add an entry to the Herdr config (any key you like):

```toml
[[keys.command]]
key = "prefix+l" # any key
type = "plugin_action"
command = "djalmajr.soho.pick"
```

The selected session details include its task. Status totals and the last update time appear in the header; the list refreshes every 10 s, with `r` while the list is focused, or with `Ctrl-R` at any time. A selected reference that disappears during refresh is not silently replaced as the target of copy or navigation. Mouse tracking is temporary and its previous settings are restored when the popup exits.

Use one shortcut for `djalmajr.soho.pick`; the separate public `board` action and pane have been removed. Existing `soho plugin board` and `soho plugin bridge board` CLI calls remain compatibility aliases for the same session modal.

### Team panel

The `team`, `roster` and `doctor` actions open the same panel over the focused pane: `soho plugin team` (and `--view doctor` for the doctor view). The first line is always `soho · <workspace> · <cwd>`; `1`–`4` (or `Tab`) switch the views, each reloads on demand (no auto-refresh) and shows the CLI's exit code and stderr when a call fails:

1. **team** (`equipe` on screen) — what the team is doing (`explain`, wrapped) and its workers: the first roster table, one line per worker, `↑`/`↓` select (orchestrator first as the roster gives it). `Enter` opens a scrollable report of the selected worker (`collect <agent> --lines 60`, `↑`/`↓` and `PgUp`/`PgDn` scroll). `x` confirms on the panel (`release --close <agent> in <workspace> (<cwd>)? y/N`) and, with `y`, releases that worker (`--close`) and reloads the view.
2. **doctor** — the output of `soho doctor` for the focused workspace.
3. **resources** (`recursos` on screen) — the `gc` dry-run (pressure). `g` confirms (`gc --yes in <cwd>? y/N`) and, with `y`, runs `gc --yes` and reloads.
4. **friction** — `soho friction --summary`.

A confirmation runs its write only on a `y` pressed on its own after the prompt has been on screen for 0.4 s with no other input: a paste (the panel turns on the terminal's bracketed paste and drops pasted text) or a key typed along with the one that opened it never confirms.

`q` closes the panel from a main view and `Ctrl-C` from any view; `Esc` backs out of a report or a confirmation and closes a main view. Every read call runs in the target's cwd with the target's `HERDR_*` ids and `SOHO_NOWRITE=1`. A focused pane from another workspace, or whose cwd does not exist, shows the cause on one line instead of the panel, and closes with `Esc`.

## Machine inventory

`soho inventory --json` reads the selected local terminal backend and prints one schema 1 JSON object. It works without a caller terminal and under `SOHO_NOWRITE=1`; it discovers projects from live terminal working directories and their canonical Git roots, including linked worktrees. `soho capabilities --json` advertises `"inventory": 1` when the command is available.

Each project opts in through its own `.agents/soho.conf`:

```ini
inventory=show
inventory_name=example-project
```

`show` includes the project's display name, sessions and live registered agents; `hidden` contributes only merged counts for `working`, `needs_you`, `done`, `idle` and `unknown`; `off` contributes nothing and is the default. A missing key, invalid mode or unreadable configuration fails closed. User and session settings and `SOHO_INVENTORY` may only lower the project's mode. Only the project file supplies `inventory_name`; an unset name uses the canonical project root's base name.

The session's registered orchestrator appears first, with its `soho title` objective, followed by workers in roster order. Only live agents with matching registration are listed. Closed job terminals stay omitted while the job waits for a person. Optional model, effort, task and state timestamp fields remain explicit JSON nulls when unavailable; titles have at most 120 code points. The output retains an ordered prefix of complete agents, limited to 500 shown agents and 4 MiB including the final newline. `truncated: true` means eligible shown agents were omitted by either limit; the prefix may be empty. Hidden counts include all eligible hidden agents.

The output carries no working, state or report paths, environment, arguments, screens, dialogs, command output, brief content or report content. Hidden projects disclose no names, session or terminal IDs, roles, assistants, models or titles. Exit 0 means an inventory was printed, including an empty one; exit 2 means invalid usage; exit 4 means the local terminal server could not be read and stdout is empty.

## Develop locally

Use Go 1.26 or newer. The one direct third-party Go module dependency is `modernc.org/sqlite` (pure Go, `CGO_ENABLED=0`), for the local database; there is no generator step:

```text
go test ./...
go test -race -timeout=60m ./...
go vet ./...
go build ./cmd/soho
go run ./cmd/soho-release build --version dev --dest dist
```

Run focused tests while editing, then the integrated tests, race detector, formatting and vet gates before shipping. The integrated race suite uses a 60-minute package watchdog because native fixture CLIs are re-executed under instrumentation; individual behavior deadlines remain unchanged. The release tool builds six native artifacts, stages `THIRD_PARTY_NOTICES.md` and writes `SHA256SUMS` into a fresh directory; it refuses an existing destination. Its publish command requires explicit release authority. Cross-compilation verifies compilation only; affected process, locking, installation and terminal behavior also need native target execution. Frozen compatibility JSON under `internal/testdata/legacy` preserves historical oracle bytes without a JavaScript generator. The [evaluation protocol](docs/evaluation-protocol.md) describes the native evaluator.

For configuration, commands, and the report contract, see the [guide](docs/guide.md) and the [skill](skills/soho/SKILL.md). The [architecture](docs/architecture.md) explains the boundary between the CLI and optional plugin.

## References

External sources that shaped what soho does:

- [agent-native](https://github.com/builderio/agent-native): the questions the `tester` answers before adding a test, the rule that a check that exercised nothing is not a pass, and the habit of naming the recurring friction pattern a change is meant to stop before that change lands, so the fix is checked against the pattern stopping. The verdict a `researcher` or `scouter` gives on a bug, one-off, pattern, known or needs more information, comes from there too.
- [Google DESIGN.md](https://github.com/google-labs-code/design.md): the format the interface contract is written in — machine-readable design tokens with the prose that applies them.
- [Expose your design system to LLMs](https://hvpandya.com/llm-design-systems): the case for spec files and token layers that keep a design system consumable by agents across sessions.
- [@shadcn/lint](https://github.com/shadcn-ui/lint): design-system rules an agent can verify, with a diagnostic that names what is allowed instead of only what is wrong.
- [Solving code review at Anthropic](https://claude.dev/blog/solving-code-review-at-anthropic/): a reviewer names the class of the error instead of each symptom, lists the places in one finding, and does not repeat a finding the author already answered.
