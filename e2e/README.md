# e2e

Desktop end-to-end tests for Herdr, run with [e2e](https://e2e.com) and its
native macOS engine.

## What it proves

One behavior today: the app opens its own window and that window is readable
through the macOS accessibility tree (`tests/herdr-launch.e2e.ts`).

## Platform and where it runs

macOS only: the desktop engine drives the accessibility tree, so a Linux or
Windows run stops with `UNSUPPORTED_CAPABILITY` before any test starts.

Local only. There is no CI job for this suite: the run needs Accessibility and
Screen Recording granted to the app that starts e2e, and it drives a real GUI
app.

## Isolation

The suite reads and copies `/Applications/Herdr.app`; it never launches, stops or writes the Herdr.app, the configuration or the herdr-core a person is using.

- `scripts/prepare.sh` copies `/Applications/Herdr.app` to `.tmp/e2e/app/HerdrE2E.app` and gives the copy its own bundle id, `dev.herdr.app.e2e`. LaunchServices hands a `dev.herdr.app` launch to the copy that is already running, so a distinct bundle id is what lets the engine launch a copy of its own.
- The copy's executable is a small shim that drops the `-ApplePersistenceIgnoreState` pair the engine always sends, because Herdr exits on an unknown argument. It execs the real binary, so the engine still tracks the pid; the shim is written to a temporary file in the same directory and renamed, so the executable path is never half written.
- `scripts/prepare.sh` refuses to run at all when the sandbox, the app directory, the copy bundle, its `Contents`, `Contents/MacOS`, `Herdr`, `Herdr.real` or the fake home is a symlink or resolves outside `.tmp/e2e/`.
- The run sets `HOME` to `/tmp/soho-e2e-<8 hex of the sha256 of the repository root>`, a symlink to `.tmp/e2e/home`. The short path matters: macOS refuses a unix socket path over 103 bytes and the app serves `<home>/.config/herdr-app/herdr-app.sock`. The name is derived per checkout, so two checkouts on one host never share a home, and every byte of state stays inside the worktree.
- Nothing is configurable from the environment: the home, the copy and the person's identity are derived from the repository root with `pwd -P` and the directory service, and `HOME`, `TMPDIR` and `PWD` of the caller decide nothing. Both scripts set `PATH=/usr/bin:/bin:/usr/sbin:/sbin` at the top; `npx` is resolved from the caller's `PATH` before that line, must be an absolute executable path, and runs as `PATH="$(dirname "$npx"):$(dirname "$HC"):/usr/bin:/bin" "$npx" e2e run …`, where `HC` is that same `<directory-service home>/.local/bin/hc`, so the Node toolchain the suite was installed with is the one that runs, and the copy finds the account's own `hc` (`<directory-service home>/.local/bin`) when it starts its core with `hc connect`; without that directory the copy opens with no core at all.
- The person's own state is named by the account's home from the directory service (`dscl . -read /Users/<user> NFSHomeDirectory`, canonical, and a run with no answer from it does not run), never by `HOME`; `~/.local/bin/hc` and `~/.local/state/herdr-core` are derived from it only.
- Every path the two scripts create, write or remove inside `.tmp/e2e` — the sandbox, `tmp`, `home`, the app directory, the copy bundle, its `Contents`, `Contents/MacOS`, `Herdr` and `Herdr.real` — and the `/tmp` home link go through one resolver: `/bin/realpath` when the system has it, otherwise `cd -P` plus a `readlink` loop bounded at 32 links, so a final symlink is resolved too. Containment is a boundary-safe prefix check on that canonical form, and both scripts refuse before `mkdir -p` when the sandbox, `tmp` or `home` resolves outside `.tmp/e2e`; the `/tmp` home link is checked right after those directories exist, before the suite or `hc` runs. `/Applications/Herdr.app` is only read and copied, and the two programs they run (`npx` and `hc`) are executed by the path they were derived from, not resolved.
- After the run, `scripts/run.sh` stops the copy's core with one call: `env -i HOME=/tmp/soho-e2e-<hash> PATH=/usr/bin:/bin:/usr/sbin:/sbin <directory-service home>/.local/bin/hc server stop --json`. The emptied environment and the fake home's link are what make that call reach the copy and nothing else; `hc server status` is never called, because with no core running it starts one.
- The call is made only when the fake home's control socket `<home>/.local/state/herdr-core/default/default.sock` exists — that socket appears while the copy's core runs and `hc` removes it when the core stops. No socket is a clean no-op that prints one line and starts nothing.
- The answer must be exactly `{"stopped":true}` or `{"stopped":false}`, the only two this `hc` (0.1.23) gives. An answer carrying anything else — a core `id` included — fails the run, so no `core.json` is read for a comparison.
- After `{"stopped":true}` the run fails unless the socket is gone within 10 s. `{"stopped":false}` means nothing was running and the socket is stale (`hc` leaves it in place, for example after a run that crashed before its cleanup): that is a clean no-op that says so.
- A core of the copy does not show up as `herdr-core` in `pgrep`: it runs from `Herdr Core.app/Contents/MacOS/herdr-core` under the name `hc`, because that is the executable the suite's home invokes. Any check that looks for the name `herdr-core` misses it.

## Running it

The e2e CLI needs Node.js 22.22.3 or newer on 22, or 24.8.0 or newer; it refuses older versions before any test runs.

```bash
cd e2e
npm install
npm run test:e2e -- tests/herdr-launch.e2e.ts --retries 0
```

`npm run test:e2e:prepare` builds the copy on its own; `npm run test:e2e`
prepares and runs. Results land in `.e2e/`, which is git-ignored.
