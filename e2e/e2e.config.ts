import type { E2EConfig } from 'e2e';
import { desktop } from '@e2e-dev/desktop';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { accessSync, constants, lstatSync, readlinkSync, realpathSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// Owner safety: the copy keeps its state under HOME, so a run whose HOME is
// not this checkout's fake-home link (scripts/run.sh sets it) would reach the
// person's own Herdr state. Refuse before any target starts, and refuse the
// bypasses a realpath comparison cannot see: the link must point at this
// checkout's fake home by identity (lstat, not the resolved target), the name
// must be the one scripts/run.sh:36 derives from this checkout, the fake home
// itself must be a real directory (a link there could lead to the owner's
// home, which every realpath comparison would then accept), and what it
// resolves to must stay inside this checkout.
const repo = realpathSync(dirname(dirname(fileURLToPath(import.meta.url))));
const fakeHome = resolve(repo, '.tmp/e2e/home');
const runHome = process.env.HOME ?? '';
const linkName = `/tmp/soho-e2e-${createHash('sha256').update(repo).digest('hex').slice(0, 8)}`;

function homeGuardProblem(): string {
  let st;
  try {
    st = lstatSync(runHome);
  } catch {
    return `HOME (${runHome || 'unset'}) does not exist, and must be ${linkName}, a link to ${fakeHome}`;
  }
  if (!st.isSymbolicLink()) {
    return `HOME (${runHome}) is not a symbolic link; it must be ${linkName}, a link to ${fakeHome}`;
  }
  const to = readlinkSync(runHome);
  if (to !== fakeHome) {
    return `HOME (${runHome}) links to ${to}, not ${fakeHome}`;
  }
  if (runHome !== linkName) {
    return `HOME (${runHome}) is not the name scripts/run.sh derives from this checkout, ${linkName}`;
  }
  try {
    st = lstatSync(fakeHome);
  } catch {
    return `${fakeHome} does not exist; run scripts/prepare.sh first`;
  }
  if (st.isSymbolicLink() || !st.isDirectory()) {
    return `${fakeHome} must be a real directory, not a link or a file`;
  }
  const real = realpathSync(fakeHome);
  if (real !== repo && !real.startsWith(`${repo}/`)) {
    return `${fakeHome} resolves to ${real}, outside this checkout ${repo}`;
  }
  return '';
}

const homeProblem = homeGuardProblem();
if (homeProblem) {
  throw new Error(
    `e2e: ${homeProblem}; run the suite through scripts/run.sh (npm run test:e2e or test:e2e:agent)`,
  );
}

// The target comes from one environment variable, not from a probe inside a
// test: unset or "plain" selects only `herdr`, "agent" only `herdr-agent`,
// anything else fails at config load. scripts/run.sh passes the variable
// through (it pins HOME, TMPDIR and PATH but never clears the rest of the
// environment, scripts/run.sh:229), and the npm scripts set it for the agent
// run alone.
const targetMode = process.env.SOHO_E2E_TARGET ?? 'plain';
if (targetMode !== 'plain' && targetMode !== 'agent') {
  throw new Error(
    `e2e: SOHO_E2E_TARGET must be unset, "plain" or "agent", got ${JSON.stringify(targetMode)}`,
  );
}

// The agent model for `agent.act` comes from three variables of the run:
// E2E_AGENT_BASE_URL (an OpenAI-compatible base URL), E2E_AGENT_MODEL (the
// model id, which must accept image input because the act reads screenshots)
// and E2E_AGENT_API_KEY (the key). The provider is named `agent`. Nothing
// here is hard-coded: with any of the three unset the config still loads and
// `agents.default` carries the placeholder declared below, so the plain suite
// runs without them and the agent test skips itself before opening anything.
//
// The key comes only from the environment of the run, never from the
// repository and never into the launched app, which gets a minimal
// environment without it. The same value under `secrets` registers it for
// the engine's redaction: a key a custom provider reads is not redacted in
// artifacts unless it is registered or named under `secrets`
// (e2e/node_modules/e2e/docs/reference/security.mdx:290-294). The entry
// exists only while the variable is set: an entry that resolves to undefined
// is INVALID_CONFIG (the resolver wants a non-empty string or a provider),
// and with no key there is nothing to redact.
const agentProvider =
  process.env.E2E_AGENT_BASE_URL && process.env.E2E_AGENT_MODEL && process.env.E2E_AGENT_API_KEY
    ? createOpenAICompatible({
        name: 'agent',
        baseURL: process.env.E2E_AGENT_BASE_URL,
        apiKey: process.env.E2E_AGENT_API_KEY,
      })
    : null;
// The engine requires a model on `agents.default` for every collected test
// that takes the `agent` fixture, even one that skips before its first step
// (MODEL_UNAVAILABLE at load). With the three variables missing the config
// declares a placeholder on the discard port that no step can call, so the
// plain suite still collects the agent test and the test's own skip line runs.
const unsetProvider = createOpenAICompatible({
  name: 'agent-unset',
  baseURL: 'http://127.0.0.1:9/v1',
  apiKey: 'E2E_AGENT_API_KEY-unset',
});

// The window the suite asks: herdr-app picks it by the socket under its app
// home, and while the copy starts a not-yet-answering socket once made it
// answer from another running window (stage-5 incident I1). Every call is
// pinned to the copy's socket through HERDR_APP_HOME and refused unless that
// socket exists and the single pid behind it runs this checkout's copy
// executable, compared by its full path (lsof's txt vnode): a same-named
// executable at another path would pass a name-only check. The helpers run
// with a minimal environment, so no credential of the run shell reaches them.
// The holder is re-checked after the call, so the answer is bound to the
// checked window: status and ls carry no pid, app home or bundle id (observed
// keys: zoom, font_size, ui_font_size, space, tab, focused_pane, layout,
// agent, floats, overlays, errors and spaces, recent), so the holder path is
// the only identity the answer can be bound by.
const COPY_EXECUTABLE = join(repo, '.tmp/e2e/app/HerdrE2E.app/Contents/MacOS/Herdr.real');
const HELPER_PATH = '/usr/bin:/bin:/usr/sbin:/sbin';

function suiteBinary(name: string): string {
  for (const dir of (process.env.PATH ?? '').split(':')) {
    const candidate = join(dir, name);
    try {
      accessSync(candidate, constants.X_OK);
      return candidate;
    } catch {
      // keep looking
    }
  }
  throw new Error(`${name} is not on the PATH of the suite`);
}

// The single process holding the socket and the full path of its executable,
// or a refusal: the socket must exist as a socket, exactly one pid may hold
// it, and that pid's txt vnode must be this checkout's copy executable. The
// path comes from lsof, absolute even when the process was launched through a
// relative one (ps -o comm= is not).
function copyWindowHolder(socket: string): string {
  let kind = 'absent';
  try {
    kind = lstatSync(socket).isSocket() ? 'socket' : 'not a socket';
  } catch {
    // absent stays the refusal
  }
  if (kind !== 'socket') {
    throw new Error(`copy window refused: ${socket} is ${kind}; no other window will be asked`);
  }
  let owners: string[] = [];
  try {
    owners = execFileSync('/usr/sbin/lsof', ['-t', socket], { env: { PATH: HELPER_PATH }, encoding: 'utf8' })
      .trim()
      .split('\n')
      .filter(Boolean);
  } catch {
    // no process holds the socket; the refusal below says so
  }
  if (owners.length !== 1) {
    throw new Error(`copy window refused: ${owners.length} processes hold ${socket}`);
  }
  let txt = false;
  let executable = '';
  try {
    for (const line of execFileSync('/usr/sbin/lsof', ['-p', owners[0], '-F', 'n'], {
      env: { PATH: HELPER_PATH },
      encoding: 'utf8',
    }).split('\n')) {
      if (line.startsWith('ftxt')) txt = true;
      else if (txt && line.startsWith('n')) {
        executable = line.slice(1);
        break;
      }
    }
  } catch {
    // the holder's descriptors vanished; the refusal below says so
  }
  let expected = '';
  let resolved = '';
  try {
    expected = realpathSync(COPY_EXECUTABLE);
  } catch {
    // the copy is not built: nothing can be the copy window
  }
  try {
    resolved = realpathSync(executable);
  } catch {
    // holder path unreadable
  }
  if (!expected || resolved !== expected) {
    throw new Error(
      `copy window refused: ${socket} is held by ${executable || 'nothing readable'}, not ${COPY_EXECUTABLE}`,
    );
  }
  return owners[0];
}

export function herdrAppPinned(args: string[]): string {
  const home = process.env.HOME ?? '';
  const appHome = join(home, '.config/herdr-app');
  const socket = join(appHome, 'herdr-app.sock');
  const holder = copyWindowHolder(socket);
  const answer = execFileSync(suiteBinary('herdr-app'), args, {
    env: { HOME: home, HERDR_APP_HOME: appHome, PATH: HELPER_PATH },
    encoding: 'utf8',
    timeout: 10_000,
  });
  // Bind the answer to the checked window: the same pid must still hold the
  // same path after the call, so a window that took over mid-call fails.
  if (copyWindowHolder(socket) !== holder) {
    throw new Error(`copy window refused: ${socket} changed holder during the call`);
  }
  return answer;
}

// Desktop engine: macOS accessibility tree only, so a Linux or Windows run
// stops with UNSUPPORTED_CAPABILITY before any test starts.
//
// Safety: the engine has no attach mode and drives only a copy it launched
// (e2e/node_modules/e2e/docs/reference/desktop.mdx:163-175, :224). Launching
// `dev.herdr.app` would hand the launch to whatever copy is already running,
// so the suite runs the bundle `npm run test:e2e:prepare` builds under
// `.tmp/e2e/app/` with its own bundle id. `npm run test:e2e` puts HOME in a
// short directory: the app serves its control socket at
// `<HOME>/.config/herdr-app/herdr-app.sock`, and macOS refuses a socket path
// over 103 bytes, which the worktree's path exceeds.
//
// Two targets over the same copy, one per mode above. `herdr` has no physical
// input: the stage 1b/2 tests read the window without moving the real pointer.
// `herdr-agent` enables it because the window draws its controls (the soho-team
// panel and the top bar carry no accessibility node) and the desktop engine
// answers point taps only with physical input
// (e2e/node_modules/e2e/docs/reference/desktop.mdx:219-220); it brings the
// copy to the front and moves the real pointer while its test runs. Only the
// mode's own target exists at load, so a plain run cannot select the other one
// for any test, and each test's own skip line names the variable.
//
// workers: 1 is the documented bound for two desktop targets, because two of
// them running at once would share the pointer and keyboard
// (e2e/node_modules/e2e/docs/reference/desktop.mdx:452-453).
const herdrApp = { appPath: '../.tmp/e2e/app/HerdrE2E.app', bundleId: 'dev.herdr.app.e2e' };
const herdrTarget = { name: 'herdr', engine: desktop(), app: herdrApp };
const herdrAgentTarget = {
  name: 'herdr-agent',
  engine: desktop({ physicalInput: true }),
  app: herdrApp,
};

export default {
  workers: 1,
  targets: targetMode === 'agent' ? [herdrAgentTarget] : [herdrTarget],
  secrets: process.env.E2E_AGENT_API_KEY ? { agentApiKey: process.env.E2E_AGENT_API_KEY } : {},
  agents: {
    default: {
      model: (agentProvider ?? unsetProvider).chatModel(
        process.env.E2E_AGENT_MODEL ?? 'E2E_AGENT_MODEL-unset',
      ),
    },
  },
} satisfies E2EConfig;