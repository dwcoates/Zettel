/**
 * ONCE THE FEED STANDS AT ITS BOTTOM, NOTHING AUTOMATIC SCROLLS IT AWAY, IN
 * WEBKIT (owner rule, 2026-12-26).
 *
 * WebKit clamps a box's position at any layout read inside a redraw that has
 * taken content's height away, and giving the height back does not restore it.
 * On 2026-12-25 that left the view above its bottom thousands of times a day,
 * and a move found after an old click or key then ended the follow. Here the
 * real feed (stays-at-bottom-page.ts) redraws every kind of content at its
 * bottom, after each kind of old input; a reader off the tail holds still; and
 * WebKit's own wheel and page keys still leave.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { bootPage, pageAssets } from "./boot-page";
import { openBrowser } from "./browser";
import type { Redrawn } from "./stays-at-bottom-page";

let browser: Browser;
beforeAll(async () => {
  browser = await openBrowser();
});
afterAll(async () => {
  await browser.close();
});

async function onPage(): Promise<{ page: Page; errors: string[] }> {
  const assets = await pageAssets(new URL("./stays-at-bottom-page.ts", import.meta.url));
  const booted = await bootPage(browser, { ...assets, global: "staysAtBottom", viewport: { width: 900, height: 800 } });
  await booted.page.evaluate(() => window.staysAtBottom.ready());
  return booted;
}

describe.each([["click"], ["key"], ["wheel"]])("every redraw at the bottom after an old %s", (kind) => {
  let redrawn: Redrawn[];
  let errors: string[];

  beforeAll(async () => {
    const booted = await onPage();
    errors = booted.errors;
    redrawn = await booted.page.evaluate((k) => window.staysAtBottom.redrawAll(k), kind);
  });

  it("leaves the view at the bottom", () => {
    expect(redrawn.filter((r) => r.gap !== 0).map((r) => `${r.name}: ${r.gap}px`)).toEqual([]);
  });

  it("moves nothing uncaused and ends no follow", () => {
    expect([redrawn.filter((r) => r.moves.length > 0).map((r) => `${r.name}: ${r.moves.join()}`), errors]).toEqual([[], []]);
  });
});

describe.each([
  ["a wheel", async (page: Page) => {
    await page.mouse.move(450, 400);
    await page.mouse.wheel(0, -400);
  }],
  ["the Page Up key", async (page: Page) => {
    await page.focus("#feed-scroll");
    await page.keyboard.press("PageUp");
  }],
])("a reader who leaves with %s", (_name, gesture) => {
  let left: { gap: number; top: number };
  let redrawn: Redrawn[];

  beforeAll(async () => {
    const { page } = await onPage();
    await gesture(page);
    await page.waitForFunction(() => window.staysAtBottom.view().gap > 100);
    await page.evaluate(() => window.staysAtBottom.still());
    left = await page.evaluate(() => window.staysAtBottom.view());
    redrawn = await page.evaluate(() => window.staysAtBottom.redrawAll(null));
  });

  it("stands off the tail", () => {
    expect(left.gap).toBeGreaterThan(100);
  });

  it("holds still through every redraw below them", () => {
    expect(redrawn.filter((r) => r.after !== left.top).map((r) => `${r.name}: ${r.after - left.top}px`)).toEqual([]);
  });
});
