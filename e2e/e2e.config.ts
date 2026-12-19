import type { E2EConfig } from 'e2e';
import { desktop } from '@e2e-dev/desktop';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';

// The agent model for `agent.act`: Qwen4 on ai-eveo, an OpenAI-compatible
// endpoint (settled 19/12). The key comes only from AI_EVEO_API_KEY in the
// environment of the run, never from the repository and never into the
// launched app, which gets a minimal environment without it. ai-01 serves the
// same id as an alias of another model, so it is never used here.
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
// physicalInput: the window draws its own controls (the soho-team panel and
// the top bar carry no accessibility node), so the agent drives them from
// screenshots with coordinate taps, and the desktop engine answers point taps
// only with physical input (docs/reference/desktop.mdx:219-220). It brings the
// copy to the front and moves the real pointer while a test runs.
export default {
  targets: [
    {
      name: 'herdr',
      engine: desktop({ physicalInput: true }),
      app: { appPath: '../.tmp/e2e/app/HerdrE2E.app', bundleId: 'dev.herdr.app.e2e' },
    },
  ],
  agents: {
    default: { model: eveo.chatModel('qwen4-35b-a3b') },
  },
} satisfies E2EConfig;