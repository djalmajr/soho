# e2e

Desktop end-to-end tests for Herdr, run with [e2e](https://e2e.com) and its native macOS engine.

## What it proves

Three behaviors today: the app opens its own window and that window is readable through the macOS accessibility tree (`tests/herdr-launch.e2e.ts`), the `soho-team` mod opens in the copy as an overlay the app's own status lists (`tests/soho-team-panel.e2e.ts`), and the agent opens a plain terminal in the copy through the window's own drawn controls, proved by the copy's core (`tests/soho-team-agent.e2e.ts`).

## Platform and where it runs

macOS only: the desktop engine drives the accessibility tree, so a Linux or Windows run stops with `UNSUPPORTED_CAPABILITY` before any test starts.

Local only. There is no CI job for this suite: the run needs Accessibility and Screen Recording granted to the app that starts e2e, and it drives a real GUI app.

## Isolation

The suite reads and copies `/Applications/Herdr.app`; it never launches, stops or writes the Herdr.app, the configuration or the herdr-core a person is using.

- `scripts/prepare.sh` copies `/Applications/Herdr.app` to `.tmp/e2e/app/HerdrE2E.app` and gives the copy its own bundle id, `dev.herdr.app.e2e`. LaunchServices hands a `dev.herdr.app` launch to the copy that is already running, so a distinct bundle id is what lets the engine launch a copy of its own.
- The copy's executable is a small shim that drops the `-ApplePersistenceIgnoreState` pair the engine always sends, because Herdr exits on an unknown argument. It execs the real binary, so the engine still tracks the pid; the shim is written to a temporary file in the same directory and renamed, so the executable path is never half written.
- `scripts/prepare.sh` refuses to run at all when the sandbox, the app directory, the copy bundle, its `Contents`, `Contents/MacOS`, `Herdr`, `Herdr.real` or the fake home is a symlink or resolves outside `.tmp/e2e/`.
- The run sets `HOME` to `/tmp/soho-e2e-<8 hex of the sha256 of the repository root>`, a symlink to `.tmp/e2e/home`. The short path matters: macOS refuses a unix socket path over 103 bytes and the app serves `<home>/.config/herdr-app/herdr-app.sock`. The name is derived per checkout, so two checkouts on one host never share a home, and every byte of state stays inside the worktree.
- Nothing is configurable from the environment: the home, the copy and the person's identity are derived from the repository root with `pwd -P` and the directory service, and `HOME`, `TMPDIR` and `PWD` of the caller decide nothing. Both scripts set `PATH=/usr/bin:/bin:/usr/sbin:/sbin` at the top; `npx` is resolved from the caller's `PATH` before that line, must be an absolute executable path, and runs as `PATH="$(dirname "$npx"):$(dirname "$HC"):/usr/bin:/bin" "$npx" e2e run …`, where `HC` is that same `<directory-service home>/.local/bin/hc`, so the Node toolchain the suite was installed with is the one that runs, and the copy finds the account's own `hc` (`<directory-service home>/.local/bin`) when it starts its core with `hc connect`; without that directory the copy opens with no core at all.
- The person's own state is named by the account's home from the directory service (`dscl . -read /Users/<user> NFSHomeDirectory`, canonical, and a run with no answer from it does not run), never by `HOME`; `~/.local/bin/hc` and `~/.local/state/herdr-core` are derived from it only.
- Every path the two scripts create, write or remove inside `.tmp/e2e` — the sandbox, `tmp`, `home`, the app directory, the copy bundle, its `Contents`, `Contents/MacOS`, `Herdr` and `Herdr.real` — and the `/tmp` home link go through one resolver: `/bin/realpath` when the system has it, otherwise `cd -P` plus a `readlink` loop bounded at 32 links, so a final symlink is resolved too. Containment is a boundary-safe prefix check on that canonical form, and both scripts refuse before `mkdir -p` when the sandbox, `tmp` or `home` resolves outside `.tmp/e2e`; the `/tmp` home link is checked right after those directories exist, before the suite or `hc` runs. `/Applications/Herdr.app` is only read and copied, and the two programs they run (`npx` and `hc`) are executed by the path they were derived from, not resolved.
- `scripts/prepare.sh` installs the mod the suite drives the way the mod's own README says: the whole `plugin/herdr-app/soho-team` folder under `<fake home>/.config/herdr-app/mods/soho-team/`. It refuses a symlink in the source or at the destination, refuses a source missing any of the seven files the mod keeps together, and re-copies only when the two folders' contents differ, so a second prepare leaves an identical folder as it is. Herdr writes `gpui-kit.d.ts` and `jsconfig.json` into a mod folder it loaded with its panel open; those extras make the next prepare re-copy, which is the normalization, not a second install.
- A home that never recorded one opens the "Welcome to Herdr" sheet by itself: the key is `frame.welcomed` in the fake home's `.config/herdr-app/shared.json`, the one the sheet writes when it is finished or skipped. `scripts/prepare.sh` pre-seeds it, with the value the sheet's own skip path writes and keeping every other key the app had stored, so every launch starts past the sheet instead of a test clicking it away.
- After the run, `scripts/run.sh` stops the copy's core with one call: `env -i HOME=/tmp/soho-e2e-<hash> PATH=/usr/bin:/bin:/usr/sbin:/sbin <directory-service home>/.local/bin/hc server stop --json`. The emptied environment and the fake home's link are what make that call reach the copy and nothing else; `hc server status` is never called, because with no core running it starts one.
- The call is made only when the fake home's control socket `<home>/.local/state/herdr-core/default/default.sock` exists — that socket appears while the copy's core runs and `hc` removes it when the core stops. No socket is a clean no-op that prints one line and starts nothing.
- The answer must be exactly `{"stopped":true}` or `{"stopped":false}`, the only two this `hc` (0.1.23) gives. An answer carrying anything else — a core `id` included — fails the run, so no `core.json` is read for a comparison.
- After `{"stopped":true}` the run fails unless the socket is gone within 10 s. `{"stopped":false}` means nothing was running and the socket is stale (`hc` leaves it in place, for example after a run that crashed before its cleanup): that is a clean no-op that says so.
- A core of the copy does not show up as `herdr-core` in `pgrep`: it runs from `Herdr Core.app/Contents/MacOS/herdr-core` under the name `hc`, because that is the executable the suite's home invokes. Any check that looks for the name `herdr-core` misses it.

## Observing the copy

With the `soho-team` panel open, four channels see the copy and they see different things. The panel is an overlay of the window, not a terminal, and the window draws itself, so the accessibility tree carries one node, the window (`#root window "Herdr"`), and no control for the panel before or after it opens.

- The accessibility tree through the engine: the window and its title, nothing of the panel; enough to prove the window exists, not what is on it.
- Screenshots, the engine's artifacts and `herdr-app shot`: both show the panel as drawn; neither can be asserted without vision, which is the `agent.act` channel.
- `env -i HOME=<fake link> PATH=/usr/bin:/bin <account hc> ls --json`: the copy's core terminals, `"terminals": []` with only the panel open. The panel is not a terminal and never appears here; a worker opened from the panel is a core terminal (the panel peeks at it with `terminal.peek`), so this is the list that could prove one exists.
- `herdr-app status` against the fake home: the window's own answer, `overlays` and `errors`. With the panel open it lists `"soho-team"` in `overlays`, and this is the channel the test asserts on: `herdr-app do mod.open --name soho-team` runs the same command the palette runs, and the read-only status is what sees it; every one of these calls the suite makes goes through `herdrAppPinned` in `e2e/e2e.config.ts`, pinned to the copy's socket and refused unless the pid behind it is the copy's `Herdr.real`.

## The agent step and its key

`tests/soho-team-agent.e2e.ts` is the agent step: it opens the copy and the panel, then `agent.act` drives the window, which draws its controls and lists none of them in the accessibility tree, so the act reads screenshots and taps by point.

Point taps need physical input, which exists only in agent mode (`e2e/e2e.config.ts:68-73`, `:248-252`): the desktop engine answers taps at a point only with physical input, so plain mode keeps the app in the background. The target is chosen at config load by one environment variable, `SOHO_E2E_TARGET`: unset or `plain` yields only `herdr`, `agent` yields only `herdr-agent`, and anything else fails at load; the npm script sets the variable for the agent run, and each test skips with one line, before opening the app, when the variable names another mode. Both modes point at the same copy.

The config also guards `HOME` itself (`e2e/e2e.config.ts:18-60`): it must be `/tmp/soho-e2e-<first 8 hex of sha256 of the checkout>`, the same rule as `e2e/scripts/run.sh:36`; it must be a symbolic link to this checkout's `.tmp/e2e/home`, checked with `lstat` and not only with `realpath`; that home must be a real directory; and its realpath must stay inside the checkout. A plain `npx e2e run` therefore cannot aim the suite at the person's Herdr state, nor at a fake home that is a link to it.

The agent model comes from three variables of the run: `E2E_AGENT_BASE_URL` (an OpenAI-compatible base URL), `E2E_AGENT_MODEL` (the model id) and `E2E_AGENT_API_KEY` (the key), read in `e2e/e2e.config.ts:92-99`; the provider is named `agent` there and the model must accept image input, because the act reads screenshots.

The key comes only from `E2E_AGENT_API_KEY` in the environment of the run (`e2e/e2e.config.ts:98`). Nothing in the repository holds it, and the launched app never receives it: the engine gives the app only a minimal environment. The same value under `secrets` (`e2e/e2e.config.ts:258`) registers it for the engine's redaction: a key a custom provider reads is not redacted in artifacts unless it is registered or named under `secrets` (`e2e/node_modules/e2e/docs/reference/security.mdx:290-294`).

The act's obligation is proved away from the window: the new core terminal appears in `env -i HOME=<fake link> PATH=/usr/bin:/bin <account hc> ls --json` with a shell as its program, and the test closes it with `hc kill` and `hc rm` in that same emptied environment.

The replay cache lands in `.e2e/cache/`, which `.gitignore` keeps ignored, and is not committed: on a desktop target whose accessibility tree is the single window node Herdr draws — no panel or terminal control listed, and the window name unchanged when a terminal opens — the engine records nothing from `agent.act`. The recording delta compares the semantic nodes that appeared or vanished and whether the route moved, and stages nothing when both are empty (`e2e/node_modules/@e2e-dev/core/dist/agent/step-cache.js:536-549`, the `no-change` return); the single-node tree is measured with the engine's own delta log (`F5 title before: Herdr`, `F5 title after: Herdr`), so the delta is always empty on this app. A tree that lists more controls, or whose route moves, records and replays as usual; `--strict-cache` and `REPLAY_STALE` keep their meaning there.

## Running it

The e2e CLI needs Node.js 22.22.3 or newer on 22, or 24.8.0 or newer; it refuses older versions before any test runs.

```bash
cd e2e
npm install
npm run test:e2e
npm run test:e2e:agent -- --retries 0
```

The first command runs the launch, panel and agent tests on the `herdr` target, where the agent test skips itself; the second runs the agent test on the `herdr-agent` target, which needs the three variables exported in the run shell. With any of them unset the agent test skips itself before opening anything, with one line naming the missing variables, and the other tests pass either way. A run with all three set and an invalid key fails at the step with `MODEL_PROVIDER_FAILED`.

`npm run test:e2e:prepare` builds the copy on its own; `npm run test:e2e` prepares and runs. Results land in `.e2e/`, which is git-ignored.

`npm run test:scripts` runs `scripts/scripts.test.sh`, the guards of the two scripts themselves: it sources each with `SOHO_E2E_SCRIPTS_LIB=1` and drives one function per case in a throwaway directory under `.tmp/soh861-test/`, so it never builds the copy, launches anything or reads `/Applications`.

## Coverage and n/a

The suite proves four things: the copy opens its own window and the window is readable through the macOS accessibility tree (`tests/herdr-launch.e2e.ts`); the `soho-team` mod opens in the copy as an overlay the app's own status lists (`tests/soho-team-panel.e2e.ts`); the agent opens a plain terminal in the copy through the window's own drawn controls, proved by the copy's core (`tests/soho-team-agent.e2e.ts`); and owner safety holds on every run: the config refuses any HOME that is not the fake-home link (`e2e/e2e.config.ts:18-60`), every terminal a test opens is closed in a `finally` through the emptied environment, and each run stops the copy's core with one sanctioned `hc server stop` aimed at the fake home (`scripts/run.sh`); every `herdr-app` call is pinned to the copy's socket and refused unless that socket exists and the pid behind it runs the copy's executable (`herdrAppPinned` in `e2e/e2e.config.ts`), after one read-only call once answered from another running window while the copy was starting.

What is n/a, and why:

- Linux and Windows: n/a — the desktop engine runs on macOS 13 or later only, and a run on any other OS stops with `UNSUPPORTED_CAPABILITY` before any test starts (`e2e/node_modules/e2e/docs/reference/desktop.mdx:20-21`, `:180`; `e2e/e2e.config.ts:222-223`).
- `--strict-cache` replay: n/a — on this app the accessibility tree is the single window node, the engine records nothing from `agent.act` (the delta comparison is `e2e/node_modules/@e2e-dev/core/dist/agent/step-cache.js:536-549`, measured above in "The agent step and its key"), so a replay has nothing to record; `--strict-cache` and `REPLAY_STALE` keep their meaning on a tree that lists more controls.
- CI: n/a — the suite is local-only by the owner's decision: no workflow mentions it (`.github/workflows/check.yml` has zero `e2e` matches) and the run needs Accessibility and Screen Recording granted to the app that starts it plus a real GUI app.
- Opening a worker from the panel, and the focus test: n/a — every write action of the panel is armed only by a click inside the window (`confirmation()` is called only from the click handlers, `plugin/herdr-app/soho-team/main.js:848-857`, `:859`, `:870`) and the mod command channel runs only those armed confirmations (`main.js:756-760`); the panel cannot list workers outside a Herdr terminal (`plugin/herdr-app/soho-team/model.js:525-531`); and the plain target has no physical input, the only mode the engine answers point taps with (`e2e/e2e.config.ts:251`). The map of the panel's actions is in that run's report; adding a plugin surface just for a test is a product decision that is not taken here. Agent verdict flakiness is followed up in SOH-868.

## Driving the suite from a coding agent (`e2e mcp`)

`npx e2e mcp` serves the project over stdio with the project's configured engine (`e2e/node_modules/e2e/docs/reference/mcp.mdx:8-11`) and offers four tools: `open_session`, `tools`, `call` and `close_session` (`e2e/node_modules/e2e/docs/reference/mcp.mdx:78-83`). Each session reloads the config with the server's own environment, not the agent's shell (`mcp.mdx:50-53`), so the server's HOME is the one the config guard reads.

Owner safety: the server must run through the fake home, because the config refuses any other HOME at load (`e2e/e2e.config.ts:18-60`): start it from `e2e/` with `HOME` on the derived link (`scripts/run.sh:36` names it), resolving `npx` to an absolute path before pinning PATH as `scripts/run.sh:8-22` does: `npx=$(command -v npx)` then `HOME=/tmp/soho-e2e-<8 hex> PATH=/usr/bin:/bin "$npx" e2e mcp`. With another HOME the server still starts and lists tools, but every session — and every `e2e run` or `e2e explore` — fails at config load with `CONFIG_LOAD_FAILED` naming the link. The target a session opens on comes from `SOHO_E2E_TARGET` like every other command (`e2e/e2e.config.ts:68-73`): unset or `plain` for the target without physical input, `agent` for the one with physical input and the model key. Verified by starting the server under the fake home and answering `initialize` and `tools/list` with the four tools above, without opening a session.

## One exploration run

The visible flows were also mapped once with `npx e2e explore` on the agent target, with the budgets the docs allow and kept small: `--max-steps 6 --timeout 300000` against the defaults 8 and 600000 (`e2e/node_modules/e2e/docs/reference/cli.mdx:1259-1260`). Before it started the focused space's folder was a scratch directory under the worktree's `.tmp/`; the goal forbade pressing Close, Reopen, Clean up, Probe again, the effort selects, Save and Undo, and any confirmation. After it, the main checkout's `.agents/soho.conf` measured sha256 `29df6024ffb805f2536d5d7361483b5c4b562ec032b79ed67cf8a20bf5f722a6` with mtime Dec 16 07:55, before the run's window; the before-run hash of that file was not captured, so what is measured is that it stood untouched across the run, the worktree holds no `.agents/soho.conf` before or after, and the scratch directory holds no `.agents/`, so no `soho gc` or `config set` ran. The run ended `aborted` after one step of 19 actions with no findings; the flows it confirmed, from the step summary captured at run time (the `run.explore` record in `.e2e/report.json` was later overwritten by other runs):

- the main terminal view: sidebar spaces, the tab bar with its `+`, the agents panel, the Files/Changes toggles, the machine selector and the gear;
- the Files panel: a read-only project tree whose folder rows give no visible expand or select on a click;
- the gear menu: New space, New window, Clean up, Probe again, Close window, Settings…, Keyboard shortcuts and Undo last change — the forbidden items were listed, not pressed;
- the machine dropdown: a popup with a textbox and one machine entry;
- clicking sidebar space rows: the selection changes and the panel area updates with it.

## Reporter

The suite runs the default `list` reporter: `e2e/e2e.config.ts` declares no `reporters`, and `list` is the default (`e2e/node_modules/e2e/docs/reference/reporters.mdx:60`). The HTML report comes from `htmlReporter()`, which writes `<output>/report.html` (`reporters.mdx:44`) under the output directory, `.e2e` by default (`e2e/node_modules/e2e/docs/reference/cli.mdx:817`); the suite does not configure it, so `npx e2e report` exits 2 naming `no HTML report at .e2e/report.html`, and the reporter's own output stays inside `e2e/.e2e`; the run additionally writes inside the worktree's `.tmp/e2e` — the app copy, the fake home and its scratch — and creates the `/tmp/soho-e2e-…` link the config guard checks, all confined to the checkout or a link into it.
