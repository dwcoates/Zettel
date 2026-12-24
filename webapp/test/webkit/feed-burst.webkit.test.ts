/**
 * A FEED BEHIND ITS PUSHES, IN WEBKIT: a burst on a shown page, and a page
 * shown while part of a turn still waits to be drawn.
 *
 * About 330 such pushes were once drawn whole, one after another, in a single
 * block of 4,351 ms (2026-12-23): the page painted nothing and took no input
 * until the queue was empty. Here the real page (its mux, its feed and its
 * cards) is sent 300 at once and draws only the states a reader could see
 * (src/draw-pace.ts, src/feed/feed-delivery.ts).
 *
 * The verdict is counts, each far from what the pace allows, and never a time:
 * how long a draw takes is the host's load. A page shown while it is behind paints before its backlog is drawn,
 * since a workspace switch waits for that first frame. A failure states the times the page measured beside them.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { bootPage, pageAssets } from "./boot-page";
import { openBrowser } from "./browser";
import type { BurstResult, EndedShowResult, ShowResult } from "./feed-burst-page";

const PUSHES = 300;

/** How many of a turn's rows wait on the page when it is shown. */
const MISSED = 120;

/** What feed-burst-page.ts answers to ASK, on a page of its own, and the errors it threw. */
async function onPage<T>(browser: Browser, ask: (page: Page) => Promise<T>): Promise<{ result: T; errors: string[] }> {
  const assets = await pageAssets(new URL("./feed-burst-page.ts", import.meta.url));
  const { page, errors } = await bootPage(browser, { ...assets, global: "feedBurst", viewport: { width: 900, height: 800 } });
  return { result: await ask(page), errors };
}

let browser: Browser;
beforeAll(async () => {
  browser = await openBrowser();
});
afterAll(async () => {
  await browser.close();
});

describe("a burst of pushes of one response in WebKit", () => {
  let burst: BurstResult;
  let errors: string[];

  beforeAll(async () => {
    ({ result: burst, errors } = await onPage(browser, (page) => page.evaluate((pushes) => window.feedBurst.run(pushes), PUSHES)));
  });

  it("draws at most a tenth of the pushes", () => {
    expect(burst.draws, `the burst cost ${JSON.stringify(burst)}`).toBeLessThanOrEqual(PUSHES / 10);
  });

  it("accounts for every push, drawn or superseded", () => {
    expect(burst.draws + burst.superseded).toBe(PUSHES);
  });

  it("ends in the newest state, with no error on the page", () => {
    expect([burst.endsNewest, errors]).toEqual([true, []]);
  });
});

describe("showing a page a running turn left behind, in WebKit", () => {
  let show: ShowResult;
  let errors: string[];

  beforeAll(async () => {
    ({ result: show, errors } = await onPage(browser, (page) => page.evaluate((rows) => window.feedBurst.show(rows), MISSED)));
  });

  it("paints its first frame before the backlog is drawn", () => {
    expect(show.firstFrameDraws, `the show cost ${JSON.stringify(show)}`).toBeLessThan(MISSED);
  });

  it("draws every row that waited, with no error on the page", () => {
    expect([show.draws, errors]).toEqual([MISSED, []]);
  });

  it("records the catching up once", () => {
    expect(show.records.filter((record) => record.includes("page.show-caught-up"))).toEqual(["info page.show-caught-up"]);
  });

  it("writes no warning and no error", () => {
    expect(show.records.filter((record) => !record.startsWith("info "))).toEqual([]);
  });
});

describe("showing a page whose turn has ended, in WebKit", () => {
  let show: EndedShowResult;
  let errors: string[];

  beforeAll(async () => {
    ({ result: show, errors } = await onPage(browser, (page) => page.evaluate((rows) => window.feedBurst.showEnded(rows), MISSED)));
  });

  it("does not move the view after the first frame", () => {
    expect([show.scrolled, show.later]).toEqual([true, show.first]);
  });

  it("was not behind, so it records no catching up and throws nothing", () => {
    expect([show.records.filter((record) => record.includes("page.show-caught-up")), errors]).toEqual([[], []]);
  });
});
