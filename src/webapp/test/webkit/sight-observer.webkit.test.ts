/**
 * WHAT COMES INTO VIEW IS REPORTED ONLY ON A PAGE BEING SHOWN, IN WEBKIT.
 *
 * `src/sight-observer.ts` extends the engine's own `IntersectionObserver`, and
 * relies on the engine to report an element let go and watched again as a new
 * one. jsdom has no such observer, so this runs the real one in headless
 * WebKit, the engine the Emacs web view runs.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { openBrowser } from "./browser";
import { bundlePage } from "./bundle";

/** What the page tells the test: every report, as `<id> in` or `<id> out`. */
interface Watching {
  presence: { setShown(shown: boolean): void };
  heard: string[];
  /** The next report the engine itself makes of every element, heard or not. */
  engineReported(): Promise<void>;
}

/** PAGE afresh: 400px showing `near`, with `far` below its view, both watched. */
async function freshPage(page: Page, script: string): Promise<void> {
  await page.setContent(
    `<!doctype html><body style="margin:0"><div id="near" style="height:100px"></div><div style="height:2000px"></div><div id="far" style="height:100px"></div></body>`,
  );
  await page.addScriptTag({ content: script });
  await page.evaluate(async () => {
    // New content keeps the scroll of what it replaced.
    window.scrollTo(0, 0);
    type Api = {
      createPresence: (doc: Document, embedded: boolean) => Watching["presence"];
      pageSightObserver: (presence: unknown) => typeof IntersectionObserver | null;
    };
    const api = (window as unknown as { SightObserver: Api }).SightObserver;
    const presence = api.createPresence(document, true);
    presence.setShown(true);
    const targets = [document.getElementById("near")!, document.getElementById("far")!];
    const heard: string[] = [];
    const Observer = api.pageSightObserver(presence)!;
    const observer = new Observer((entries) => {
      for (const entry of entries) heard.push(`${entry.target.id} ${entry.isIntersecting ? "in" : "out"}`);
    });
    for (const target of targets) observer.observe(target);
    const watching: Watching = {
      presence,
      heard,
      // A native observer made now reports with the engine's next look, after
      // every observer made before it.
      engineReported: () =>
        new Promise((resolve) => {
          const probe = new IntersectionObserver(() => {
            probe.disconnect();
            resolve();
          });
          for (const target of targets) probe.observe(target);
        }),
    };
    (window as unknown as { watching: Watching }).watching = watching;
    await watching.engineReported();
  });
}

/** Do STEP on the page, wait for the engine's next look, and answer what was heard since. */
async function heardAfter(page: Page, step: "hide" | "show" | "scroll to far" | "hide and show"): Promise<string[]> {
  return page.evaluate(async (what) => {
    const watching = (window as unknown as { watching: Watching }).watching;
    const { presence, heard } = watching;
    const from = heard.length;
    if (what === "scroll to far") window.scrollTo(0, 100_000);
    if (what === "hide" || what === "hide and show") presence.setShown(false);
    if (what === "show" || what === "hide and show") presence.setShown(true);
    await watching.engineReported();
    return heard.slice(from).sort();
  }, step);
}

describe("watching what comes into view, in WebKit", () => {
  let browser: Browser;
  // EVERY SCENARIO RUNS IN THE beforeAll, AND THE TESTS ONLY READ ITS RESULT,
  // as every webkit suite does (vitest.webkit.config.ts).
  let opening: string[];
  let scrolledShown: string[];
  let scrolledHidden: string[];
  let shownAgain: string[];
  let hiddenAndShown: string[];

  beforeAll(async () => {
    const script = await bundlePage(new URL("./sight-observer-page.ts", import.meta.url), "SightObserver");
    browser = await openBrowser();
    const page = await browser.newPage({ viewport: { width: 400, height: 400 } });

    await freshPage(page, script);
    opening = await page.evaluate(() => [...(window as unknown as { watching: Watching }).watching.heard].sort());
    scrolledShown = await heardAfter(page, "scroll to far");

    await freshPage(page, script);
    await heardAfter(page, "hide");
    scrolledHidden = await heardAfter(page, "scroll to far");
    shownAgain = await heardAfter(page, "show");

    await freshPage(page, script);
    hiddenAndShown = await heardAfter(page, "hide and show");
  });

  afterAll(async () => {
    await browser.close();
  });

  it("reports each element's place when it is first watched", () => {
    expect(opening).toEqual(["far out", "near in"]);
  });

  it("reports what a scroll brings into view and takes out of it on a shown page", () => {
    expect(scrolledShown).toEqual(["far in", "near out"]);
  });

  it("reports nothing of a scroll on a page not shown", () => {
    expect(scrolledHidden).toEqual([]);
  });

  it("reports every element's place, once, when the page is shown again", () => {
    expect(shownAgain).toEqual(["far in", "near out"]);
  });

  it("reports an element whose place did not change when the page is shown again", () => {
    expect(hiddenAndShown).toEqual(["far out", "near in"]);
  });
});
