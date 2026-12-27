/**
 * EVERY BOX A FRAME REPORTS IS MEASURED AS IT WOULD BE ALONE, IN WEBKIT, and
 * before that frame is painted.
 *
 * The page's boxes share one `ResizeObserver` and one pass (`installHasMore`,
 * src/feed/bubble-more.ts): all are cleared, then all read, then all fitted.
 * Each step draws the same boxes twice, once INSTALLED (the page's observer
 * measures them) and once ALONE (the real `refreshHasMore` over one box at a
 * time), and what each box wears must be the same: its signal, its fitted
 * width and its `…`'s trim. The steps are the moments a measurement can go
 * stale: the first draw, a text rewritten in place at the same size, a
 * narrower column, a fold opened and one closed.
 */
import type { Browser, Page } from "playwright-core";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { ELLIPSIS_CAP_LINES } from "../../src/bubble/draw.js";
import { EXPANDED_CLASS } from "../../src/expand.js";
import { BUBBLE_MORE_ELLIPSIS, BUBBLE_MORE_FADE, HAS_MORE_CLASS, TITLE_FOLD_CLASS } from "../../src/feed/bubble-more.js";
import { COLLAPSED_WIDTH_PROPERTY } from "../../src/feed/collapsed-width.js";
import { ELLIPSIS_TRIM_PROPERTY } from "../../src/feed/ellipsis-trim.js";
import { bundlePage } from "./bundle";
import { openFeedPage } from "./feed-page";

/** Words enough to pass any clamp here, their marks spread so a cut meets one often. */
const TEXT = "one, two. three - four, five. six - seven, eight. nine - ten, eleven. twelve - thirteen, fourteen. ";
/** The same words from another place, so every clamp is cut elsewhere. */
const REWRITTEN = `${TEXT.slice(16)}${TEXT}`;

/** The feed's width as drawn, and once narrowed, px. */
const COLUMN = 700;
const NARROWED = 260;

/** A bubble showing CAP lines of BODY, its signal MORE. */
function bubble(cap: number, more: string, body: string): string {
  return (
    `<div class="bubble md" data-role="prompt" data-variant="agent" data-cap-lines="${cap}" data-more="${more}">` +
    `<div class="bubble-box bubble-scroll"><div class="bubble-body"><p>${body}</p></div></div></div>`
  );
}

/** The title cards' widths, 1px apart over a few characters' advances, so some cut follows a mark in any face. */
const TITLE_WIDTHS = Array.from({ length: 24 }, (_, i) => 200 + i);

/** The key of the title card WIDTH px wide. */
const titleKey = (width: number): string => `title-${width}`;

/** Every kind of box the pass serves; each holds its text in its first `p`, or itself. */
const BOXES: Readonly<Record<string, string>> = {
  ...Object.fromEntries(
    TITLE_WIDTHS.map((width) => [
      titleKey(width),
      `<div class="tool-card tool-fold" style="width: ${width}px"><div class="tool-input ${TITLE_FOLD_CLASS}">${TEXT.repeat(3)}</div></div>`,
    ]),
  ),
  ellipsis: bubble(ELLIPSIS_CAP_LINES, BUBBLE_MORE_ELLIPSIS, TEXT.repeat(8)),
  fade: bubble(1, BUBBLE_MORE_FADE, `hello world</p><p>${TEXT.repeat(8)}`),
  wrapping: bubble(1, BUBBLE_MORE_FADE, TEXT.repeat(8)),
  short: bubble(1, BUBBLE_MORE_FADE, "hello"),
};

/** What one box wears. */
interface Worn {
  more: boolean;
  width: string;
  trim: string;
}

/** What each kind of box wears after a step, installed and alone. */
type Step = Record<string, { installed: Worn; alone: Worn }>;

/** What a step does to every box, by the page's own names for it. */
type Act = "draw" | "rewrite" | "narrow" | "open" | "close";

/** Run ACT over both sets, let one frame be drawn, and answer what every box wears. */
async function step(page: Page, act: Act): Promise<Step> {
  return page.evaluate(
    async ({ act, boxes, rewritten, column, narrowed, names }) => {
      const api = (
        window as unknown as {
          BubbleMore: {
            refreshHasMore(box: HTMLElement): void;
            installHasMore(box: HTMLElement, options: { content?: (box: HTMLElement) => Element | null }): void;
            bubbleBodyOf: (box: HTMLElement) => Element | null;
          };
        }
      ).BubbleMore;
      const feed = document.getElementById("feed");
      if (feed === null) throw new Error("the page's shell did not mount");
      const selector = `.bubble-scroll, .${names.title}`;
      const boxOf = (set: string, key: string): HTMLElement => {
        const box = document.querySelector<HTMLElement>(`#${set}-${key}`)?.querySelector<HTMLElement>(selector);
        if (box === null || box === undefined) throw new Error(`no box ${set}-${key}`);
        return box;
      };
      const keys = Object.keys(boxes);
      const each = (run: (box: HTMLElement) => void): void => {
        for (const set of ["installed", "alone"]) for (const key of keys) run(boxOf(set, key));
      };
      if (act === "draw") {
        feed.style.width = `${column}px`;
        feed.innerHTML = ["installed", "alone"]
          .flatMap((set) => keys.map((key) => `<div class="row" id="${set}-${key}">${boxes[key]}</div>`))
          .join("");
        for (const key of keys) {
          const box = boxOf("installed", key);
          api.installHasMore(box, box.classList.contains("bubble-scroll") ? { content: api.bubbleBodyOf } : {});
        }
      } else if (act === "narrow") {
        feed.style.width = `${narrowed}px`;
      } else if (act === "rewrite") {
        each((box) => {
          // Only a box that writes a `…` follows its text; a fade bubble's
          // growing text reaches it as a resize.
          if (box.parentElement?.getAttribute("data-more") === names.fade) return;
          const text = (box.querySelector("p") ?? box).firstChild as Text;
          // As long as it was, so a one-line clamp keeps its size.
          text.data = rewritten.repeat(8).slice(0, text.data.length);
        });
      } else {
        each((box) => (box.closest(".tool-fold") ?? box).classList.toggle(names.expanded, act === "open"));
      }
      for (const key of keys) api.refreshHasMore(boxOf("alone", key));
      // The next frame's callbacks run once the frame before it has observed
      // its resizes and painted, so what is read there is what was painted.
      await new Promise((drawn) => requestAnimationFrame(() => requestAnimationFrame(drawn)));
      const worn = (box: HTMLElement): { more: boolean; width: string; trim: string } => {
        const clamp = box.querySelector<HTMLElement>(".bubble-body") ?? box;
        return {
          more: box.classList.contains(names.more),
          width: box.style.getPropertyValue(names.width),
          trim: clamp.style.getPropertyValue(names.trim),
        };
      };
      return Object.fromEntries(
        keys.map((key) => [key, { installed: worn(boxOf("installed", key)), alone: worn(boxOf("alone", key)) }]),
      );
    },
    {
      act,
      boxes: BOXES,
      rewritten: REWRITTEN,
      column: COLUMN,
      narrowed: NARROWED,
      names: {
        title: TITLE_FOLD_CLASS,
        fade: BUBBLE_MORE_FADE,
        expanded: EXPANDED_CLASS,
        more: HAS_MORE_CLASS,
        width: COLLAPSED_WIDTH_PROPERTY,
        trim: ELLIPSIS_TRIM_PROPERTY,
      },
    },
  );
}

/** What each kind of box wears in STEP, in one of its two sets. */
function set(step: Step, which: "installed" | "alone"): Record<string, Worn> {
  return Object.fromEntries(Object.entries(step).map(([key, worn]) => [key, worn[which]]));
}

/** Each title card's trim in STEP, as the page's observer left it. */
function titleTrims(step: Step): string[] {
  return TITLE_WIDTHS.map((width) => step[titleKey(width)].installed.trim);
}

describe("the boxes a frame reports, measured in one pass in WebKit", () => {
  let browser: Browser;
  // THE LAYOUTS ARE THE beforeAll'S, AND THE TESTS ONLY READ THEM.
  const steps = {} as Record<Act, Step>;

  beforeAll(async () => {
    let page: Page;
    ({ browser, page } = await openFeedPage({ width: 1200, height: 900, deviceScaleFactor: 1 }));
    await page.addScriptTag({ content: await bundlePage(new URL("./bubble-more-page.ts", import.meta.url), "BubbleMore") });
    for (const act of ["draw", "rewrite", "narrow", "open", "close"] as const) steps[act] = await step(page, act);
  });

  afterAll(async () => {
    await browser.close();
  });

  it.each([
    ["first drawn", "draw"],
    ["their text is rewritten at the same size", "rewrite"],
    ["their column narrows", "narrow"],
    ["they are opened", "open"],
    ["they are closed again", "close"],
  ] as const)("wears what each box alone would once %s", (_label, act) => {
    // Arrange / Act
    const drawn = steps[act];

    // Assert
    expect(set(drawn, "installed")).toEqual(set(drawn, "alone"));
  });

  it("draws boxes of every outcome: fitted, trimmed, signalled and none of them", () => {
    // Arrange / Act
    const { ellipsis, fade, short } = set(steps.draw, "installed");

    // Assert: the comparison above is of boxes that wear something.
    expect(titleTrims(steps.draw).some((trim) => trim !== "")).toBe(true);
    expect(ellipsis.more).toBe(true);
    expect(fade.width).not.toBe("");
    expect(short).toEqual({ more: false, width: "", trim: "" });
  });

  it("moves a title's ellipsis when its text is rewritten in place", () => {
    // Arrange / Act / Assert
    expect(titleTrims(steps.rewrite)).not.toEqual(titleTrims(steps.draw));
  });

  it("fits a bubble again when its column narrows under it", () => {
    // Arrange / Act / Assert
    expect(steps.narrow.wrapping.installed.width).not.toBe(steps.rewrite.wrapping.installed.width);
  });

  it("wears nothing once opened", () => {
    // Arrange / Act / Assert
    expect(Object.values(set(steps.open, "installed")).every((w) => !w.more && w.width === "" && w.trim === "")).toBe(true);
  });
});
