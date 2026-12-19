import { expect } from 'e2e';
import type { Screen } from 'e2e';
import { test } from '@e2e-dev/desktop';

// A plain `npx e2e run` selects every configured target for every test
// (e2e/node_modules/e2e/dist/collect/select.js:201-225), and nothing in a test
// names the target it runs on, so the test asks the engine itself: a hover
// exists only with physical input (e2e/node_modules/e2e/docs/reference/
// desktop.mdx:219-220) and moves the pointer without clicking, harmless on
// either target. `true` means the running target has physical input.
const hasPhysicalInput = async (screen: Screen): Promise<boolean> => {
  try {
    await screen.getByRole('window').hover();
    return true;
  } catch (e) {
    // The hover verb exists only with physical input
    // (e2e/node_modules/e2e/docs/reference/desktop.mdx:219-220): the plain
    // target refuses the verb itself before anything moves
    // (UNSUPPORTED_CAPABILITY,
    // e2e/node_modules/@e2e-dev/core/dist/locator/engine.js:133), the
    // physical one declares it and then refuses it on the window node (the
    // engine error reaches the test as ACTION_FAILED, from
    // e2e/node_modules/@e2e-dev/desktop/dist/surface.js:882-883), so the
    // probe moves the pointer on neither target. Any other failure is
    // rethrown: a broken probe must not hide behind a skip.
    const code = (e as { code?: string }).code;
    if (code === 'ACTION_FAILED') return true;
    if (code === 'UNSUPPORTED_CAPABILITY') return false;
    throw e;
  }
};

// The engine launches its own copy of the app and quits that copy at the end of
// the test (e2e/node_modules/e2e/docs/reference/desktop.mdx:165-174), so this
// test must run with `HOME` pointed at an isolated directory: `npm run test:e2e`
// does that. No agent step, no soho state.
test('opens the Herdr window and reads it through accessibility', async ({
  app,
  desktop,
  screen,
}) => {
  await app.open();

  // This test belongs to the target without physical input; a plain run also
  // selects the agent target, and this one skips there instead of moving the
  // real pointer for nothing.
  test.skip(
    await hasPhysicalInput(screen),
    'this run is on the herdr-agent target; this test runs on herdr, without physical input',
  );

  expect(desktop.platform).toBe('macos');

  const windows = await desktop.windows();
  expect(windows.length).toBeGreaterThan(0);

  const main = await desktop.window({ title: /herdr/i });
  expect(await main.title()).toMatch(/herdr/i);
});
