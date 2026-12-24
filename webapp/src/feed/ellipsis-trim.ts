/**
 * ellipsis-trim — a one-line clamp's `…` never follows a space or a stray mark.
 *
 * OWNER REQUEST, 2026-10-15: a tool card's title and an ellipsis bubble's body
 * end their collapsed line in `…`, and the engine writes it right after the
 * last character that leaves it room, whatever that character is. Since the
 * line breaks anywhere (styles.css "THE ONE-LINE CLAMP'S SHAPE") that is often
 * a space, a period, a comma or a hyphen: "hello …", "hello world.…",
 * "hello world. …". The `…` belongs after the nearest word character to the
 * left of the cut instead: "hello world…".
 *
 * THE ENGINE STILL WRITES THE `…`; this only moves the line's end. CSS cannot
 * say where a clamp truncates, and truncating the text itself would fight the
 * type-out (bubble/text-reveal.ts) and the body painter, which both own the
 * clamp's text nodes. So the text is never touched: the clamp's first line is
 * measured, and when its cut would land after a run of TRIMMABLE characters,
 * the clamp's content box is narrowed (`ELLIPSIS_TRIM_PROPERTY`, drawn by the
 * stylesheet as a transparent right border, so the box and its background
 * stay where they were) until the last word character plus the `…` is all
 * that fits. The engine then drops the trimmable run itself, character by
 * character, to make room for the `…`.
 *
 * A TRIMMED LINE MAY BREAK ANYWHERE (`ELLIPSIS_TRIMMED_ATTRIBUTE`). A
 * collapsed bubble body wraps on word boundaries, so narrowing its box moved
 * the whole last word, stray mark and all, to the next line: "hello…" where
 * "hello world…" was asked for (measured in WebKit, 2026-12-22). The narrowed
 * box ends just past the kept word, so no word is split by it.
 *
 * The measurer is bubble-more.ts's `refreshHasMore`, which already runs at
 * every moment a clamp's overflow can change, so the trim is cleared and
 * remeasured at exactly those moments, and a clamp that does not overflow (or
 * whose fold is open) wears no trim at all.
 */
import { computedPx } from "../dom.js";
import { createLogger } from "../log.js";

const log = createLogger("webapp.feed.ellipsis-trim");

/** The custom property the stylesheet draws as the clamp's narrowing border. */
export const ELLIPSIS_TRIM_PROPERTY = "--ellipsis-trim";

/** The attribute a trimmed clamp wears, under which the stylesheet lets its line break anywhere. */
export const ELLIPSIS_TRIMMED_ATTRIBUTE = "data-ellipsis-trimmed";

/** The operation an unmeasurable trim is recorded under. */
export const ELLIPSIS_TRIM_UNMEASURABLE = "feed.ellipsis-trim.unmeasurable";

/**
 * How far a character's measured right edge may sit past its true one, in px:
 * WebKit answers a text range's rects snapped OUT to whole pixels, so the true
 * edge lies within this of the measured one, to its left. A character fits
 * beside the `…` when its true edge could, so a cut is never placed a
 * character short of the engine's (which would drop a word character the
 * engine keeps); over-reading a fit only narrows a line the engine already
 * ends after its word character, which moves nothing.
 */
export const RECT_SNAP = 1;

/**
 * The px the narrowed line keeps beyond the last word character's measured
 * edge and the `…`, so a rounding difference between the canvas's `…` and the
 * engine's never drops that character too. With `RECT_SNAP` it stays under
 * the width of any trimmable mark, so the first one after the kept character
 * never fits beside the `…`.
 */
export const ELLIPSIS_TRIM_SLACK = 0.5;

/** True when CH may never stand right before the `…`. */
export function isTrimmable(ch: string): boolean {
  return /^[\s.,-]$/u.test(ch);
}

/** Where one character of a clamp's text is laid out: on its first line, past it, or nowhere (it has no box). */
export type CharPlace = { readonly on: "first"; readonly right: number } | { readonly on: "later" } | { readonly on: "none" };

/**
 * A clamp's characters, MEASURED ONE AT A TIME AND ONLY WHEN ASKED. Reading a
 * character's box makes the engine shape the character's whole line again, so
 * a walk of the line costs its length squared: placing the `…`s of one page of
 * 50 rows was 153ms, half of the main thread's work between the page's rows
 * and its first frame (sampled in a WKWebView over a served page, 2026-12-23).
 */
export interface ClampChars {
  /** How many characters the clamp's text holds. */
  readonly length: number;
  /** The character at INDEX. */
  ch(index: number): string;
  /** Where the character at INDEX is laid out, measured now. */
  place(index: number): CharPlace;
  /** How many of the clamp's characters, in UTF-16 units and drawn or not, there are up to the end of the one at INDEX. */
  end(index: number): number;
}

/** What the trim reads off a laid-out clamp; the DOM's own unless a test says otherwise. */
export interface ClampGeometry {
  /** The characters of CLAMP's text, in order, each measured when asked. */
  chars(clamp: HTMLElement): ClampChars;
  /** The right edge of CLAMP's content box, in px. */
  contentRight(clamp: HTMLElement): number;
  /** The width of the `…` the engine writes in CLAMP, in px. */
  ellipsisWidth(clamp: HTMLElement): number;
}

/** A character of the first line: its index in the clamp's text, and its right edge in px. */
interface Laid {
  readonly index: number;
  readonly right: number;
}

/**
 * The last character of the first line whose `…` fits, or null when not even
 * the first one's does.
 *
 * FOUND BY HALVING, since a line's right edges only grow along it: a dozen
 * characters are measured where the whole line would be (see `ClampChars`).
 * A character with no box (collapsed whitespace, text under a hidden element)
 * says nothing, so the next one that has a box answers for it.
 */
function lastFitting(chars: ClampChars, fits: (right: number) => boolean): Laid | null {
  /** The first character at or after FROM and before END that has a box, and whether it fits. */
  const probe = (from: number, end: number): { index: number; right: number | null } | null => {
    for (let index = from; index < end; index++) {
      const place = chars.place(index);
      if (place.on === "none") continue;
      return { index, right: place.on === "first" && fits(place.right) ? place.right : null };
    }
    return null;
  };
  // THE LINE'S FIRST CHARACTER ALONE decides whether anything fits. It also
  // keeps a right-to-left line, whose first character ends at the line's right
  // edge, untrimmed: halving reads edges that grow.
  const first = probe(0, chars.length);
  if (first === null || first.right === null) return null;
  let kept: Laid = { index: first.index, right: first.right };
  // Everything up to `kept` fits, and nothing from `end` on does.
  let end = chars.length;
  while (kept.index + 1 < end) {
    const middle = (kept.index + 1 + end) >> 1;
    const found = probe(middle, end);
    if (found === null || found.right === null) end = middle;
    else kept = { index: found.index, right: found.right };
  }
  return kept;
}

/**
 * How far to narrow a clamp's line, in px, so its `…` follows a word
 * character: 0 when the engine's own cut already does (or when the line holds
 * no word character to keep, so there is nothing better to move to).
 *
 * The engine keeps the characters whose right edge leaves room for the `…`
 * (read with `RECT_SNAP`), then writes it. The kept line is walked back over
 * its trailing trimmable characters, and the line's end is moved to just past
 * the last word character's `…`.
 */
export function ellipsisTrim(chars: ClampChars, contentRight: number, ellipsisWidth: number): number {
  const cut = lastFitting(chars, (right) => right - RECT_SNAP + ellipsisWidth <= contentRight);
  if (cut === null || !isTrimmable(chars.ch(cut.index))) return 0;
  for (let index = cut.index - 1; index >= 0; index--) {
    if (isTrimmable(chars.ch(index))) continue;
    const place = chars.place(index);
    if (place.on !== "first") continue;
    return Math.max(0, contentRight - (place.right + ellipsisWidth + ELLIPSIS_TRIM_SLACK));
  }
  return 0;
}

/** Drop CLAMP's trim, so it lays out its line at its full width. */
export function clearEllipsisTrim(clamp: HTMLElement): void {
  clamp.style.removeProperty(ELLIPSIS_TRIM_PROPERTY);
  clamp.removeAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE);
}

/**
 * Trim CLAMP, an untrimmed (`clearEllipsisTrim`) collapsed clamp whose text
 * overflows its line, so its `…` follows a word character. Answers how many of
 * the clamp's characters its first line runs to (0 when it shows none), which
 * is read off the untrimmed line.
 */
export function applyEllipsisTrim(clamp: HTMLElement, geometry: ClampGeometry = domClampGeometry): number {
  const chars = geometry.chars(clamp);
  // The last character on the first line, found as the cut is: by doubling and
  // halving, never by walking the line. A clamp with no laid-out character
  // shows none, and nothing else of it is measured.
  const last = lastFitting(chars, () => true);
  if (last === null) return 0;
  const trim = ellipsisTrim(chars, geometry.contentRight(clamp), geometry.ellipsisWidth(clamp));
  if (trim > 0) {
    clamp.style.setProperty(ELLIPSIS_TRIM_PROPERTY, `${trim}px`);
    clamp.setAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE, "");
  }
  return chars.end(last.index);
}

/** Record that CLAMP cannot be measured, and fail: a laid-out clamp always can be. */
function unmeasurable(clamp: HTMLElement, cause: string, context: Record<string, unknown> = {}): never {
  log.error("a clamp's ellipsis cannot be placed: its line cannot be measured", {
    operation: ELLIPSIS_TRIM_UNMEASURABLE,
    context: { clamp: clamp.className, cause, ...context },
  });
  throw new Error(`ellipsis trim unmeasurable: ${cause}`);
}

/** One reusable 2D context per page, for measuring the `…` in a clamp's font. */
const measuringContexts = new WeakMap<Document, CanvasRenderingContext2D>();

/** The geometry of a clamp the engine has laid out. */
export const domClampGeometry: ClampGeometry = {
  chars(clamp) {
    const doc = clamp.ownerDocument;
    const range = doc.createRange();
    // Every character with the text node and offset it starts at; a surrogate
    // pair is one character. Building this measures nothing.
    const at: { readonly node: Text; readonly offset: number; readonly ch: string; readonly end: number }[] = [];
    let before = 0;
    const texts = doc.createTreeWalker(clamp, NodeFilter.SHOW_TEXT);
    for (let node = texts.nextNode() as Text | null; node !== null; node = texts.nextNode() as Text | null) {
      let offset = 0;
      for (const ch of node.data) {
        offset += ch.length;
        at.push({ node, offset: offset - ch.length, ch, end: before + offset });
      }
      before += node.data.length;
    }
    // The inked box of the character at INDEX. A character with none
    // (collapsed whitespace, text under a hidden element) is on no line.
    // WebKit also answers a zero-width rect at the END of the previous line
    // for the character that opens the next, so only a rect with width places
    // a character.
    const box = (index: number): DOMRect | undefined => {
      const { node, offset, ch } = at[index];
      range.setStart(node, offset);
      range.setEnd(node, offset + ch.length);
      return Array.from(range.getClientRects())
        .filter((r) => r.width > 0)
        .at(-1);
    };
    // The first line is the one the clamp's first boxed character is on.
    let firstBottom: number | null = null;
    const lineBottom = (): number => {
      for (let index = 0; firstBottom === null; index++) firstBottom = box(index)?.bottom ?? null;
      return firstBottom;
    };
    return {
      length: at.length,
      ch: (index) => at[index].ch,
      end: (index) => at[index].end,
      place(index) {
        const rect = box(index);
        if (rect === undefined) return { on: "none" };
        if ((rect.top + rect.bottom) / 2 >= lineBottom()) return { on: "later" };
        return { on: "first", right: rect.right };
      },
    };
  },
  contentRight(clamp) {
    const style = clamp.ownerDocument.defaultView?.getComputedStyle(clamp);
    const border = computedPx(style?.borderRightWidth ?? "");
    const padding = computedPx(style?.paddingRight ?? "");
    if (border === null || padding === null) {
      unmeasurable(clamp, "its right border or padding is not a px length", {
        border: style?.borderRightWidth,
        padding: style?.paddingRight,
      });
    }
    return clamp.getBoundingClientRect().right - border - padding;
  },
  ellipsisWidth(clamp) {
    const doc = clamp.ownerDocument;
    let ctx = measuringContexts.get(doc);
    if (ctx === undefined) {
      const made = doc.createElement("canvas").getContext("2d");
      if (made === null) unmeasurable(clamp, "the page has no 2D canvas to measure the ellipsis");
      ctx = made;
      measuringContexts.set(doc, ctx);
    }
    const style = doc.defaultView?.getComputedStyle(clamp);
    if (style === undefined) unmeasurable(clamp, "the clamp has no computed style");
    ctx.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
    return ctx.measureText("…").width;
  },
};
