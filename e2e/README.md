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
- Nothing is configurable from the environment: the home, the proof and the copy are derived from the repository root, so a caller cannot point the suite or its cleanup at another installation.
- After the run, `scripts/run.sh` cleans up by process id, never through `hc server stop`: it records the `herdr-core` pids that exist before the suite, and after it only a pid that is new, still running, named `herdr-core`, and proven by `lsof -p <pid> -Fn` to hold a file under the canonical fake home and nothing under `~/.local/state/herdr-core` or `~/.config/herdr-app` is sent SIGTERM. The line it prints names that pid and the path that proved it.
- Everything else stops nothing and fails the run: no new pid is a clean no-op, while a pid that cannot be proven, an `lsof` that fails or does not answer within 10 s, or a home link that no longer points at `.tmp/e2e/home` — re-checked right before the suite and again right before the signal — refuse.
- The app starts more than one core and they do not all exit at once, so the candidate set is sampled until it holds at most one new pid and stops changing; two or more still running after 15 s are ambiguous, and the run fails without signalling any of them.

## Running it

```bash
cd e2e
npm install
npm run test:e2e -- tests/herdr-launch.e2e.ts --retries 0
```

`npm run test:e2e:prepare` builds the copy on its own; `npm run test:e2e`
prepares and runs. Results land in `.e2e/`, which is git-ignored.
