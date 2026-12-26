/**
 * THE MERGE QUEUE'S LAST MERGE STANDS CENTERED UNDER THE NAME, IN WEBKIT
 * (owner request, 2026-12-25).
 *
 * The header's "last merge D ago - N today" takes a line of its own under the
 * queue's name, centered between the header's two edges, while everything else
 * the header draws stays on the name's line. jsdom lays nothing out, so this
 * draws the header in the shape space-header.ts and queue-space.ts draw it, in
 * real headless WebKit over the real stylesheet, and measures the boxes.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { openBrowser } from "./browser";
import { pageStylesheet } from "./stylesheets";

/** One queue header: its box's classes and what it draws beside the name. */
interface Shape {
  folded: boolean;
  lastMerge: boolean;
  extras: boolean;
}

/** The queue's subsection holding one header of SHAPE. */
function markup({ folded, lastMerge, extras }: Shape): string {
  const deploy = extras ? `<span class="sb-mq-deploy">deploying</span>` : "";
  const release = extras ? `<ar-button class="sb-mq-release">release</ar-button>` : "";
  const words = lastMerge
    ? `<span class="sb-mq-last-merge">last merge <span class="sb-mq-last-merge-age">5m 30s</span> ago - <span class="sb-mq-merges-today">3 today</span></span>`
    : "";
  return `<div class="sb-subsection sb-space-ring${folded ? " folded" : ""}" data-space-kind="merge-queue"><div class="sb-subsection-head"><ar-button class="sb-mq-glyph">⇅</ar-button><span class="sb-subsection-label">Merge queue</span><span class="sb-space-count">(6)</span>${deploy}${words}${release}</div><div class="rows"></div></div>`;
}

/** A drawn box's edges, in px. */
interface Box {
  left: number;
  right: number;
  top: number;
  bottom: number;
}

/** The boxes of the header's parts, the last merge's as its TEXT draws. */
interface Measured {
  head: Box;
  label: Box;
  words: Box | null;
  extras: Box[];
}

async function measure(page: Page, shape: Shape): Promise<Measured> {
  return page.evaluate((html) => {
    const host = document.getElementById("ws-sidebar");
    if (host === null) throw new Error("the page's rail did not mount");
    host.innerHTML = html;
    const box = (r: DOMRect) => ({ left: r.left, right: r.right, top: r.top, bottom: r.bottom });
    const one = (selector: string): Element => {
      const el = host.querySelector(selector);
      if (el === null) throw new Error(`the header draws no ${selector}`);
      return el;
    };
    const words = host.querySelector(".sb-mq-last-merge");
    const range = document.createRange();
    if (words !== null) range.selectNodeContents(words);
    return {
      head: box(one(".sb-subsection-head").getBoundingClientRect()),
      label: box(one(".sb-subsection-label").getBoundingClientRect()),
      words: words === null ? null : box(range.getBoundingClientRect()),
      extras: Array.from(host.querySelectorAll(".sb-mq-deploy, .sb-mq-release"), (el) => box(el.getBoundingClientRect())),
    };
  }, markup(shape));
}

/** The words of a header that draws them. */
function wordsOf(m: Measured): Box {
  if (m.words === null) throw new Error("the header draws no last merge");
  return m.words;
}

const center = (b: Box): number => (b.left + b.right) / 2;

describe("the merge queue header's last merge, in WebKit", () => {
  let browser: Browser;
  let page: Page;

  beforeAll(async () => {
    const css = await pageStylesheet();
    browser = await openBrowser();
    // The rail is a fifth of the window (styles.css), so this draws it 280px wide.
    page = await browser.newPage({ viewport: { width: 1400, height: 300 } });
    await page.setContent(`<!doctype html><html><head></head><body><nav id="ws-sidebar"></nav></body></html>`);
    await page.addStyleTag({ content: css });
  });

  afterAll(async () => {
    await browser?.close();
  });

  const shapes: [string, Shape][] = [
    ["an open queue", { folded: false, lastMerge: true, extras: false }],
    ["a folded queue", { folded: true, lastMerge: true, extras: false }],
    ["a queue drawing its deploy and release", { folded: false, lastMerge: true, extras: true }],
  ];

  it.each(shapes)("stands under the name on %s", async (_name, shape) => {
    // ARRANGE / ACT
    const m = await measure(page, shape);
    // ASSERT
    expect(wordsOf(m).top).toBeGreaterThanOrEqual(m.label.bottom - 0.5);
  });

  it.each(shapes)("is centered between the header's edges on %s", async (_name, shape) => {
    // ARRANGE / ACT
    const m = await measure(page, shape);
    // ASSERT
    expect(Math.abs(center(wordsOf(m)) - center(m.head))).toBeLessThan(1);
  });

  it("keeps the deploy's word and the release on the name's line", async () => {
    // ARRANGE / ACT
    const m = await measure(page, { folded: false, lastMerge: true, extras: true });
    // ASSERT: both overlap the name vertically.
    expect(m.extras.map((b) => b.top < m.label.bottom && b.bottom > m.label.top)).toEqual([true, true]);
  });

  it("adds no line to a queue no merge ever landed on", async () => {
    // ARRANGE
    const withWords = await measure(page, { folded: false, lastMerge: true, extras: false });
    // ACT
    const without = await measure(page, { folded: false, lastMerge: false, extras: false });
    // ASSERT
    expect(without.head.bottom - without.head.top).toBeLessThan(withWords.head.bottom - withWords.head.top);
  });
});
