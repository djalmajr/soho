import { expect } from 'e2e';
import type { Screen } from 'e2e';
import { test } from '@e2e-dev/desktop';
import { execFileSync } from 'node:child_process';
import { accessSync, constants } from 'node:fs';
import { join } from 'node:path';

// The soho-team mod opens as an overlay of the window, not as a terminal, and
// the window's accessibility tree carries no control for it (the engine reads
// one node, the window): the channel that sees the open panel is the app's own
// read-only status, which lists the overlays it shows. run.sh runs the engine
// with HOME on the per-checkout link to the fake home, so process.env.HOME is
// that home, and `herdr-app` - the account's own binary, on the suite PATH
// next to the hc run.sh puts there - talks to the copy's window and nothing
// else. The emptied environment of every call is the containment run.sh's own
// cleanup uses; the command itself is resolved from the suite's PATH first,
// because the child's stripped PATH is what a spawn resolves against.
const onPath = (name: string): string => {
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
};

const HERDR_APP = onPath('herdr-app');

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

const herdr = (args: string[]): string =>
  execFileSync(HERDR_APP, args, {
    env: { HOME: process.env.HOME, PATH: '/usr/bin:/bin:/usr/sbin:/sbin' },
    encoding: 'utf8',
    timeout: 10_000,
  });

type Status = { overlays: string[]; errors: string[] };

const status = (): Status => JSON.parse(herdr(['status'])) as Status;

// Waits for a state the app reports, never for a fixed time: the deadline is
// longer than the window needs to answer, and the loop ends on the state. A
// failing call is kept so the timeout names why the state never arrived.
async function waitFor(label: string, until: () => boolean, deadlineMs = 30_000) {
  const deadline = Date.now() + deadlineMs;
  let last = 'no answer yet';
  for (;;) {
    try {
      if (until()) return;
    } catch (e) {
      last = (e as Error).message;
    }
    if (Date.now() >= deadline) throw new Error(`timed out waiting for ${label}: ${last}`);
    await new Promise((resolve) => setTimeout(resolve, 250));
  }
}

test('opens the soho-team panel in the copy and the app reports it', async ({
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

  const windows = await desktop.windows();
  expect(windows.length).toBeGreaterThan(0);
  const main = await desktop.window({ title: /herdr/i });
  expect(await main.title()).toMatch(/herdr/i);

  // The copy starts past the welcome sheet: prepare pre-seeds frame.welcomed
  // in the fake home's shared state, and an unseeded home opens the sheet by
  // itself, which would sit over the panel this test opens.
  await waitFor('the app to answer status', () => {
    status();
    return true;
  });
  expect(status().overlays).not.toContain('frame-welcome');

  // The same command the palette and the key bindings run: mod.open toggles
  // the mod as the overlay its mod.json describes.
  const opened = JSON.parse(herdr(['do', 'mod.open', '--name', 'soho-team'])) as { ok: boolean };
  expect(opened.ok).toBe(true);

  await waitFor('the status to list the panel', () => status().overlays.includes('soho-team'));

  const final = status();
  expect(final.overlays).toContain('soho-team');
  expect(final.errors).toEqual([]);
});