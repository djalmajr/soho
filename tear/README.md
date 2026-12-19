# tear — soho roster model tests (SOH-823)

Tear model tests for soho's roster lifecycle: a Go process host drives the real `soho` binary through `tear test --host '<command>'`, and Tear finds, shrinks and replays roster bugs from a `tpbt1_` token.

This is test-only infrastructure: nothing here is linked into the product binary (`go list -deps ./cmd/soho` stays at 272 packages), and no run touches the repository's `.soho/`, the user's configuration or any global install.

## Layout

- `host/main.go` — the host (`package main`, `go run ./tear/host` from the repository root): the model test itself (describe, choices, act, settle, check, close) over Tear's JSON-lines host protocol v4.
- `host/protocol.go` — the v4 codec: strict request decoding (unknown fields, a missing `id`, trailing JSON and numeric clocks are refused; a JSON `null` where the reference expects an array, object or map is a refusal, never a nil container), every reply field the reference decoder requires (including `decisions.*.forced`), chunk-frame reassembly up to the protocol's limits, decimal-string clocks, the 1 MiB line cap, and the fd 3/4 channel Tear starts a host command on. A decode failure that carries an id is answered with a protocol reply and serving continues; a decode failure without one (invalid JSON, a non-object frame, a missing or invalid id) writes no frame and stops serving, exactly as the reference's `serveSystemOn` rethrows them.
- `host/fakehc/main.go` — the fake `hc` (herdr-core) the host puts first on PATH so `soho` runs with `SOHO_TRANSPORT=hc` without a real core.
- `test/` — empty on purpose: Tear 0.4.0 runs a `--host '<command>'` target on its own, and a `*.tear.ts` file cannot mount a process host of another language (its hosts are local or JS-engine; a file positional even takes precedence over `--host`). The model lives in the Go host.
- `package.json` / `package-lock.json` — `@anomaly/tear` and `bun` as dev dependencies, project-local (no global installs).

## Run it

```sh
cd tear
npm install
npm run test:tear
```

`npm run test:tear` is `tear test roster --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 20`; run Tear from `tear/` (the host command walks to the repository root itself when started elsewhere).

Exit codes are Tear's: 0 pass, 1 failure found, 2 inconclusive, 3 usage or infrastructure error.

## The planted bug

The test carries one planted bug, `stale-roster`, declared in the host's `describe` and selected with `--plant-bug` (or `--bug-name stale-roster`): the observe reports the roster as it stood before the step's action, so a spawned worker's row is missing from the snapshot the check reads.

```sh
cd tear
npx tear test roster --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 20 --plant-bug   # exits 1, prints tpbt1_…
npx tear test --host "bash -c 'cd .. && exec go run ./tear/host'" --test roster --plant-bug --replay <token> --twice
```

`--twice` replays the token twice and compares every exchange; a divergence would mean the run depends on the wall clock.

## What one trial does

One trial is one soho instance. On `open` the host creates an exclusive random-suffix directory `.tmp/soh823/state-<random>/` in the repository (never reusing a directory a former process left behind) and runs every `soho` command there with:

- `SOHO_TRANSPORT=hc` and `SOHO_STATE_DIR` under the trial directory;
- the fake `hc` and a fake `pi` assistant first on `PATH` (the real ones stay unreachable: nothing shadows the user's installs, the trial's `PATH` entry wins);
- `HOME`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_STATE_HOME`, `XDG_DATA_HOME` and `TMPDIR` under the trial directory;
- `SOHO_DIR`, `HERDR_SOHO_DIR`, `HERDR_SOHO_STATE_DIR`, `SOHO_NOWRITE`, `SOHO_AGENT` and `SOHO_REGISTRY_DIR` removed, so no variable can point the trial back at real state.

The actions are `soho spawn implementer --kind pi --name <name>` and `soho release <name> --close` over a pool of four names (`soh823-w0`…`soh823-w3`), and the observe reads the roster rows (`agents.tsv`, names column only — the wall-clock `started` column stays out of every snapshot, so `--twice` stays deterministic).

At every quiet step the check asserts the roster invariants, both directions: `spawned-present` (every live worker has a row), `released-absent` (a released or never-spawned name has none) and `no-duplicates` (no name holds two rows).

## The fake surfaces

The fake `hc` answers only the argv soho actually sends in this stage — each exactly as the client emits it, with the client's `--json` in the options region (`connect --json`, `get <addr> --json`, `read <addr> --lines N --json`, `ls --label soho.session=<id> --json` or `ls --json`, `kill <addr> --json`, `rm <addr> --json`) — logging every launch as one JSON line in the trial's `fakehc.log`:

- `connect --json` — the JSON-RPC channel: `hello` answers generation 1; `terminal.run` answers with the requested name as the address.
- `get <addr> --json` — one live, reported, idle terminal record with the `soho.session` label and a legacy `pi` argv (the record that resolves the session, decides startup readiness and passes release's Pi-launch verification).
- `read <addr> --lines N --json` — the fake worker's screen with the pi ready footer (a bullet line naming the model), the screen SOH-779's readiness proof waits for; `N` is a canonical decimal (no leading zero except `0`, no sign), and a non-canonical count is an unplanned argv.
- `ls --label soho.session=<id> --json` — an empty terminals list; `ls --json` (the machine-wide listing) answers the same.
- `kill <addr> --json` / `rm <addr> --json` — the finished record, then exit 3 (record gone).

Any other argv — an unknown flag on a planned command or a non-canonical `--lines` count (`05`, `000`, `-1`) included — exits 65 with a stderr error naming the exact argv, so an unplanned call fails loudly instead of being silently stood in for. The fake `pi` assistant is an `exit 0` shell script: spawn looks the kind's executable up on PATH and the fake core never runs it.

## Processes

The host runs `soho` to completion under a 120 s bounded context and holds every process it starts by identity — the held `exec.Cmd`, never a bare PID. At `close` it signals only the processes it still holds unreaped: a reaped process is never signalled, because its PID may belong to another process by now. The fake `hc` and `pi` are started by soho itself and die with it. Stage 1 arms no wake children.

## Limits

Stage 1 covers the roster lifecycle only: wake records, settle/accept markers and the release open-task warning ("lease") are later stages, and the model's node count stays one (the two-orchestrator system test is its own stage).