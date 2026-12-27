/**
 * A PAGE THAT OPENS AT ITS TAIL, IN WEBKIT: the newest rows in the first frame,
 * the rest above them over the frames after it, under a view that stands still
 * (src/feed/feed-view.ts, `placeOpening`; src/feed/tail-first.ts).
 *
 * The verdict is counts and positions in painted frames, never a time: how long
 * a row takes to draw is the host's load. The feed it ends in is held against
 * the same page placed whole, as a feed with no height yet places it.
 */
import type { Browser } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { bootPage, pageAssets } from "./boot-page";
import { openBrowser } from "./browser";
import type { OpeningCase, OpeningResult } from "./tail-first-page";

/** How far one layout may differ from the next by rounding, in CSS pixels. */
const SAME_PLACE_PX = 0.5;

const VIEW = { width: 900, height: 700 };

let browser: Browser;
let assets: { script: string; css: string };
beforeAll(async () => {
  browser = await openBrowser();
  assets = await pageAssets(new URL("./tail-first-page.ts", import.meta.url));
});
afterAll(async () => {
  await browser.close();
});

/** Open the feed as CASE says, on a page of its own, and the errors the page threw. */
async function open(c: OpeningCase): Promise<{ result: OpeningResult; errors: string[] }> {
  const { page, errors } = await bootPage(browser, { ...assets, global: "tailFirst", viewport: VIEW });
  const result = await page.evaluate((opened) => window.tailFirst.open(opened), c);
  await page.close();
  return { result, errors };
}

/** How far the row the reader reads strayed over FRAMES from where the first of them painted it. */
const strayed = (frames: OpeningResult["frames"]): number =>
  Math.max(...frames.map((frame) => Math.abs(frame.readingTop - frames[0].readingTop)));

describe("a page opening at its tail in WebKit", () => {
  let opened: OpeningResult;
  let whole: OpeningResult;
  let errors: string[];

  beforeAll(async () => {
    const tailFirst = await open({ whole: false, scrollUp: 0 });
    const placedWhole = await open({ whole: true, scrollUp: 0 });
    opened = tailFirst.result;
    whole = placedWhole.result;
    errors = [...tailFirst.errors, ...placedWhole.errors];
  });

  it("paints its first frame with only some of its rows", () => {
    const [first] = opened.frames;
    expect([first.rows > 0, first.rows < opened.page]).toEqual([true, true]);
  });

  it("fills the view in its first frame", () => {
    expect(opened.frames[0].oldestTop).toBeLessThanOrEqual(0);
  });

  it("places the rest over several frames, none taking a row away", () => {
    const counts = opened.frames.map((frame) => frame.rows);
    expect([counts.every((rows, i) => i === 0 || rows >= counts[i - 1]), counts.at(-1)]).toEqual([true, opened.page]);
  });

  it("does not move the view as the rest arrives", () => {
    expect(strayed(opened.frames), JSON.stringify(opened.frames)).toBeLessThanOrEqual(SAME_PLACE_PX);
  });

  // A measurement after a write lays the page out, and nothing drawn says how
  // many there were: 40 long thinking rows took 238 ms measured a box at a time,
  // and 76 in one pass a frame (2026-12-24).
  it("measures the boxes of every frame in one pass", () => {
    const { passes } = opened.measured;
    expect([passes.length > 1, passes.every((inFrame) => inFrame === 1)], JSON.stringify(passes)).toEqual([true, true]);
  });

  it("measures every box once, and none again for the size its own fit gave it", () => {
    const { perBox, boxes } = opened.measured;
    expect(boxes).toBeGreaterThan(0);
    expect(perBox).toEqual(Array.from({ length: boxes }, () => 1));
  });

  it("ends at the tail", () => {
    expect(Math.abs(opened.end - opened.scrollTop)).toBeLessThanOrEqual(1);
  });

  it("paints every row at once when the page is placed whole", () => {
    expect(whole.frames[0].rows).toBe(whole.page);
  });

  it("ends in the feed the whole placement draws, row by row", () => {
    expect(opened.drawn).toEqual(whole.drawn);
  });

  it("ends in the feed the whole placement draws, to the last element", () => {
    expect(opened.html).toBe(whole.html);
  });

  it("records the whole page once", () => {
    expect(opened.records.filter((record) => record.includes("feed.page-whole"))).toEqual(["info feed.page-whole"]);
  });

  it("files nothing, throws nothing, and records nothing above INFO", () => {
    expect([opened.filed, whole.filed, errors, opened.records.filter((record) => !record.startsWith("info "))]).toEqual([
      [],
      [],
      [],
      [],
    ]);
  });
});

describe("a reader who scrolls up while the rest arrives, in WebKit", () => {
  let opened: OpeningResult;
  let errors: string[];

  beforeAll(async () => {
    ({ result: opened, errors } = await open({ whole: false, scrollUp: 200 }));
  });

  it("scrolled before the rest was placed, and away from the tail", () => {
    expect([opened.frames[1].rows < opened.page, opened.end - opened.scrollTop > 100]).toEqual([true, true]);
  });

  it("keeps their place in every frame", () => {
    const since = opened.frames.slice(1);
    expect(strayed(since), JSON.stringify(since)).toBeLessThanOrEqual(SAME_PLACE_PX);
  });

  it("ends with every row, and no error on the page", () => {
    expect([opened.frames.at(-1)?.rows, opened.filed, errors]).toEqual([opened.page, [], []]);
  });
});
