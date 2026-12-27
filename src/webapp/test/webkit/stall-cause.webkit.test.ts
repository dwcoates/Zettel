/**
 * A STALL SAYS WHAT CAUSED IT, IN WEBKIT.
 *
 * jsdom renders nothing and starts no worker, so two facts are held here in
 * the engine the Emacs web view runs (stall-cause-page.ts): that the time the
 * render probe charges holds the engine's own style and layout, and that a
 * blocked main thread ends in a `page.stall` record naming the work.
 */
import type { Browser } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import type { Rendered, StallRecord } from "./stall-cause-page";
import { openBrowser } from "./browser";
import { bootPage, pageAssets } from "./boot-page";

/** Enough rows that WebKit takes over a hundred milliseconds to lay them out. */
const ROWS = 15_000;
/**
 * Longer than the probe's 250ms beat plus its 100ms threshold, so every block
 * holds a beat back long enough to be a stall.
 */
const BLOCK_MS = 400;
/** WebKit's clock steps by a millisecond, so two readings differ by up to one each. */
const CLOCK_STEP_MS = 2;

describe("what a stall's record names in WebKit", () => {
  let browser: Browser;
  let errors: string[];
  let frame: Rendered;
  let stream: Rendered;
  let stall: StallRecord;

  beforeAll(async () => {
    const assets = await pageAssets(new URL("./stall-cause-page.ts", import.meta.url));
    browser = await openBrowser();
    const booted = await bootPage(browser, { ...assets, global: "stallCause", viewport: { width: 800, height: 800 } });
    errors = booted.errors;
    frame = await booted.page.evaluate((rows) => window.stallCause.layOut(rows), ROWS);
    stream = await booted.page.evaluate((rows) => window.stallCause.layOutFromAStream(rows), ROWS);
    stall = await booted.page.evaluate((ms) => window.stallCause.block(ms), BLOCK_MS);
  });

  afterAll(async () => {
    await browser.close();
  });

  // THE LAYOUT IS WEIGHED AGAINST WHAT IT IS NOT, never against a wall time: a
  // host that preempts the page adds a little to any stretch, and laying the
  // rows out outweighs that many times over.
  it.each([
    ["a frame", () => frame],
    ["a stream", () => stream],
  ])("charges the layout of what %s changed to rendering, before anything else", (_from, rendered) => {
    expect(rendered().longest).toBe("rendering:update");
  });

  it.each([
    ["a frame", () => frame],
    ["a stream", () => stream],
  ])("goes on charging until the layout of what %s changed is done", (_from, rendered) => {
    const { renderingMs, unattributedMs, owedMs } = rendered();
    expect(renderingMs).toBeGreaterThan(unattributedMs + owedMs);
  });

  it("names the stream whose frame held the page as the longest piece", () => {
    expect(stall.longest?.cause).toBe("stream:WatchTest");
  });

  it("charges no millisecond of the blocked window twice", () => {
    const causes = stall.causes.reduce((ms, cause) => ms + cause.ms, 0);
    expect(causes).toBeLessThanOrEqual(stall.blocked_ms + CLOCK_STEP_MS);
  });

  it("says the page had started", () => {
    expect(stall.starting).toBe(false);
  });

  it("throws nothing", () => {
    expect(errors).toEqual([]);
  });
});
