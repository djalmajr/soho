import type { E2EConfig } from 'e2e';
import { desktop } from '@e2e-dev/desktop';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import { realpathSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// Owner safety: the copy keeps its state under HOME, so a run whose HOME is
// not this checkout's fake-home link (scripts/run.sh sets it) would reach the
// person's own Herdr state. Refuse before any target starts.
const fakeHome = resolve(dirname(fileURLToPath(import.meta.url)), '../.tmp/e2e/home');
const runHome = process.env.HOME ?? '';
let homeOk = /^\/tmp\/soho-e2e-[0-9a-f]{8}$/.test(runHome);
try {
  homeOk = homeOk && realpathSync(runHome) === realpathSync(fakeHome);
} catch {
  homeOk = false;
}
if (!homeOk) {
  throw new Error(
    `e2e: HOME (${runHome || 'unset'}) is not this checkout's fake-home link; run the suite through scripts/run.sh (npm run test:e2e or test:e2e:agent)`,
  );
}

// The agent model for `agent.act`: Qwen4 on ai-eveo, an OpenAI-compatible
// endpoint (settled 19/12). The key comes only from AI_EVEO_API_KEY in the
// environment of the run, never from the repository and never into the
// launched app, which gets a minimal environment without it. ai-01 serves the
// same id as an alias of another model, so it is never used here.
//
// The same value under `secrets` registers it for the engine's redaction: a
// key a custom provider reads is not redacted in artifacts unless it is
// registered or named under `secrets` (e2e/node_modules/e2e/docs/reference/
// security.mdx:290-294). The entry exists only while the variable is set:
// an entry that resolves to undefined is INVALID_CONFIG (the resolver wants a
// non-empty string or a provider), and with no key there is nothing to
// redact.
const eveo = createOpenAICompatible({
  name: 'ai-eveo',
  baseURL: 'https://lb-vllm-node-01.centralit.com.br/v1',
  apiKey: process.env.AI_EVEO_API_KEY,
});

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
// Two targets over the same copy. `herdr` has no physical input: the stage
// 1b/2 tests read the window without moving the real pointer. `herdr-agent`
// enables it because the window draws its controls (the soho-team panel and
// the top bar carry no accessibility node) and the desktop engine answers
// point taps only with physical input
// (e2e/node_modules/e2e/docs/reference/desktop.mdx:219-220); it brings the
// copy to the front and moves the real pointer while its test runs. The
// agent test is selected for that target alone through the npm script's
// `--target herdr-agent` (e2e/node_modules/e2e/docs/reference/cli.mdx:780,
// "--target <ids>").
//
// workers: 1 is the documented bound for two desktop targets, because two of
// them running at once would share the pointer and keyboard
// (e2e/node_modules/e2e/docs/reference/desktop.mdx:452-453).
export default {
  workers: 1,
  targets: [
    {
      name: 'herdr',
      engine: desktop(),
      app: { appPath: '../.tmp/e2e/app/HerdrE2E.app', bundleId: 'dev.herdr.app.e2e' },
    },
    {
      name: 'herdr-agent',
      engine: desktop({ physicalInput: true }),
      app: { appPath: '../.tmp/e2e/app/HerdrE2E.app', bundleId: 'dev.herdr.app.e2e' },
    },
  ],
  secrets: process.env.AI_EVEO_API_KEY ? { aiEveoApiKey: process.env.AI_EVEO_API_KEY } : {},
  agents: {
    default: { model: eveo.chatModel('qwen4-35b-a3b') },
  },
} satisfies E2EConfig;