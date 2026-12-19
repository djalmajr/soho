import type { E2EConfig } from 'e2e';
import { desktop } from '@e2e-dev/desktop';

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
export default {
  targets: [
    {
      name: 'herdr',
      engine: desktop(),
      app: { appPath: '../.tmp/e2e/app/HerdrE2E.app', bundleId: 'dev.herdr.app.e2e' },
    },
  ],
} satisfies E2EConfig;
