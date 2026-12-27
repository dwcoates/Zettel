// @vitest-environment jsdom
/**
 * FIX2 — the "more below" affordance (owner ruling, 2026-09-15).
 *
 * A collapsed bubble whose rendered lines run past its cap wears `has-more`,
 * which the stylesheet turns into a bottom fade (never a chevron). This
 * suite pins the measurement and the toggle: WHEN the class goes on (collapsed,
 * overflowing, a response/prompt bubble) and WHEN it comes off (expanded, no
 * overflow, or a box that is not one of the two speaker bubbles), plus the
 * ResizeObserver wiring that keeps it in step on draw and re-wrap.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  BUBBLE_MORE_ATTRIBUTE,
  BUBBLE_MORE_ELLIPSIS,
  BUBBLE_MORE_FADE,
  HAS_MORE_CLASS,
  MORE_BUBBLE_SELECTOR,
  TITLE_FOLD_CLASS,
  TITLE_FOLD_OPEN_SELECTOR,
  HAS_MORE_UNMEASURABLE,
  hidesContentBeyondCap,
  bubbleBodyOf,
  installHasMore,
  overflowsCap,
  refreshAllHasMore,
  refreshHasMore,
  reportHasMore,
  shouldShowMore,
  standsFull,
} from "../../src/feed/bubble-more.js";
import { BUBBLE_BODY_CLASS, createBubbleBody } from "../../src/bubble/body.js";
import { quoteSlot } from "../../src/bubble/quote.js";
import { expandedOnly } from "../../src/bubble/expanded-only.js";
import { captureLogRecords, forwardedRecord, forwardedRecords } from "../log-capture.js";
import { BUBBLE_SCROLL_CLASS, bubbleBox as sharedBubbleBox } from "../../src/feed/bubble-scroll.js";
import { EXPANDED_CLASS } from "../../src/expand.js";
import { stopTicking } from "../../src/feed/ticking.js";
import { COLLAPSED_FIT_CLASS, COLLAPSED_WIDTH_PROPERTY, collapsedWidthOf } from "../../src/feed/collapsed-width.js";
import { fireBegun, fireResize } from "../resize-observer.js";
import { ELLIPSIS_TRIM_PROPERTY, ELLIPSIS_TRIM_SLACK } from "../../src/feed/ellipsis-trim.js";
import { plainProse } from "../prose.js";

/** Pixels per rendered line in these fixtures. */
const LINE_PX = 20;

/** A collapsed bubble's line cap in these fixtures (the feed cap is 27.5; any count serves). */
const CAP_LINES = 25;

/**
 * A real `.bubble` holding its `.bubble-scroll` box and `.bubble-body`, the box
 * collapsed at CAP LINES: the body is LINES tall, the box shows at most the cap,
 * and the box's scrollable overflow is the body plus EXTRAPX (a decoration's
 * border box hanging past the last line, as the usage corner's hit area does).
 */
function bubbleBox(opts: {
  lines: number;
  cap?: number;
  expanded?: boolean;
  extraPx?: number;
}): HTMLElement {
  const bubble = document.createElement("div");
  bubble.className = "bubble";
  const scroll = document.createElement("div");
  scroll.className = BUBBLE_SCROLL_CLASS;
  if (opts.expanded === true) scroll.classList.add(EXPANDED_CLASS);
  const body = document.createElement("div");
  body.className = BUBBLE_BODY_CLASS;
  scroll.append(body);
  bubble.append(scroll);
  const bodyPx = opts.lines * LINE_PX;
  const shownPx = Math.min(opts.lines, opts.cap ?? CAP_LINES) * LINE_PX;
  Object.defineProperty(body, "offsetHeight", { configurable: true, value: bodyPx });
  Object.defineProperty(scroll, "clientHeight", { configurable: true, value: shownPx });
  Object.defineProperty(scroll, "scrollHeight", {
    configurable: true,
    value: Math.max(bodyPx, shownPx) + (opts.extraPx ?? 0),
  });
  return scroll;
}

/**
 * A collapsed ONE-line bubble in MORE mode whose body the stylesheet's ellipsis
 * clamp would hold at its one line: its own box (`offsetHeight`) is one line,
 * and its rendered lines are LINES tall (`scrollHeight`), clamped or not.
 */
function clampedBox(more: string, lines: number): HTMLElement {
  const scroll = bubbleBox({ lines, cap: 1 });
  scroll.parentElement?.setAttribute(BUBBLE_MORE_ATTRIBUTE, more);
  scroll.parentElement?.setAttribute("data-cap-lines", "1");
  const body = scroll.querySelector<HTMLElement>(`.${BUBBLE_BODY_CLASS}`);
  if (body === null) throw new Error("fixture: no body");
  Object.defineProperty(body, "offsetHeight", { configurable: true, value: LINE_PX });
  Object.defineProperty(body, "scrollHeight", { configurable: true, value: lines * LINE_PX });
  return scroll;
}

describe("MORE_BUBBLE_SELECTOR: held to the scroll-box class", () => {
  it("targets the shared bubble-scroll class (the literal must not drift)", () => {
    // Arrange / Act / Assert — the inlined literal equals the exported constant.
    expect(MORE_BUBBLE_SELECTOR).toContain(`.${BUBBLE_SCROLL_CLASS}`);
  });

  it("serves every bubble's scroll box, and only a bubble's", () => {
    // Arrange / Act / Assert
    expect(MORE_BUBBLE_SELECTOR).toBe(`.bubble > .${BUBBLE_SCROLL_CLASS}`);
  });
});

describe("overflowsCap: a title's text taller than its clamp", () => {
  it("is true when the content overruns the cap", () => {
    // Arrange / Act / Assert
    expect(overflowsCap({ scrollHeight: 900, clientHeight: 540 })).toBe(true);
  });

  it("is false when the content exactly fills the cap", () => {
    // Arrange / Act / Assert
    expect(overflowsCap({ scrollHeight: 540, clientHeight: 540 })).toBe(false);
  });
});

describe("hidesContentBeyondCap: the body's lines against the collapsed cap", () => {
  it.each([
    ["a one-line bubble", 1, false],
    ["a bubble one line under its cap", CAP_LINES - 1, false],
    ["a bubble exactly at its cap", CAP_LINES, false],
    ["a bubble one line past its cap", CAP_LINES + 1, true],
  ] as const)("%s hides content: %s", (_label, lines, hides) => {
    // Arrange
    const box = bubbleBox({ lines });

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(hides);
  });

  it("ignores a decoration hanging below the last line (the usage corner's hit area)", () => {
    // Arrange — a one-character answer whose box overflows by the corner's padding.
    const box = bubbleBox({ lines: 1, extraPx: 6 });

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(false);
  });

  it("counts every line below a zero-line cap as hidden", () => {
    // Arrange — a peer message shows its strip and none of its body.
    const box = bubbleBox({ lines: 1, cap: 0 });

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(true);
  });

  it("reads an ellipsis bubble's lines past the clamp that holds its body at one line", () => {
    // Arrange — three rendered lines, the clamped body's own box one line tall.
    const box = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(true);
  });

  it("finds nothing hidden on an ellipsis bubble whose one line is its whole content", () => {
    // Arrange
    const box = clampedBox(BUBBLE_MORE_ELLIPSIS, 1);

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(false);
  });

  it("reads a fade bubble's own body box, never its scrollable overflow", () => {
    // Arrange — an unclamped body is its own lines; an overflow reading would lie.
    const box = clampedBox(BUBBLE_MORE_FADE, 3);

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(false);
  });

  it("finds nothing hidden beside a reply's quote when the words fit the cap", () => {
    // Arrange — one line of words, and the quote the collapsed bubble does not draw.
    const box = bubbleBox({ lines: 1 });
    box.querySelector(`.${BUBBLE_BODY_CLASS}`)?.append(quoteSlot("prompt-block", plainProse("the quote")));

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(false);
  });

  it("finds content hidden beside a reply's quote when the words overrun the cap", () => {
    // Arrange — words past the cap, and the quote beside them.
    const box = bubbleBox({ lines: CAP_LINES + 5 });
    box.querySelector(`.${BUBBLE_BODY_CLASS}`)?.append(quoteSlot("prompt-block", plainProse("the quote")));

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(true);
  });

  it("finds nothing hidden beside an image when the words fit the cap, as for a quote", () => {
    // Arrange — one line of words, and an image the collapsed bubble does not draw.
    const box = bubbleBox({ lines: 1 });
    box.querySelector(`.${BUBBLE_BODY_CLASS}`)?.append(expandedOnly(document.createElement("img")));

    // Act / Assert
    expect(hidesContentBeyondCap(box)).toBe(false);
  });

  it("refuses a box that holds no body, and records it at error", async () => {
    // Arrange
    const capture = captureLogRecords();
    const box = bubbleBox({ lines: 1 });
    box.replaceChildren();

    // Act
    const measure = (): boolean => hidesContentBeyondCap(box);

    // Assert
    expect(measure).toThrow(/has-more unmeasurable/);
    const record = await forwardedRecord(capture, HAS_MORE_UNMEASURABLE);
    expect(record.level.case).toBe("error");
  });
});

describe("shouldShowMore: the four conditions", () => {
  it("shows on a collapsed bubble past its cap", () => {
    // Arrange
    const box = bubbleBox({ lines: CAP_LINES + 5 });

    // Act / Assert
    expect(shouldShowMore(box)).toBe(true);
  });

  it("never shows once expanded, even while it overflows", () => {
    // Arrange — expanded reveals scroll, so there is no hidden 'more' to point at.
    const box = bubbleBox({ lines: CAP_LINES + 5, expanded: true });

    // Act / Assert
    expect(shouldShowMore(box)).toBe(false);
  });

  it("never shows when the content fits the cap", () => {
    // Arrange
    const box = bubbleBox({ lines: CAP_LINES });

    // Act / Assert
    expect(shouldShowMore(box)).toBe(false);
  });

  it("never shows on an uncapped bubble's box, however far its body runs", () => {
    // Arrange — the box an uncapped bubble is drawn with, its body far taller.
    const bubble = document.createElement("div");
    bubble.className = "bubble";
    const body = createBubbleBody();
    const box = sharedBubbleBox(body, false);
    bubble.append(box);
    Object.defineProperty(box, "clientHeight", { configurable: true, value: 540 });
    Object.defineProperty(body, "offsetHeight", { configurable: true, value: 900 });

    // Act / Assert
    expect(shouldShowMore(box)).toBe(false);
  });

  it("never shows on a box that is not a bubble's", () => {
    // Arrange — a tool-call section overflows but does not match the selector.
    const section = document.createElement("div");
    section.className = "tool-output";
    Object.defineProperty(section, "clientHeight", { configurable: true, value: 540 });
    Object.defineProperty(section, "scrollHeight", { configurable: true, value: 900 });

    // Act / Assert
    expect(shouldShowMore(section)).toBe(false);
  });
});

describe("refreshHasMore: the class follows the measurement", () => {
  it("adds has-more when the box should show it", () => {
    // Arrange
    const box = bubbleBox({ lines: CAP_LINES + 5 });

    // Act
    refreshHasMore(box);

    // Assert
    expect(box.classList.contains(HAS_MORE_CLASS)).toBe(true);
  });

  it("drops has-more when the box should not show it", () => {
    // Arrange — an expanded box that already wears the class.
    const box = bubbleBox({ lines: CAP_LINES + 5, expanded: true });
    box.classList.add(HAS_MORE_CLASS);

    // Act
    refreshHasMore(box);

    // Assert
    expect(box.classList.contains(HAS_MORE_CLASS)).toBe(false);
  });
});

/** The text every laid-out clamp below holds: its cut lands on the space after "world". */
const CLAMP_TEXT = "hello world and";

/** A text whose laid-out line is "hello world a", with two finished words past it. */
const PAST_LINE = "hello world and then more";

/**
 * Lay every clamp out as WebKit would at 10px a character, the `…` 10px wide
 * and the content edge at 130px: "hello world " fits beside the `…` and "a"
 * does not, so the engine's own cut follows the space.
 */
function layOutClamps(): void {
  vi.spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
    const i = this.startOffset;
    const line = (i + 1) * 10 <= 130 ? 0 : 1;
    const left = line === 0 ? i * 10 : 0;
    return [{ left, right: left + 10, width: 10, top: line * 16, bottom: line * 16 + 16 }] as unknown as DOMRectList;
  });
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ right: 130 } as DOMRect);
  vi.spyOn(window, "getComputedStyle").mockReturnValue({
    borderRightWidth: "0px",
    paddingRight: "0px",
    fontStyle: "normal",
    fontWeight: "400",
    fontSize: "13px",
    fontFamily: "sans-serif",
  } as CSSStyleDeclaration);
  const ctx = { font: "", measureText: () => ({ width: 10 }) };
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(ctx as unknown as CanvasRenderingContext2D);
}

/** The trim the laid-out clamp wears: its line ends past "world…" and the slack. */
const PLACED_TRIM = `${130 - (110 + 10 + ELLIPSIS_TRIM_SLACK)}px`;

/** The ellipsis bubble's body, holding the clamp text. */
function ellipsisBody(scroll: HTMLElement): HTMLElement {
  const body = scroll.querySelector<HTMLElement>(`.${BUBBLE_BODY_CLASS}`);
  if (body === null) throw new Error("fixture: no body");
  body.textContent = CLAMP_TEXT;
  return body;
}

describe("standsFull: a box known to hide text, without laying it out", () => {
  it.each([
    ["collapsed and hiding text", true, false, true],
    ["collapsed with nothing hidden", false, false, false],
    ["open, whatever it last hid", true, true, false],
  ] as const)("a bubble %s stands full: %s", (_label, more, open, full) => {
    // Arrange
    const box = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    box.classList.toggle(HAS_MORE_CLASS, more);
    box.classList.toggle(EXPANDED_CLASS, open);

    // Act / Assert
    expect(standsFull(box)).toBe(full);
  });

  it("is false of a box no more signal is drawn on", () => {
    // Arrange
    const box = document.createElement("div");
    box.className = HAS_MORE_CLASS;

    // Act / Assert
    expect(standsFull(box)).toBe(false);
  });
});

describe("refreshHasMore: a clamp's ellipsis follows a word character", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("trims a collapsed, overflowing title whose cut follows a space", () => {
    // Arrange
    layOutClamps();
    const title = titleUnder("tool-fold", false);
    title.textContent = CLAMP_TEXT;

    // Act
    refreshHasMore(title);

    // Assert
    expect(title.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe(PLACED_TRIM);
  });

  it("trims a collapsed ellipsis bubble's body, not its box", () => {
    // Arrange
    layOutClamps();
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    const body = ellipsisBody(scroll);

    // Act
    refreshHasMore(scroll);

    // Assert
    expect([body.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY), scroll.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)])
      .toEqual([PLACED_TRIM, ""]);
  });

  it("leaves an overflowing title whose text has no laid-out character untrimmed, and records nothing", async () => {
    // Arrange -- jsdom lays nothing out, as an image's title with only whitespace beside it has no text box.
    const capture = captureLogRecords();
    const title = titleUnder("tool-fold", false);
    title.textContent = CLAMP_TEXT;

    // Act
    refreshHasMore(title);

    // Assert
    expect([title.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY), title.classList.contains(HAS_MORE_CLASS)]).toEqual(["", true]);
    expect(await forwardedRecords(capture)).toEqual([]);
  });

  it("trims nothing on an ellipsis bubble clamped to two lines", () => {
    // Arrange
    layOutClamps();
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    scroll.parentElement?.setAttribute("data-cap-lines", "2");
    const body = ellipsisBody(scroll);

    // Act
    refreshHasMore(scroll);

    // Assert
    expect(body.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe("");
  });

  it("refuses an ellipsis bubble that states no line count", () => {
    // Arrange
    layOutClamps();
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    scroll.parentElement?.removeAttribute("data-cap-lines");
    ellipsisBody(scroll);

    // Act, Assert
    expect(() => refreshHasMore(scroll)).toThrow(/has-more unmeasurable/);
  });

  it("clears a stale trim from a title whose fold is open", () => {
    // Arrange
    const title = titleUnder("tool-fold", true);
    title.style.setProperty(ELLIPSIS_TRIM_PROPERTY, "4px");

    // Act
    refreshHasMore(title);

    // Assert
    expect(title.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe("");
  });

  it("clears a stale trim from a title that now fits its line", () => {
    // Arrange
    const title = titleUnder("tool-fold", false);
    Object.defineProperty(title, "scrollHeight", { configurable: true, value: 40 });
    title.style.setProperty(ELLIPSIS_TRIM_PROPERTY, "4px");

    // Act
    refreshHasMore(title);

    // Assert
    expect(title.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe("");
  });

  it("clears a stale trim from an expanded ellipsis bubble's body", () => {
    // Arrange
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    scroll.classList.add(EXPANDED_CLASS);
    const body = ellipsisBody(scroll);
    body.style.setProperty(ELLIPSIS_TRIM_PROPERTY, "4px");

    // Act
    refreshHasMore(scroll);

    // Assert
    expect(body.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe("");
  });

  it("never measures a fade bubble's line, which writes no ellipsis", () => {
    // Arrange
    const rects = vi.spyOn(Range.prototype, "getClientRects");
    const scroll = clampedBox(BUBBLE_MORE_FADE, 3);
    ellipsisBody(scroll);

    // Act
    refreshHasMore(scroll);

    // Assert
    expect(rects).not.toHaveBeenCalled();
  });
});

describe("installHasMore: a box that writes an ellipsis follows its text", () => {
  beforeEach(layOutClamps);
  afterEach(() => {
    vi.restoreAllMocks();
  });

  /** The frame that draws SEEN's box for the first time, which measures it. */
  function firstFrame(seen: HTMLElement[]): void {
    fireBegun();
    seen.length = 0;
  }

  /** Let the MutationObserver watching the box deliver, then the frame's resize step. */
  async function nextFrame(): Promise<void> {
    await Promise.resolve();
    fireBegun();
  }

  it("re-measures a title whose text changed in place", async () => {
    // Arrange -- the type-out rewrites a title's text without resizing it.
    const title = titleUnder("tool-fold", false);
    title.textContent = "hello";
    const seen: HTMLElement[] = [];
    installHasMore(title, { beforeMeasure: (b) => seen.push(b) });
    firstFrame(seen);

    // Act
    (title.firstChild as Text).data = CLAMP_TEXT;
    await nextFrame();

    // Assert
    expect(seen).toEqual([title]);
  });

  it("re-measures an ellipsis bubble whose body's text changed in place", async () => {
    // Arrange
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    const body = ellipsisBody(scroll);
    const seen: HTMLElement[] = [];
    installHasMore(scroll, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });
    firstFrame(seen);

    // Act
    (body.firstChild as Text).data = "hello world, and";
    await nextFrame();

    // Assert
    expect(seen).toEqual([scroll]);
  });

  /** An ellipsis bubble measured with "hello world a" on its line and more text past it, and what re-measures it. */
  function measuredBubble(): { scroll: HTMLElement; text: Text; seen: HTMLElement[] } {
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    const body = ellipsisBody(scroll);
    body.textContent = PAST_LINE;
    const seen: HTMLElement[] = [];
    installHasMore(scroll, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });
    firstFrame(seen);
    return { scroll, text: body.firstChild as Text, seen };
  }

  it("leaves an ellipsis bubble unmeasured when only text past the line it shows arrived", async () => {
    // Arrange
    const { text, seen } = measuredBubble();

    // Act
    text.data = `${PAST_LINE} and more of it`;
    await nextFrame();

    // Assert: A SAVING AND NOT A LOOK, so nothing drawn would say it was lost.
    expect(seen).toEqual([]);
  });

  it("re-measures an ellipsis bubble whose shown line changed though text is past it", async () => {
    // Arrange
    const { scroll, text, seen } = measuredBubble();

    // Act
    text.data = PAST_LINE.replace("world", "there");
    await nextFrame();

    // Assert
    expect(seen).toEqual([scroll]);
  });

  it("re-measures an open ellipsis bubble on every change", async () => {
    // Arrange -- a redraw re-opened the box after its line was measured.
    const { scroll, text, seen } = measuredBubble();
    scroll.classList.add(EXPANDED_CLASS);

    // Act
    text.data = `${PAST_LINE} and more of it`;
    await nextFrame();

    // Assert
    expect(seen).toEqual([scroll]);
  });

  it("measures an ellipsis bubble again once it was opened and closed", async () => {
    // Arrange -- opening it forgets its line, and nothing measured it since.
    const { scroll, text, seen } = measuredBubble();
    scroll.classList.add(EXPANDED_CLASS);
    refreshHasMore(scroll);
    scroll.classList.remove(EXPANDED_CLASS);

    // Act
    text.data = `${PAST_LINE} and more of it`;
    await nextFrame();

    // Assert
    expect(seen).toEqual([scroll]);
  });

  it("measures an ellipsis bubble again when the pass that read its line failed after it", async () => {
    // Arrange -- the column's size is read last, once the line is remembered.
    const { scroll, text, seen } = measuredBubble();
    const column = document.createElement("div");
    column.append(scroll.parentElement as HTMLElement);
    // Its own method: a spy here would be the one every element shares (`layOutClamps`).
    column.getBoundingClientRect = () => {
      throw new Error("size refused");
    };
    expect(() => refreshHasMore(scroll)).toThrow("size refused");
    document.createElement("div").append(scroll.parentElement as HTMLElement);

    // Act
    text.data = `${PAST_LINE} and more of it`;
    await nextFrame();

    // Assert
    expect(seen).toEqual([scroll]);
  });

  it("leaves an ellipsis bubble unmeasured when only text outside its clamp changed", async () => {
    // Arrange -- a ticking age in the box's corner chrome, outside the body.
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    const corner = document.createElement("span");
    corner.className = "corner-age";
    corner.textContent = "5s ago";
    scroll.prepend(corner);
    const seen: HTMLElement[] = [];
    installHasMore(scroll, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });
    firstFrame(seen);

    // Act
    (corner.firstChild as Text).data = "6s ago";
    await nextFrame();

    // Assert
    expect(seen).toEqual([]);
  });

  it("re-measures an ellipsis bubble whose body was replaced", async () => {
    // Arrange
    const scroll = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);
    const body = ellipsisBody(scroll);
    const seen: HTMLElement[] = [];
    installHasMore(scroll, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });
    firstFrame(seen);

    // Act
    body.replaceWith(body.cloneNode(true));
    await nextFrame();

    // Assert
    expect(seen).toEqual([scroll]);
  });

  it("leaves a fade bubble's text unfollowed, so a streaming response re-measures only on resize", async () => {
    // Arrange
    const scroll = clampedBox(BUBBLE_MORE_FADE, 3);
    const body = ellipsisBody(scroll);
    const seen: HTMLElement[] = [];
    installHasMore(scroll, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });
    firstFrame(seen);

    // Act
    (body.firstChild as Text).data = "more words streamed in";
    await nextFrame();

    // Assert
    expect(seen).toEqual([]);
  });
});

/** A real `.bubble.<kind>` with a `.bubble-scroll` (observer armed) inside. */
function bubble(kind: "assistant" | "user", overflow: boolean): HTMLElement {
  const el = document.createElement("div");
  el.className = `bubble ${kind}`;
  const body = createBubbleBody();
  const scroll = sharedBubbleBox(body, true);
  el.append(scroll);
  Object.defineProperty(scroll, "clientHeight", { configurable: true, value: 540 });
  Object.defineProperty(body, "offsetHeight", { configurable: true, value: overflow ? 900 : 540 });
  return el;
}

describe("installHasMore: the box tracks its own overflow", () => {
  it("adds has-more to a collapsed, overflowing assistant bubble on resize", () => {
    // Arrange — the observer is armed by sharedBubbleBox.
    const el = bubble("assistant", true);
    const scroll = el.firstElementChild as HTMLElement;

    // Act
    fireResize(scroll);

    // Assert
    expect(scroll.classList.contains(HAS_MORE_CLASS)).toBe(true);
  });

  it("arms no measurer on an uncapped bubble's box", () => {
    // Arrange — an uncapped box has nothing hidden to point at.
    const body = createBubbleBody();
    const box = sharedBubbleBox(body, false);

    // Act / Assert — the stub throws on a resize nothing observes.
    expect(() => fireResize(box)).toThrow();
  });

  it("keeps has-more off a bubble whose content fits, on resize", () => {
    // Arrange
    const el = bubble("user", false);
    const scroll = el.firstElementChild as HTMLElement;

    // Act
    fireResize(scroll);

    // Assert
    expect(scroll.classList.contains(HAS_MORE_CLASS)).toBe(false);
  });

  it("removes has-more once the box is expanded, on resize", () => {
    // Arrange — an overflowing box already showing the signal, now expanded.
    const el = bubble("assistant", true);
    const scroll = el.firstElementChild as HTMLElement;
    fireResize(scroll);
    scroll.classList.add(EXPANDED_CLASS);

    // Act
    fireResize(scroll);

    // Assert
    expect(scroll.classList.contains(HAS_MORE_CLASS)).toBe(false);
  });

  it("re-measures when the body grows, even with a corner placed before it", async () => {
    // Arrange — the response's usage corner lands ahead of the body in the box.
    const el = bubble("assistant", false);
    const scroll = el.firstElementChild as HTMLElement;
    const body = scroll.querySelector(`.${BUBBLE_BODY_CLASS}`) as HTMLElement;
    scroll.prepend(document.createElement("span"));
    await Promise.resolve();
    Object.defineProperty(body, "offsetHeight", { configurable: true, value: 900 });

    // Act — the box is at its cap and does not resize; only the body does.
    fireResize(body);

    // Assert
    expect(scroll.classList.contains(HAS_MORE_CLASS)).toBe(true);
  });

  it("tears the observer down when the bubble is discarded", () => {
    // Arrange — a discarded box must not keep answering resizes.
    const el = bubble("assistant", true);
    const scroll = el.firstElementChild as HTMLElement;

    // Act
    stopTicking(el);

    // Assert — nothing watches it any more, so firing throws.
    expect(() => fireResize(scroll)).toThrow();
  });
});

/** A real title-fold element under an owner of the given shape. */
function titleUnder(owner: "tool-fold" | "bubble-fold" | "none", open: boolean): HTMLElement {
  const title = document.createElement("span");
  title.className = TITLE_FOLD_CLASS;
  Object.defineProperty(title, "clientHeight", { configurable: true, value: 40 });
  Object.defineProperty(title, "scrollHeight", { configurable: true, value: 120 });
  if (owner === "none") {
    if (open) title.classList.add(EXPANDED_CLASS);
    return title;
  }
  const card = document.createElement("div");
  if (owner === "tool-fold") {
    card.className = open ? "tool-card tool-fold expanded" : "tool-card tool-fold";
    card.append(title);
    return title;
  }
  card.className = "tool-card bubble-fold";
  card.setAttribute("data-expanded", open ? "true" : "false");
  const head = document.createElement("div");
  head.className = "tool-head bubble-head";
  head.append(title);
  card.append(head);
  return title;
}

describe("shouldShowMore: a card title is the other kind it serves", () => {
  it.each([
    ["a collapsed tool-fold card", "tool-fold", false, true],
    ["an expanded tool-fold card", "tool-fold", true, false],
    ["a collapsed bubble", "bubble-fold", false, true],
    ["an expanded bubble", "bubble-fold", true, false],
    ["a collapsed standalone title", "none", false, true],
    ["an expanded standalone title", "none", true, false],
  ] as const)("an overflowing title under %s shows: %s", (_label, owner, open, shows) => {
    // Arrange
    const title = titleUnder(owner, open);

    // Act / Assert
    expect(shouldShowMore(title)).toBe(shows);
  });

  it("never shows on a title that fits its one line", () => {
    // Arrange
    const title = titleUnder("tool-fold", false);
    Object.defineProperty(title, "scrollHeight", { configurable: true, value: 40 });

    // Act / Assert
    expect(shouldShowMore(title)).toBe(false);
  });

  it("reads each owner's open state through one selector list", () => {
    // Arrange / Act / Assert — the stylesheet's lift rule lists the same three.
    expect(TITLE_FOLD_OPEN_SELECTOR).toBe(
      `.${TITLE_FOLD_CLASS}.${EXPANDED_CLASS}, .tool-fold.${EXPANDED_CLASS} .${TITLE_FOLD_CLASS}, ` +
        `.bubble-fold[data-expanded="true"] > .bubble-head .${TITLE_FOLD_CLASS}`,
    );
  });
});

describe("installHasMore: the body is followed, not captured", () => {
  /** Let the MutationObserver watching the box's children deliver. */
  async function flushMutations(): Promise<void> {
    await Promise.resolve();
  }

  it("measures a body a redraw handed the kept box", async () => {
    // Arrange -- keep-scroll.ts keeps a scrolled box and swaps its body.
    const box = document.createElement("div");
    box.append(document.createElement("div"));
    const seen: HTMLElement[] = [];
    installHasMore(box, { beforeMeasure: (b) => seen.push(b) });
    const next = document.createElement("div");
    box.replaceChildren(next);
    await flushMutations();
    seen.length = 0;
    // Act
    fireResize(next);
    // Assert
    expect(seen).toEqual([box]);
  });

  it("stops measuring the body the box no longer holds", async () => {
    // Arrange
    const box = document.createElement("div");
    const old = document.createElement("div");
    box.append(old);
    installHasMore(box);
    box.replaceChildren(document.createElement("div"));
    await flushMutations();
    // Act + Assert
    expect(() => fireResize(old)).toThrow(/no ResizeObserver/);
  });
});

describe("installHasMore: a caller's check", () => {
  it("runs before each measurement of its box", () => {
    // Arrange
    const box = document.createElement("div");
    const seen: HTMLElement[] = [];
    installHasMore(box, { beforeMeasure: (b) => seen.push(b) });

    // Act
    fireResize(box);

    // Assert
    expect(seen).toEqual([box]);
  });
});

describe("refreshHasMore: a collapsed bubble's width follows the text it shows", () => {
  it("fits a collapsed bubble that hides content", () => {
    // Arrange -- jsdom lays out no line, so the fit is the zero-line one.
    const box = bubbleBox({ lines: CAP_LINES + 5 });

    // Act
    refreshHasMore(box);

    // Assert
    expect([box.classList.contains(COLLAPSED_FIT_CLASS), collapsedWidthOf(box)]).toEqual([true, "0px"]);
  });

  it("leaves a collapsed bubble that hides nothing at its natural width", () => {
    // Arrange
    const box = bubbleBox({ lines: CAP_LINES });

    // Act
    refreshHasMore(box);

    // Assert
    expect([box.classList.contains(COLLAPSED_FIT_CLASS), collapsedWidthOf(box)]).toEqual([false, ""]);
  });

  it("drops the fit once the bubble is expanded", () => {
    // Arrange
    const box = bubbleBox({ lines: CAP_LINES + 5 });
    refreshHasMore(box);
    box.classList.add(EXPANDED_CLASS);

    // Act
    refreshHasMore(box);

    // Assert
    expect([box.classList.contains(COLLAPSED_FIT_CLASS), collapsedWidthOf(box)]).toEqual([false, ""]);
  });

  it("measures the overflow at the natural width, never a stale fit", () => {
    // Arrange -- the measurement reads the box with its old fit already gone.
    const box = bubbleBox({ lines: CAP_LINES + 5 });
    box.style.setProperty(COLLAPSED_WIDTH_PROPERTY, "40px");
    box.classList.add(COLLAPSED_FIT_CLASS);
    let seen: string | null = null;
    Object.defineProperty(box, "clientHeight", {
      configurable: true,
      get: () => {
        seen ??= collapsedWidthOf(box);
        return CAP_LINES * LINE_PX;
      },
    });

    // Act
    refreshHasMore(box);

    // Assert
    expect(seen).toBe("");
  });

  it("fits a collapsed ellipsis bubble that hides content", () => {
    // Arrange
    const box = clampedBox(BUBBLE_MORE_ELLIPSIS, 3);

    // Act
    refreshHasMore(box);

    // Assert
    expect(box.classList.contains(COLLAPSED_FIT_CLASS)).toBe(true);
  });

  it("never fits a title fold, which spans its card", () => {
    // Arrange
    const title = titleUnder("tool-fold", false);

    // Act
    refreshHasMore(title);

    // Assert
    expect([title.classList.contains(HAS_MORE_CLASS), title.classList.contains(COLLAPSED_FIT_CLASS)]).toEqual([
      true,
      false,
    ]);
  });
});

describe("refreshAllHasMore: one pass over many boxes", () => {
  it("reads every box before it writes to any", () => {
    // Arrange -- each read of a box's cap notes the box, and whether any box wears its signal yet.
    const boxes = [bubbleBox({ lines: CAP_LINES + 5 }), bubbleBox({ lines: CAP_LINES + 5 })];
    const reads: { box: HTMLElement; signalled: boolean }[] = [];
    for (const box of boxes) {
      const hides = Object.getOwnPropertyDescriptor(box, "clientHeight")?.value as number;
      Object.defineProperty(box, "clientHeight", {
        configurable: true,
        get: () => {
          reads.push({ box, signalled: boxes.some((b) => b.classList.contains(HAS_MORE_CLASS)) });
          return hides;
        },
      });
    }

    // Act
    refreshAllHasMore(boxes);

    // Assert -- every box is read before any is signalled, and again after, for how it stands.
    const before = reads.filter((read) => !read.signalled);
    expect(new Set(before.map((read) => read.box))).toEqual(new Set(boxes));
    expect(new Set(reads.slice(before.length).map((read) => read.box))).toEqual(new Set(boxes));
    expect(reads.slice(0, before.length)).toEqual(before);
    expect(boxes.every((b) => b.classList.contains(HAS_MORE_CLASS))).toBe(true);
  });

  it("measures the others when one box cannot be, and fails with its cause", () => {
    // Arrange
    captureLogRecords();
    const broken = bubbleBox({ lines: 1 });
    broken.replaceChildren();
    const sound = bubbleBox({ lines: CAP_LINES + 5 });

    // Act / Assert
    expect(() => refreshAllHasMore([broken, sound])).toThrow(/^has-more unmeasurable/);
    expect(sound.classList.contains(HAS_MORE_CLASS)).toBe(true);
  });

  it("fails with every cause when several boxes cannot be measured", () => {
    // Arrange
    captureLogRecords();
    const broken = [bubbleBox({ lines: 1 }), bubbleBox({ lines: 1 })];
    for (const box of broken) box.replaceChildren();

    // Act
    const refresh = (): void => refreshAllHasMore(broken);

    // Assert
    expect(refresh).toThrow(AggregateError);
    expect(refresh).toThrow("has-more: 2 boxes cannot be measured");
  });

  it("takes a stale signal off a box it does not serve", () => {
    // Arrange
    const section = document.createElement("div");
    section.className = HAS_MORE_CLASS;

    // Act
    refreshAllHasMore([section]);

    // Assert
    expect(section.classList.contains(HAS_MORE_CLASS)).toBe(false);
  });
});

describe("the page's one follower: a box that stands as measured is not measured again", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    document.body.replaceChildren();
  });

  /** A bubble in a column of the document, its box drawn once; answers what measures it from then on. */
  function drawnOnce(): { scroll: HTMLElement; body: HTMLElement; column: HTMLElement; seen: HTMLElement[] } {
    const scroll = clampedBox(BUBBLE_MORE_FADE, 3);
    const body = bubbleBodyOf(scroll) as HTMLElement;
    const column = document.createElement("div");
    column.append(scroll.parentElement as HTMLElement);
    document.body.append(column);
    const seen: HTMLElement[] = [];
    installHasMore(scroll, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });
    fireBegun();
    seen.length = 0;
    return { scroll, body, column, seen };
  }

  /** EL's box, from now on, WIDTH px wide. */
  function widen(el: HTMLElement, width: number): void {
    vi.spyOn(el, "getBoundingClientRect").mockReturnValue({ width, height: 0 } as DOMRect);
  }

  it("measures every box of a frame in one pass, once each though its body is reported too", () => {
    // Arrange
    const seen: HTMLElement[] = [];
    const boxes = [clampedBox(BUBBLE_MORE_FADE, 3), clampedBox(BUBBLE_MORE_FADE, 3)];
    for (const box of boxes) installHasMore(box, { beforeMeasure: (b) => seen.push(b), content: bubbleBodyOf });

    // Act
    fireBegun();

    // Assert
    expect(seen).toEqual(boxes);
  });

  it("measures the frame's other boxes when one box's check fails, and fails with its cause", () => {
    // Arrange
    const refused = clampedBox(BUBBLE_MORE_FADE, 3);
    const sound = bubbleBox({ lines: CAP_LINES + 5 });
    const refuse = (): void => {
      throw new Error("check refused");
    };
    installHasMore(refused, { beforeMeasure: refuse, content: bubbleBodyOf });
    installHasMore(sound, { content: bubbleBodyOf });

    // Act / Assert
    expect(fireBegun).toThrow("check refused");
    expect(sound.classList.contains(HAS_MORE_CLASS)).toBe(true);
  });

  it("leaves a box reported again as it stood", () => {
    // Arrange -- the fit itself resizes the box, and so reports it.
    const { scroll, seen } = drawnOnce();

    // Act
    fireResize(scroll);

    // Assert
    expect(seen).toEqual([]);
  });

  it.each([
    ["the box's width", ({ scroll }: ReturnType<typeof drawnOnce>) => widen(scroll, 300)],
    ["the body's width", ({ body }: ReturnType<typeof drawnOnce>) => widen(body, 300)],
    ["the column's width", ({ column }: ReturnType<typeof drawnOnce>) => widen(column, 300)],
    ["the fold", ({ scroll }: ReturnType<typeof drawnOnce>) => scroll.classList.add(EXPANDED_CLASS)],
    [
      "the lines the body holds",
      ({ body }: ReturnType<typeof drawnOnce>) => Object.defineProperty(body, "scrollHeight", { configurable: true, value: 900 }),
    ],
    ["the cap", ({ scroll }: ReturnType<typeof drawnOnce>) => Object.defineProperty(scroll, "clientHeight", { configurable: true, value: 90 })],
  ])("measures a box again once %s has moved", (_label, move) => {
    // Arrange
    const drawn = drawnOnce();
    move(drawn);

    // Act
    fireResize(drawn.scroll);

    // Assert
    expect(drawn.seen).toEqual([drawn.scroll]);
  });

  it("notes how a box stands when its toggle measures it, so the resize that follows does not again", () => {
    // Arrange
    const { scroll, seen } = drawnOnce();
    scroll.classList.add(EXPANDED_CLASS);
    widen(scroll, 300);

    // Act
    refreshHasMore(scroll);
    fireResize(scroll);

    // Assert
    expect(seen).toEqual([]);
  });

  it("measures a box again after a pass it failed in", () => {
    // Arrange
    captureLogRecords();
    const { scroll, body, seen } = drawnOnce();
    body.remove();
    expect(() => refreshHasMore(scroll)).toThrow(/unmeasurable/);
    scroll.append(body);

    // Act
    fireResize(scroll);

    // Assert
    expect(seen).toEqual([scroll]);
  });

  it("asks for a box's report when told to, and measures it only if it moved", () => {
    // Arrange
    const { scroll, column, seen } = drawnOnce();
    reportHasMore(scroll);
    fireBegun();
    const still = [...seen];
    widen(column, 300);

    // Act
    reportHasMore(scroll);
    fireBegun();

    // Assert
    expect([still, seen]).toEqual([[], [scroll]]);
  });

  it("asks nothing for a box it does not follow", () => {
    // Arrange
    const box = clampedBox(BUBBLE_MORE_FADE, 3);

    // Act
    reportHasMore(box);

    // Assert
    expect(() => fireResize(box)).toThrow(/no ResizeObserver/);
  });

  it("asks nothing on a page with no observer", () => {
    // Arrange
    const box = document.implementation.createHTMLDocument("no-view").createElement("div");

    // Act / Assert
    expect(() => {
      installHasMore(box);
      reportHasMore(box);
    }).not.toThrow();
  });

  it("keeps a body its first box lets go after a second has taken it", async () => {
    // Arrange -- a redraw keeps the scrolled box and hands it the new box's body.
    const { scroll: kept, seen } = drawnOnce();
    const fresh = clampedBox(BUBBLE_MORE_FADE, 3);
    installHasMore(fresh, { content: bubbleBodyOf });
    fireBegun();
    const body = bubbleBodyOf(fresh) as HTMLElement;

    // Act -- the kept box's observer hears first, then the box that lost its
    // body, which the redraw then discards (keep-scroll.ts).
    kept.replaceChildren(body);
    await Promise.resolve();
    stopTicking(fresh);
    fireBegun();
    seen.length = 0;
    widen(body, 300);
    fireResize(body);

    // Assert
    expect(seen).toEqual([kept]);
  });
});
