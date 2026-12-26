/**
 * A PAGE THE WEBHOST IS NOT SHOWING RUNS NO ANIMATIONS, AND RESUMES EACH WHERE
 * IT WOULD HAVE BEEN, IN WEBKIT.
 *
 * `src/host/unshown-animations.ts` pauses every animation under a root flag
 * the real stylesheet keys on, and on show moves each one on by the time it
 * was frozen. jsdom runs no animations, and the order the show takes is the
 * engine's own behavior (a finished one-shot rewinds when its play state
 * changes), so this runs the real module over the real stylesheet in headless
 * WebKit, the engine the Emacs web view runs.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { openBrowser } from "./browser";
import { bundlePage } from "./bundle";
import { pageStylesheet } from "./stylesheets";

/** How far a resumed time may sit from the one expected: a frame and a little. */
const SLACK_MS = 40;

/** How far a busy page's frame comes late here: three times the slack, so a date taken off the frame shows. */
const LATE_MS = 120;

/** Test-only keyframes: a loop, and a one-shot that ends 300ms after it is made. */
const KEYFRAMES = `
@keyframes test-loop { from { opacity: 0 } to { opacity: 1 } }
@keyframes test-once { from { opacity: 0 } to { opacity: 1 } }
.test-loop { animation: test-loop 1000ms linear infinite; }
.test-once { opacity: 0; animation: test-once 200ms linear 100ms forwards; }
.test-pseudo-loop::after { content: "x"; animation: test-loop 1000ms linear infinite; }`;

/**
 * One animation's state, read in the page. Its position is its current time
 * less its delay: the pause moves an animation on by its delay, never by its
 * current time.
 */
interface Read {
  playState: string;
  position: number;
}

/**
 * Start a fresh page under the real pause, shown; the presence rides on
 * `window.presence`. SKIP says when a hidden page's body is skipped: "at once"
 * is a page that keeps no layers, "later" one that does, whose wait outlasts
 * every scenario.
 */
async function freshPage(page: Page, css: string, script: string, skip: "at once" | "later" = "at once"): Promise<void> {
  await page.setContent(`<!doctype html><html><head></head><body></body></html>`);
  await page.addStyleTag({ content: css });
  await page.addScriptTag({ content: script });
  await page.evaluate((skip) => {
    type Api = {
      createPresence: (doc: Document, embedded: boolean) => { setShown(shown: boolean): void };
      createKeptLayers: () => { set(kept: boolean): void };
      liveUnshownAnimationsEnv: (doc: Document, presence: unknown, layers: unknown) => unknown;
      pauseAnimationsWhileUnshown: (env: unknown) => () => void;
    };
    const api = (window as unknown as { UnshownAnimations: Api }).UnshownAnimations;
    const presence = api.createPresence(document, true);
    presence.setShown(true);
    const layers = api.createKeptLayers();
    layers.set(skip === "later");
    api.pauseAnimationsWhileUnshown(api.liveUnshownAnimationsEnv(document, presence, layers));
    (window as unknown as { presence: unknown }).presence = presence;
  }, skip);
}

/** Add an element of CLS (with STYLE) to the page; answers its id. */
async function add(page: Page, cls: string, style = ""): Promise<string> {
  return page.evaluate(
    ({ cls, style }) => {
      const el = document.createElement("div");
      el.id = `el-${document.body.children.length}`;
      el.className = cls;
      if (style !== "") el.setAttribute("style", style);
      document.body.append(el);
      return el.id;
    },
    { cls, style },
  );
}

/**
 * Show or hide the page, as the webhost would, holding its next frame off by
 * LATE_MS of work. Both the pause and the resume land at that frame, so this
 * answers once it has rendered.
 */
async function setShown(page: Page, shown: boolean, lateMs = 0): Promise<void> {
  await page.evaluate(
    async ({ shown, lateMs }) => {
      (window as unknown as { presence: { setShown(shown: boolean): void } }).presence.setShown(shown);
      const rendered = new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
      const from = performance.now();
      while (performance.now() - from < lateMs);
      await rendered;
    },
    { shown, lateMs },
  );
}

/** Hide the page and show it again inside one frame, which LATE_MS of work holds off. */
async function blink(page: Page, lateMs: number): Promise<void> {
  await page.evaluate(async (late) => {
    const { presence } = window as unknown as { presence: { setShown(shown: boolean): void } };
    const rendered = new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
    presence.setShown(false);
    const from = performance.now();
    while (performance.now() - from < late);
    presence.setShown(true);
    await rendered;
  }, lateMs);
}

/**
 * The animation of element ID, its computed opacity, and the timeline's time
 * now, once the animation has no pending play or pause. A pause the hide asks
 * for lands at the next frame, and until it does the animation's time still
 * runs: a read taken inside that window saw a time the held animation then
 * moved past, by however late a loaded machine drew that frame. An animation
 * made once the body's rendering is skipped stays pending until the show, at
 * time 0, so there is nothing to wait for.
 */
async function read(page: Page, id: string): Promise<Read & { now: number; opacity: string }> {
  return page.evaluate(async (elId) => {
    const el = document.getElementById(elId)!;
    const animation = el.getAnimations({ subtree: true })[0];
    if (!document.documentElement.hasAttribute("data-page-skipped")) await animation.ready;
    return {
      playState: animation.playState,
      position: Number(animation.currentTime) - Number(animation.effect!.getTiming().delay),
      now: Number(document.timeline.currentTime),
      opacity: getComputedStyle(el).opacity,
    };
  }, id);
}

/** Let MS of the page's own time pass. The assertions measure against its timeline, so a late wake costs nothing. */
async function wait(page: Page, ms: number): Promise<void> {
  await page.evaluate((t) => new Promise((resolve) => setTimeout(resolve, t)), ms);
}

/** A loop shown again: where it is, and where it would have been had it never been paused. */
interface Resumed {
  after: Read & { now: number };
  expected: number;
}

/** A loop on a fresh page, hidden by HIDE for a while and shown again by SHOW. */
async function resumedLoop(
  page: Page,
  css: string,
  script: string,
  hide: (page: Page) => Promise<void>,
  show: (page: Page) => Promise<void>,
): Promise<Resumed> {
  await freshPage(page, css, script);
  const id = await add(page, "test-loop");
  await wait(page, 50);
  const before = await read(page, id);
  await hide(page);
  await wait(page, 400);
  await show(page);
  const after = await read(page, id);
  return { after, expected: before.position + (after.now - before.now) };
}

/** Whether A is within SLACK_MS of B. */
const near = (a: number, b: number): boolean => Math.abs(a - b) <= SLACK_MS;

describe("pausing a page the webhost does not show, in WebKit", () => {
  let browser: Browser;
  // EVERY SCENARIO RUNS IN THE beforeAll, AND THE TESTS ONLY READ ITS RESULT,
  // as every webkit suite does (vitest.webkit.config.ts).
  let held: { first: Read; second: Read };
  let inline: Read;
  let runningResumed: Resumed;
  let late: Record<"latePause" | "lateResume" | "blinked", Resumed>;
  let madeResumed: Resumed;
  let oneShot: Read & { opacity: string };
  let footerWord: Read;
  let soonResumed: Resumed & { skipped: boolean };
  let soonOneShot: Read & { opacity: string };
  let pseudoResumed: Resumed;

  beforeAll(async () => {
    const css = `${await pageStylesheet()}\n${KEYFRAMES}`;
    const script = await bundlePage(new URL("./unshown-animations-page.ts", import.meta.url), "UnshownAnimations");
    browser = await openBrowser();
    const page = await browser.newPage({ viewport: { width: 400, height: 400 } });

    // A running loop, held across a hidden spell.
    await freshPage(page, css, script);
    let id = await add(page, "test-loop");
    await wait(page, 50);
    await setShown(page, false);
    const first = await read(page, id);
    await wait(page, 200);
    held = { first, second: await read(page, id) };

    // A loop drawn with an inline animation shorthand.
    await freshPage(page, css, script);
    id = await add(page, "", "animation: test-loop 1000ms linear infinite");
    await setShown(page, false);
    inline = await read(page, id);

    // A loop running at the hide, shown again.
    runningResumed = await resumedLoop(page, css, script, (p) => setShown(p, false), (p) => setShown(p, true));

    // The same, with the frame the pause lands at late, then the resume's.
    const latePause = await resumedLoop(page, css, script, (p) => setShown(p, false, LATE_MS), (p) => setShown(p, true));
    const lateResume = await resumedLoop(page, css, script, (p) => setShown(p, false), (p) => setShown(p, true, LATE_MS));
    const blinked = await resumedLoop(page, css, script, (p) => blink(p, LATE_MS), async () => undefined);
    late = { latePause, lateResume, blinked };

    // The same, on a page shown again before its body was skipped.
    await freshPage(page, css, script, "later");
    id = await add(page, "test-loop");
    await wait(page, 50);
    const soonBefore = await read(page, id);
    await setShown(page, false);
    await wait(page, 400);
    const skipped = await page.evaluate(() => document.documentElement.hasAttribute("data-page-skipped"));
    await setShown(page, true);
    const soonAfter = await read(page, id);
    soonResumed = { after: soonAfter, expected: soonBefore.position + (soonAfter.now - soonBefore.now), skipped };

    // A one-shot made on such a page, ended while hidden.
    await freshPage(page, css, script, "later");
    await setShown(page, false);
    id = await add(page, "test-once");
    await wait(page, 500);
    await setShown(page, true);
    soonOneShot = await read(page, id);

    // A loop made while hidden, shown again.
    await freshPage(page, css, script);
    await setShown(page, false);
    await wait(page, 100);
    id = await add(page, "test-loop");
    const made = await read(page, id);
    await wait(page, 400);
    await setShown(page, true);
    const after = await read(page, id);
    madeResumed = { after, expected: after.now - made.now };

    // A one-shot made while hidden that would have ended, shown again.
    await freshPage(page, css, script);
    await setShown(page, false);
    id = await add(page, "test-once");
    await wait(page, 500);
    await setShown(page, true);
    oneShot = await read(page, id);

    // A loop on a pseudo-element running at the hide, shown again.
    await freshPage(page, css, script);
    id = await add(page, "test-pseudo-loop");
    await wait(page, 50);
    const pseudoBefore = await read(page, id);
    await setShown(page, false);
    await wait(page, 400);
    await setShown(page, true);
    const pseudoAfter = await read(page, id);
    pseudoResumed = { after: pseudoAfter, expected: pseudoBefore.position + (pseudoAfter.now - pseudoBefore.now) };

    // The footer's breathing word, under the real stylesheet's rule.
    await freshPage(page, css, script);
    id = await add(page, "pfooter-wave-letter");
    await setShown(page, false);
    footerWord = await read(page, id);
  });

  afterAll(async () => {
    await browser.close();
  });

  it("holds a running loop still while the page is not shown", () => {
    expect([held.first.playState, held.second.position]).toEqual(["paused", held.first.position]);
  });

  it("holds a loop drawn with an inline animation shorthand still too", () => {
    expect(inline.playState).toBe("paused");
  });

  it("resumes a loop running at the hide where it would have been", () => {
    const { after, expected } = runningResumed;
    expect([after.playState, near(after.position, expected)]).toEqual(["running", true]);
  });

  it.each([
    ["the frame its pause landed at was late", "latePause"],
    ["the frame its resume landed at was late", "lateResume"],
    ["the page was hidden and shown inside one frame", "blinked"],
  ] as const)("resumes a loop where it would have been though %s", (_, how) => {
    const { after, expected } = late[how];
    expect([after.playState, near(after.position, expected)]).toEqual(["running", true]);
  });

  it("resumes a loop where it would have been on a page whose body was not skipped yet", () => {
    expect(soonResumed.skipped).toBe(false);
    expect([soonResumed.after.playState, near(soonResumed.after.position, soonResumed.expected)]).toEqual(["running", true]);
  });

  it("leaves a one-shot ended, at its last frame, on a page whose body was not skipped yet", () => {
    expect([soonOneShot.playState, soonOneShot.opacity]).toEqual(["finished", "1"]);
  });

  it("resumes a loop made while hidden where it would have been", () => {
    const { after, expected } = madeResumed;
    expect([after.playState, near(after.position, expected)]).toEqual(["running", true]);
  });

  it("leaves a one-shot that would have ended while hidden ended, at its last frame", () => {
    expect([oneShot.playState, oneShot.opacity]).toEqual(["finished", "1"]);
  });

  it("resumes a pseudo-element's loop running at the hide where it would have been", () => {
    const { after, expected } = pseudoResumed;
    expect([after.playState, near(after.position, expected)]).toEqual(["running", true]);
  });

  it("pauses the footer's breathing word by the real stylesheet's rule", () => {
    expect(footerWord.playState).toBe("paused");
  });
});
