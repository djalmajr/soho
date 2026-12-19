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
- Nothing is configurable from the environment: the home, the proof and the copy are derived from the repository root with `pwd -P`, the tools that answer the proof or write in the sandbox (`pgrep`, `ps`, `lsof`, `id`, `dscl`, `shasum`, `mktemp`, `readlink`) are pinned to their absolute system paths, and `HOME`, `TMPDIR` and `PWD` of the caller decide nothing. `npx` (and the Node toolchain behind it) comes from the caller's `PATH`: it runs the suite, it never answers the proof.
- The person's own state is named by the account's home from the directory service (`dscl . -read /Users/<user> NFSHomeDirectory`, canonical, and a run with no answer from it does not run), never by `HOME`; `~/.config/herdr-app` and `~/.local/state/herdr-core` are derived from it only.
- Every path either script writes, creates or reads as proof goes through one resolver: `/bin/realpath` when the system has it, otherwise `cd -P` plus a `readlink` loop bounded at 32 links, so a final symlink is resolved too. Containment is a boundary-safe prefix check on that canonical form, and both scripts refuse before `mkdir -p` when a canonical target is outside `.tmp/e2e`.
- After the run, `scripts/run.sh` cleans up by process id, never through `hc server stop`: it records the `herdr-core` pids that exist before the suite, and after it only a pid that is new, still running, named `herdr-core`, and proven by `lsof -p <pid> -Fn` — each path resolved to its canonical form — to hold a file under the canonical fake home and nothing under the directory-service home is sent SIGTERM. The line it prints names that pid and the path that proved it.
- Liveness is never a guess: `ps -p <pid> -o comm=` and `kill -0` are both read, a zombie counts as gone, and a lookup that cannot be trusted fails the run instead of being read as "already exited".
- Everything else stops nothing and fails the run: no new pid after the final pass is a clean no-op, while a pid that cannot be proven, an `lsof` that fails or does not answer within 10 s, or a home link that no longer points at `.tmp/e2e/home` — re-checked right before the suite and again right before the signal — refuse.
- The app starts more than one core and they do not all appear or exit at once, so the candidate set is sampled for the whole 15 s window and read once more at the end: a core that appears late is handled by the same proof, two or more still running at the deadline are ambiguous, and a set that is still moving with no single core to act on fails the run without signalling any of them. After the cleanup a last 5 s recheck fails the run, without signalling, when a new `herdr-core` that holds state under this run's home started after the final pass and is still running (every `hc` command of any agent on the host is a `herdr-core` process too, so one that holds nothing under the home is not this run's).

## Running it

The e2e CLI needs Node.js 22.22.3 or newer on 22, or 24.8.0 or newer; it refuses older versions before any test runs.

```bash
cd e2e
npm install
npm run test:e2e -- tests/herdr-launch.e2e.ts --retries 0
```

`npm run test:e2e:prepare` builds the copy on its own; `npm run test:e2e`
prepares and runs. Results land in `.e2e/`, which is git-ignored.
