import { expect } from 'e2e';
import { test } from '@e2e-dev/desktop';
import { herdrAppPinned } from '../e2e.config';

// The soho-team mod opens as an overlay of the window, not as a terminal, and
// the window's accessibility tree carries no control for it (the engine reads
// one node, the window): the channel that sees the open panel is the app's own
// read-only status, which lists the overlays it shows. run.sh runs the engine
// with HOME on the per-checkout link to the fake home, so process.env.HOME is
// that home. Every herdr-app call goes through `herdrAppPinned` in the config, which
// pins the call to the copy's socket (HERDR_APP_HOME on that home) and refuses
// it unless the socket exists and the pid behind it runs the copy's
// executable: herdr-app once answered from another running window while the
// copy was still starting (stage-5 incident I1), so no call may fall back.

type Status = { overlays: string[]; errors: string[] };

const status = (): Status => JSON.parse(herdrAppPinned(['status'])) as Status;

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

test('opens the soho-team panel in the copy and the app reports it', async ({ app, desktop }) => {
  // The target comes from SOHO_E2E_TARGET (e2e/e2e.config.ts): this test runs
  // on the plain target and skips before opening anything on the agent one.
  test.skip(
    process.env.SOHO_E2E_TARGET === 'agent',
    'SOHO_E2E_TARGET is "agent"; this test runs on the herdr target',
  );

  await app.open();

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
  const opened = JSON.parse(herdrAppPinned(['do', 'mod.open', '--name', 'soho-team'])) as { ok: boolean };
  expect(opened.ok).toBe(true);

  await waitFor('the status to list the panel', () => status().overlays.includes('soho-team'));

  const final = status();
  expect(final.overlays).toContain('soho-team');
  expect(final.errors).toEqual([]);
});