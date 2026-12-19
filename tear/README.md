# tear — soho roster, wake and settle model tests (SOH-823)

Tear model tests for soho's roster, wake and task-settle lifecycle: a Go process host drives the real `soho` binary through `tear test --host '<command>'`, and Tear finds, shrinks and replays model bugs from a `tpbt1_` token.

This is test-only infrastructure: nothing here is linked into the product binary (`go list -deps ./cmd/soho` stays at 272 packages), and no run touches the repository's `.soho/`, the user's configuration or any global install.

## Layout

- `host/main.go` — the host (`package main`, `go run ./tear/host` from the repository root): the model tests themselves (describe, choices, act, settle, check, close) over Tear's JSON-lines host protocol v4. One host serves all three tests; `open` selects the test tear named (`roster`, `wake` or `settle`).
- `host/wake.go` — the wake model: the arm/re-arm/`--add`/`already-complete`/child-end actions over the real `soho wait --wake`, the observe snapshot (roster + wake records) and the invariants the check runs.
- `host/settle.go` — the settle model: spawn, the real `soho dispatch <agent> <brief> --no-wait`, the worker's report at the path the task-report pointer soho wrote, the foreground `soho wait <agent>` settle, `soho accept <agent>` and the plain/`--close`/`--force` release forms over a two-name pool; the observe snapshot (roster + the task, settlement and accepted facts of every pool worker) and the invariants the check runs — WaitHasReport, NoStaleSettlement, the acceptance record and the SOH-434 force warning, the properties `docs/formal/worker_lifecycle.tla` states.
- `host/protocol.go` — the v4 codec: strict request decoding (unknown fields, a missing `id`, trailing JSON and numeric clocks are refused; a JSON `null` where the reference expects an array, object or map is a refusal, never a nil container), every reply field the reference decoder requires (including `decisions.*.forced`), chunk-frame reassembly up to the protocol's limits, decimal-string clocks, the 1 MiB line cap, and the fd 3/4 channel Tear starts a host command on. A decode failure that carries an id is answered with a protocol reply and serving continues; a decode failure without one (invalid JSON, a non-object frame, a missing or invalid id) writes no frame and stops serving, exactly as the reference's `serveSystemOn` rethrows them.
- `host/fakehc/main.go` — the fake `hc` (herdr-core) the host puts first on PATH so `soho` runs with `SOHO_TRANSPORT=hc` without a real core. Its Unix-only process calls — the child's kill, the supervisor's detached session and the lock the supervisor holds for its whole life — live behind build-tagged files (`proc_unix.go` / `proc_windows.go`) so the package builds on Windows too (SOH-848 tracks the Tear host on Windows). It also answers the dispatch delivery argvs (`send --help`, `schema --json`, the guarded and unguarded `send`) and derives the fictional worker's status state from the dispatched task: `working` while the state dir's task-report pointer names a current report that is not on disk yet, `idle` otherwise.
- `host/wake_test.go` — the wake model's Go tests: the fake core's wake lifecycle through the real built fakehc binary, every invariant through `checkWake`, the planted bug's drop, the arm-line parse and the handler wiring. The tests' Unix-only process check lives behind the same seam (`proc_unix_test.go` / `proc_windows_test.go`).
- `test/` — empty on purpose: Tear 0.4.0 runs a `--host '<command>'` target on its own, and a `*.tear.ts` file cannot mount a process host of another language (its hosts are local or JS-engine; a file positional even takes precedence over `--host`). The models live in the Go host.
- `package.json` / `package-lock.json` — `@anomaly/tear` and `bun` as dev dependencies, project-local (no global installs).

## Run it

```sh
cd tear
npm install
npm run test:tear    # roster, 20 runs
npm run test:wake    # wake, 30 runs
npx tear test settle --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 30    # settle, 30 runs
```

`npm run test:tear` is `tear test roster --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 20`; `npm run test:wake` is the same shape for the `wake` test at 30 runs. The settle test has no npm script of its own; the line above is its run. Run Tear from `tear/` (the host command walks to the repository root itself when started elsewhere).

Exit codes are Tear's: 0 pass, 1 failure found, 2 inconclusive, 3 usage or infrastructure error.

## The planted bugs

Each test carries one planted bug, declared in the host's `describe` and selected with `--plant-bug` (or `--bug-name`):

- `stale-roster` (roster): the observe reports the roster as it stood before the step's action, so a spawned worker's row is missing from the snapshot the check reads.
- `drop-carry` (wake): the observe loses one carried agent from the wake records it reports — the last carried agent of the wake with the most agents — so `wake-records-match` fails and Tear finds, shrinks and replays it. A snapshot with no carried wake loses nothing.
- `stale-settle` (settle): the observe reports the previous task's settlement as the current one — after a second dispatch or a release that retired the settled task, the snapshot claims a settlement the model's own record does not have — so `no-stale-settlement` fails and Tear finds, shrinks and replays it. An agent that never settled loses nothing.

```sh
cd tear
npx tear test roster --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 20 --plant-bug   # exits 1, prints tpbt1_…
npx tear test --host "bash -c 'cd .. && exec go run ./tear/host'" --test roster --plant-bug --replay <token> --twice
npx tear test wake --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 30 --plant-bug     # exits 1, prints tpbt1_…
npx tear test settle --host "bash -c 'cd .. && exec go run ./tear/host'" --runs 30 --plant-bug   # exits 1, prints tpbt1_…
npx tear test --host "bash -c 'cd .. && exec go run ./tear/host'" --test settle --plant-bug --replay <token> --twice
```

`--twice` replays the token twice and compares every exchange; a divergence would mean the run depends on the wall clock. A replay without `--plant-bug` runs the same trial clean and exits 0.

## What one trial does

One trial is one soho instance. On `open` the host creates an exclusive random-suffix directory `.tmp/soh823/state-<random>/` in the repository (never reusing a directory a former process left behind) and runs every `soho` command there with:

- `SOHO_TRANSPORT=hc` and `SOHO_STATE_DIR` under the trial directory;
- the fake `hc` and a fake `pi` assistant first on `PATH` (the real ones stay unreachable: nothing shadows the user's installs, the trial's `PATH` entry wins);
- `HOME`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_STATE_HOME`, `XDG_DATA_HOME` and `TMPDIR` under the trial directory;
- `SOHO_DIR`, `HERDR_SOHO_DIR`, `HERDR_SOHO_STATE_DIR`, `SOHO_NOWRITE`, `SOHO_AGENT` and `SOHO_REGISTRY_DIR` removed, so no variable can point the trial back at real state;
- every other session-family variable the host inherited scrubbed with `testenv.IsSessionVar` — the `testutil.CleanEnv` family list (`SOHO_*`, `HC_*`, `HERDR_*` and the agent families) — `SOHO_BIN` above all: the launcher override that would otherwise point the wake child at another binary instead of the one built from this tree, and every other `SOHO_*`/`HERDR_*`/`HC_*` setting a live session exports; the child gets exactly what the trial sets above, never an `os.Environ` passthrough;
- `SOHO_WAIT_POLL_MS=500`, so a settled agent ends its wake child inside the action's bounded wait (Tear gives the host 10 s to answer an act).

**Roster actions** are `soho spawn implementer --kind pi --name <name>` and `soho release <name> --close` over a pool of four names (`soh823-w0`…`soh823-w3`), and the observe reads the roster rows (`agents.tsv`, names column only — the wall-clock `started` column stays out of every snapshot, so `--twice` stays deterministic). The check asserts `spawned-present`, `released-absent` and `no-duplicates` at every quiet step.

**Wake actions** run the same pool through the real `soho wait --wake`: arm one or two agents (`--any`), re-arm (a plain wake replaces the caller's live wakes and carries the agents they still watched that remain in the roster), `--add` over a watched agent (the covered path) and over an unwatched one (the product arms it without stopping or carrying anything), a plain arm of an agent only the other caller watches (the product leaves the other wake alone and answers `already-armed` when the wake name is taken by it), report (the host writes the worker's report the way a worker does — the report file under the session state dir's `reports/` tree and the `last-report-` pointer — then waits, bounded, for the wake children its settlement should end), settle (the foreground `soho wait <agent>`), release, and arm under the second orchestrator's terminal identity (`tear-host-terminal-2`). The worker spawn stays the stage-1 fictional terminal; only the wake child's run is real (below).

**Settle actions** run over a two-name pool (`soh823-s0`, `soh823-s1`): spawn; dispatch a minimal task with the real `soho dispatch <agent> <brief> --no-wait` (the task is the one the task-report pointer's current names); report (the host writes the worker's report at that pointer's path — the settlement is matched to the task by the report path soho records, never by the agent name alone); settle (the bounded foreground `soho wait <agent>`, before or after the report); accept (`soho accept <agent>`); and release in the plain, `--close` and `--force` forms. The observe reports the roster and every pool worker's facts — the pointer's current report and whether it is on disk, the `settled-at` and `report-settled` wait markers, the accepted record, and the settlement claim — and the check asserts, both directions, at every quiet step: `wait-has-report` (a settle answered done exactly with a complete report on disk before it ran, and the done line names its own task's report — `WaitHasReport`), `no-stale-settlement` (the claim is the model's record; the settled-at a dispatch cleared is gone; the report-settled identity names one of the agent's own task reports and settles the current report only for a task the model settled — `NoStaleSettlement`), `accept-record` (the accept's exit matches the report on disk, a refusal leaves the record as it was, and an accepted record names the done line's report), `soh434-force-warning` (the force over an open task prints the warning naming the agent exactly once; no open task, or no `--force`, never prints it) and the roster invariants (`spawned-present`, `released-absent`, `no-duplicates`). A released (or accepted) worker's generation ends: every task of the name retires, so a later spawn of the name starts clean.

The wake observe reports the roster and the session state dir's wake records (one record per file under `wakes/`, its agents one per line, its owner the `wake-owners/` sidecar). The check asserts, both directions, at every quiet step: `spawned-present`/`released-absent`/`no-duplicates` (roster), `wake-records-match` (the observed records are exactly the wakes the model armed, with the agents each watches), `one-live-wake-per-agent` and `no-orphan-wake-child` (at most one live wake child of one caller watches any agent; every live child has its record), `replaced-accurate` and `carried-accurate` (every arm named exactly the wakes it replaced and the agents it carried, judged against the model state held before the arm; the carry is compared in record order — the wakes' directory order, live stops first and the caller's fired records after, the order the product records them in), `no-arm-when-complete` (an agent whose report pointer was in place at an arm is never armed by it), `child-ends-when-settled` (a wake whose watched agents are settled holds a finished record with its exit note; a finished child always ended on a report some watched agent carried) and `settle-completes`.

## The fake surfaces

The fake `hc` answers only the argv soho actually sends — each exactly as the client emits it, with the client's `--json` in the options region (`connect --json`, `get <addr> --json`, `read <addr> --lines N --json`, `ls --label soho.session=<id> --json` or `ls --json`, `kill <addr> --json`, `rm <addr> --json`) — logging every launch as one JSON line in the trial's `fakehc.log`:

- `connect --json` — the JSON-RPC channel: `hello` answers generation 1; `terminal.run` answers with the requested name as the address. The worker spawn (`outlive_parent` true — the spawn request's zero value) keeps the stage-1 fictional record: no terminal is started. A run that ends with the caller and notifies it — the wake child's wire shape (`outlive_parent` false, `no_notify` false, `SOHO_STATE_DIR` in the env) — really starts: the fake records the terminal and a detached supervisor of its own starts the program, captures its output in `terminals/<name>.out`, replaces the record's pid with the child's own, and when the program ends writes the exit code and the exit note (the stand-in for the core's note typed into the caller's terminal — the fake cannot type into a terminal) before marking the record finished. A name the fake core still reports live answers hc's `name_taken` error (`data.kind`), which the client maps to its conflict failure — the `already-armed` answer. A wake-shaped run without a core directory fails loudly.
- `get <addr> --json` — the recorded terminal when the fake core holds one (a started wake child, live or finished), and otherwise the stage-1 fictional record: one live, reported terminal with the `soho.session` label and a legacy `pi` argv (the record that resolves the session, decides startup readiness and passes release's Pi-launch verification). Its status state follows the dispatched task: `working` while the state dir's task-report pointer (`SOHO_STATE_DIR`, the fake's own session directory) names a current report that is not on disk yet, `idle` otherwise — the state release's observed guard and wait's pending path read.
- `read <addr> --lines N --json` — the fake worker's screen with the pi ready footer (a bullet line naming the model), the screen SOH-779's readiness proof waits for; `N` is a canonical decimal (no leading zero except `0`, no sign), and a non-canonical count is an unplanned argv.
- `ls --label soho.session=<id> --json` / `ls --json` — the recorded terminals (the label form keeps the session's); with no core directory both answer the empty list, as the stage-1 fake did.
- `kill <addr> --json` — the finished record, exit 0; a live recorded terminal's program is signalled and the answer waits for its supervisor to finish — the record marked finished, the exit note written and the supervisor's process itself gone — so the call never returns while the program may still run, as the real hc does. `rm <addr> --json` — the record removed, exit 0, and only once its supervisor finished and its process exited (the record marked finished, the note down, the supervisor's hold on its identity released), so the record never leaves out from under a live supervisor; a target with no record answers exit 3 (no record left), which is how Close reports a removed terminal.
- `supervise <coreDir> <name>` — internal: started by the fake itself (never by soho) to run one wake-shaped program to its end.
- `send --help` / `schema --json` — the guarded send's two capability probes: the help whose `--if` line names the possible values, and the OpenRPC document whose `terminal.send` if enum the client resolves (the client proves a guard only when both sides carry it).
- `send --if <guard> --json -- <addr> <text>` and `send --json -- <addr> <text>` — the prompt delivery: the answer is the SendResult record `{"turn":N,"started":true}`, N counted up per address under the core directory (`turns/<addr>`), so dispatch's arrival proof sees the turn rise.

Any other argv — an unknown flag on a planned command or a non-canonical `--lines` count (`05`, `000`, `-1`) included — exits 65 with a stderr error naming the exact argv, so an unplanned call fails loudly instead of being silently stood in for. The fake `pi` assistant is an `exit 0` shell script: spawn looks the kind's executable up on PATH and the fake core never runs it.

The persistent core state lives in `FAKECORE_DIR` under the trial directory (`terminals/`, `notes/`, `launches/`); the host reads it back for the child invariants and ends every live wake child at `close` by the record's own pid (a finished record's pid is never signalled). The supervisor of a started child holds its terminal's lock (`terminals/<name>.sup.lock`, a flock the kernel frees when the process exits on Unix; the sidecar pid's exit code on Windows) for its whole life, and `kill` and `rm` answer only once that hold is released — the record's markers answer while the supervisor may still be finishing, so the identity, not the record, gates the removal.

## Processes

The host runs `soho` to completion under a 120 s bounded context and holds every process it starts by identity — the held `exec.Cmd`, never a bare PID. At `close` it signals only the processes it still holds unreaped: a reaped process is never signalled, because its PID may belong to another process by now. The fake `pi` is started by soho's spawn lookup and dies with it; the wake children and their supervisors belong to the fake core and end at `close` as above (and every armed child carries a timeout far beyond any trial, so even an abandoned one is bounded).

## Limits

The roster test covers the roster lifecycle; the wake test covers arm/re-arm/`--add`/`already-complete`/child-end on one host with two callers; the settle test covers the dispatch→report→settle→accept→release chain on one host, with the SOH-434 warning and the observed close guard. The worker spawn stays fictional (only the wake child's run is real), the fired-record carry of SOH-814 rides only through what the model's own choices produce, and the model's node count stays one (the two-orchestrator system test is its own stage).