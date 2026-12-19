import { expect } from 'e2e';
import type { Screen } from 'e2e';
import { test } from '@e2e-dev/desktop';
import { execFileSync } from 'node:child_process';
import { accessSync, constants } from 'node:fs';
import { join } from 'node:path';

// Stage 3: the agent drives the copy's window, which draws its own controls
// and lists none of them in the accessibility tree (stage 2: one node, the
// window), so the act reads screenshots and taps by point. The smallest panel
// action that creates a core terminal is the window's own + control opening a
// plain terminal: the soho-team panel itself only peeks at a terminal a worker
// already owns (plugin/herdr-app/soho-team/main.js:813-818) and its Reopen
// spawns an assistant worker (main.js:877-886), which is not the action this
// test asks for. What the act creates is proved through the core, not through
// the window: `hc ls --json` lists the copy's core terminals, and the same
// emptied environment closes them again. run.sh runs the engine with HOME on
// the per-checkout link to the fake home, so process.env.HOME is that home and
// `herdr-app` and `hc` - the account's own binaries, on the suite PATH next to
// each other - talk to the copy and nothing else.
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
const HC = onPath('hc');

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

// The brief's containment for every call against the copy: an emptied
// environment with the fake home, so neither binary can reach the person's
// window, configuration or core.
const herdr = (args: string[]): string =>
  execFileSync(HERDR_APP, args, {
    env: { HOME: process.env.HOME, PATH: '/usr/bin:/bin:/usr/sbin:/sbin' },
    encoding: 'utf8',
    timeout: 10_000,
  });

const hc = (args: string[]): string =>
  execFileSync(HC, args, {
    env: { HOME: process.env.HOME, PATH: '/usr/bin:/bin' },
    encoding: 'utf8',
    timeout: 10_000,
  });

type Status = { overlays: string[]; errors: string[] };

const status = (): Status => JSON.parse(herdr(['status'])) as Status;

type Terminal = { address: string; agent: string | null; state: string };
type ListResult = { hidden_finished: number; terminals: Terminal[] };

const ls = (all: boolean): Terminal[] =>
  (JSON.parse(hc(all ? ['ls', '--all', '--json'] : ['ls', '--json'])) as ListResult).terminals;

// Shells a plain terminal runs; an assistant CLI in argv would mean the act
// started a worker instead of a terminal, which this test must not accept.
const SHELLS = ['zsh', 'bash', 'sh', 'dash', 'fish', 'nu', 'tcsh'];

// Waits for a state the app or the core reports, never for a fixed time: the
// deadline is longer than the window needs to answer, and the loop ends on the
// state. A failing call is kept so the timeout names why the state never
// arrived.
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

test('the agent opens a plain terminal in the copy from the window controls', async ({
  app,
  desktop,
  agent,
  screen,
}) => {
  // The skip lands before anything opens: without the key the run says why in
  // one line instead of launching the copy and failing at the provider.
  test.skip(
    !process.env.AI_EVEO_API_KEY,
    'AI_EVEO_API_KEY is not set; the agent step needs the model key',
  );

  await app.open();

  // This test belongs to the target with physical input: without it the
  // act's point taps do not exist (desktop.mdx:220), so a plain run that also
  // selects the plain target skips here instead of failing at the first tap.
  test.skip(
    !(await hasPhysicalInput(screen)),
    'this run is on the herdr target; this test runs on herdr-agent, with physical input',
  );

  const windows = await desktop.windows();
  expect(windows.length).toBeGreaterThan(0);

  await waitFor('the app to answer status', () => {
    status();
    return true;
  });
  expect(status().overlays).not.toContain('frame-welcome');

  // Stage 2's way: the same command the palette and the key bindings run.
  const opened = JSON.parse(herdr(['do', 'mod.open', '--name', 'soho-team'])) as { ok: boolean };
  expect(opened.ok).toBe(true);
  await waitFor('the status to list the panel', () => status().overlays.includes('soho-team'));

  const before = new Set(ls(false).map((t) => t.address));

  // Every terminal the act leaves open is closed through the fake home in a
  // `finally`, so a failing act, a failing core assertion or anything after
  // it cannot leave the copy's core running one: the loop reads the snapshot
  // difference, not what the happy path happened to collect.
  try {
    await agent.act(
      'The Herdr window draws its own controls and the accessibility tree lists only ' +
        'the window, so work from screenshots. Take a screenshot. Press cmd+N exactly ' +
        'once - the hint the empty window shows says it creates a space - then take ' +
        'another screenshot; a new ' +
        'space with a terminal tab showing a shell prompt means the action worked. If the ' +
        'new space carries no terminal, press cmd+t exactly once and screenshot again. ' +
        'End with verdict passed, naming the key you pressed, only while a terminal tab ' +
        'with a shell prompt is on screen; verdict failed otherwise. The soho-team panel ' +
        'may close or change while you work; judge only on that terminal tab. Never ' +
        'choose, start or reopen an agent or an assistant.',
    );

    // The obligation is a core terminal the core lists, and no assistant behind
    // it: the new address appears in the copy's core, its program is a shell,
    // and nothing the act should not touch changed.
    let fresh: Terminal[] = [];
    await waitFor('the core to list a new terminal', () => {
      fresh = ls(false).filter((t) => !before.has(t.address));
      return fresh.length > 0;
    });
    expect(fresh.length).toBeGreaterThan(0);
    for (const t of fresh) expect(SHELLS).toContain(t.agent);
    expect(ls(false).map((t) => t.address)).toContain(fresh[0].address);
  } finally {
    for (const t of ls(false).filter((x) => !before.has(x.address))) {
      hc(['kill', t.address]);
      await waitFor('the terminal to finish', () => !ls(false).some((x) => x.address === t.address));
      hc(['rm', t.address]);
      await waitFor('the terminal to be gone', () => !ls(true).some((x) => x.address === t.address));
    }
  }
});