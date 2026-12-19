import { expect } from 'e2e';
import { test } from '@e2e-dev/desktop';

// The engine launches its own copy of the app and quits that copy at the end of
// the test (e2e/node_modules/e2e/docs/reference/desktop.mdx:165-174), so this
// test must run with `HOME` pointed at an isolated directory: `npm run test:e2e`
// does that. No agent step, no soho state.
test('opens the Herdr window and reads it through accessibility', async ({ app, desktop }) => {
  // The target comes from SOHO_E2E_TARGET (e2e/e2e.config.ts): this test runs
  // on the plain target and skips before opening anything on the agent one.
  test.skip(
    process.env.SOHO_E2E_TARGET === 'agent',
    'SOHO_E2E_TARGET is "agent"; this test runs on the herdr target',
  );

  await app.open();

  expect(desktop.platform).toBe('macos');

  const windows = await desktop.windows();
  expect(windows.length).toBeGreaterThan(0);

  const main = await desktop.window({ title: /herdr/i });
  expect(await main.title()).toMatch(/herdr/i);
});
