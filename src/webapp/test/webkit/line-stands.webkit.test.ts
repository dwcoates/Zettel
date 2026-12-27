/**
 * A LINE LEFT STANDING IS THE LINE A MEASUREMENT WOULD DRAW, IN WEBKIT
 * (src/feed/line-stands.ts). Each text arrives a few characters at a time in
 * two bubbles over the real stylesheet: one kept by its own
 * observers, which measure only when the text could have moved the line, and
 * one measured after every push. After every push the two must be drawn alike,
 * and over the whole text the first must have been measured far less often.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { bundlePage } from "./bundle";
import { openFeedPage } from "./feed-page";
import type { StreamOptions, Streamed } from "./line-stands-page";

const MORE = "and the text goes on past the line with plain words to fill a few more of them. ".repeat(8);

/** Texts whose line is told to stand by most of their pushes. */
const STANDING = {
  plain: `The reader asks why the page stalls, so I look at what a push costs. ${MORE}`,
  title: `**Weighing the two designs**\n\nThe first keeps the text back. ${MORE}`,
  "code on the line": `The call to \`refreshHasMore\` reads the line back a character at a time. ${MORE}`,
} as const;

/** Texts whose line the text past it can move, or moves late. */
const MOVING = {
  "a title as wide as what follows": `**Weighing the two**\n\nThe first keeps it.\n\n${MORE}`,
  "markup closing past the line": `The first words fill the whole of this line, and *these ones lean* while **these are bold** too. ${MORE}`,
  "a word that never ends": `See ${"averylongwordwithnospaces".repeat(8)} and then ${MORE}`,
  "a hard break": `One  \nTwo, after a hard break.  \nThree. ${MORE}`,
  "a list": `- the first of them\n- the second, which is a good deal longer than the first\n- ${MORE}`,
  "a table": `| a | b |\n| --- | --- |\n| one | two |\n| a much longer cell than any above | three |\n\n${MORE}`,
} as const;

describe("a collapsed thinking bubble whose text keeps arriving, in WebKit", () => {
  let browser: Browser;
  // THE STREAMS ARE THE beforeAll'S, AND THE TESTS ONLY READ THEM.
  let standing: Streamed;
  let moving: Streamed;
  let interim: Streamed;
  let narrowed: Streamed;

  beforeAll(async () => {
    let page: Page;
    ({ browser, page } = await openFeedPage({ width: 520, height: 700, deviceScaleFactor: 1 }));
    await page.addScriptTag({ content: await bundlePage(new URL("./line-stands-page.ts", import.meta.url), "LineStands") });
    const stream = (texts: Record<string, string>, options: Partial<StreamOptions> = {}): Promise<Streamed> => {
      const how: StreamOptions = { step: 7, kind: "thinking", ...options };
      return page.evaluate(
        ({ sent, how }) =>
          (
            window as unknown as {
              LineStands: { stream(texts: Record<string, string>, options: StreamOptions): Promise<Streamed> };
            }
          ).LineStands.stream(sent, how),
        { sent: texts, how },
      );
    };
    standing = await stream(STANDING);
    moving = await stream(MOVING);
    interim = await stream(STANDING, { kind: "interim" });
    narrowed = await stream(STANDING, { narrowedTo: 330 });
  });

  afterAll(async () => {
    await browser.close();
  });

  it.each(Object.keys(STANDING))("draws %s after every push as a fresh measurement would", (name) => {
    expect(standing.differed[name]).toEqual([]);
  });

  it.each(Object.keys(MOVING))("draws %s after every push as a fresh measurement would", (name) => {
    expect(moving.differed[name]).toEqual([]);
  });

  it.each(Object.keys(STANDING))("draws %s in an interim response as a fresh measurement would", (name) => {
    expect(interim.differed[name]).toEqual([]);
  });

  it.each(Object.keys(STANDING))("draws %s as a fresh measurement would when the column narrows under it", (name) => {
    expect(narrowed.differed[name]).toEqual([]);
  });

  it.each(Object.keys(STANDING))("stands %s at three lines of thinking and one of interim", (name) => {
    expect([standing.lines[name], interim.lines[name]]).toEqual([3, 1]);
  });

  it("never shows a fourth line when text grows after a hard break", () => {
    expect(moving.lines["a hard break"]).toBe(3);
  });

  it("leaves a full line standing for most pushes, of either kind", () => {
    expect([standing.stood > standing.measured, interim.stood > interim.measured]).toEqual([true, true]);
  });
});
