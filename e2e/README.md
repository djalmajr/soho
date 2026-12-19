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

The suite never touches the Herdr.app a person is using.

- `scripts/prepare.sh` copies `/Applications/Herdr.app` to `.tmp/e2e/app/HerdrE2E.app` and gives the copy its own bundle id, `dev.herdr.app.e2e`. LaunchServices hands a `dev.herdr.app` launch to the copy that is already running, so a distinct bundle id is what lets the engine launch a copy of its own.
- The copy's executable is a small shim that drops the `-ApplePersistenceIgnoreState` pair the engine always sends, because Herdr exits on an unknown argument. It execs the real binary, so the engine still tracks the pid.
- The run sets `HOME` to `/tmp/soho-e2e-<8 hex of the sha256 of the repository root>`, a symlink to `.tmp/e2e/home`. The short path matters: macOS refuses a unix socket path over 103 bytes and the app serves `<home>/.config/herdr-app/herdr-app.sock`. The name is derived per checkout, so two checkouts on one host never share a home, and every byte of state stays inside the worktree.
- After the run, `scripts/run.sh` stops that copy's herdr-core, and only when the core it reports keeps its state under the fake home. A core it cannot prove is the copy's is left alone and the run fails.

## Running it

```bash
cd e2e
npm install
npm run test:e2e -- tests/herdr-launch.e2e.ts --retries 0
```

`npm run test:e2e:prepare` builds the copy on its own; `npm run test:e2e`
prepares and runs. Results land in `.e2e/`, which is git-ignored.
