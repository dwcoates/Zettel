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
 * The measurer is bubble-more.ts's `refreshAllHasMore`, which already runs at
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

/** Where one character of a clamp's text is laid out: on a line it shows ("first"), past them, or nowhere (it has no box). */
export type CharPlace = { readonly on: "first"; readonly right: number } | { readonly on: "later" } | { readonly on: "none" };

/** A character's place on some line of its clamp. */
type LaidPlace = Exclude<CharPlace, { readonly on: "none" }>;

/**
 * A clamp's characters, READ AND MEASURED ONLY AS FAR AS ASKED. Reading a
 * character's box makes the engine shape the character's whole line again, so
 * a walk of the line costs its length squared: placing the `…`s of one page of
 * 50 rows was 153ms, half of the main thread's work between the page's rows
 * and its first frame (sampled in a WKWebView over a served page, 2026-12-23).
 * And a clamp may hold a whole message, of which one line is shown.
 */
export interface ClampChars {
  /** The character at INDEX, or undefined past the clamp's text. */
  ch(index: number): string | undefined;
  /** Where the character at INDEX, one `ch` answers, is laid out. */
  placeOf(index: number): CharPlace;
  /** How many of the clamp's characters, in UTF-16 units and drawn or not, there are up to the end of the one at INDEX. */
  end(index: number): number;
}

/** What the trim reads off a laid-out clamp; the DOM's own unless a test says otherwise. */
export interface ClampGeometry {
  /** The characters of CLAMP's text, which shows LINES lines, in order, each measured when asked. */
  chars(clamp: HTMLElement, lines: number): ClampChars;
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

/** The first character at or after FROM and before END that has a box, or null when none does. */
function nextLaid(chars: ClampChars, from: number, end = Infinity): { index: number; place: LaidPlace } | null {
  for (let index = from; index < end && chars.ch(index) !== undefined; index++) {
    const place = chars.placeOf(index);
    if (place.on !== "none") return { index, place };
  }
  return null;
}

/**
 * The last character of the first line whose `…` fits, or null when not even
 * the first one's does.
 *
 * FOUND BY DOUBLING, THEN HALVING: 1, 2, 4... characters on from the line's
 * start until one does not fit, then by halves inside the last step. So about
 * twice the logarithm of the cut's place is measured, whatever the text's
 * length, where the whole line would be (see `ClampChars`). A character with
 * no box (collapsed whitespace, text under a hidden element) says nothing, so
 * the next one that has a box answers for it.
 *
 * WHAT FITS IS READ AS ONE STRETCH FROM THE LINE'S START, which it is wherever
 * the text runs one way. Two layouts break it: a right-to-left run in a
 * left-to-right line, whose edges fall along it, and a table, whose second
 * cell's first line follows its first cell's second. There the character found
 * is one that fits and whose neighbor does not, which may lie past an earlier
 * one that does not fit; found on a word character, the engine's own cut
 * stands.
 */
function lastFitting(chars: ClampChars, fits: (right: number) => boolean): Laid | null {
  const probe = (from: number, end?: number): Laid | null => {
    const found = nextLaid(chars, from, end);
    if (found === null || found.place.on !== "first" || !fits(found.place.right)) return null;
    return { index: found.index, right: found.place.right };
  };
  // THE LINE'S FIRST CHARACTER ALONE decides whether anything fits. It also
  // keeps a right-to-left line, whose first character ends at the line's right
  // edge, untrimmed.
  let kept = probe(0);
  if (kept === null) return null;
  // `kept` fits, and the first laid-out character from `end` on does not.
  let end: number;
  for (let step = 1; ; step *= 2) {
    end = kept.index + step;
    const found = probe(end);
    if (found === null) break;
    kept = found;
  }
  while (kept.index + 1 < end) {
    const middle = (kept.index + 1 + end) >> 1;
    const found = probe(middle, end);
    if (found === null) end = middle;
    else kept = found;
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
  if (cut === null) return 0;
  const trimmableAt = (index: number): boolean => isTrimmable(chars.ch(index) ?? "");
  if (!trimmableAt(cut.index)) return 0;
  for (let index = cut.index - 1; index >= 0; index--) {
    if (trimmableAt(index)) continue;
    const place = chars.placeOf(index);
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

/** What one reading of a clamp's untrimmed line answers. */
export interface MeasuredLine {
  /** The trim, px, the clamp needs so its `…` follows a word character; 0 for none. */
  readonly trim: number;
  /** How many of the clamp's characters its shown lines run to; 0 when they show none. */
  readonly shown: number;
}

/**
 * Measure the LINES lines CLAMP shows: an untrimmed (`clearEllipsisTrim`)
 * collapsed clamp whose text overflows them. ONLY A ONE-LINE CLAMP IS TRIMMED:
 * the trim narrows the whole box, which on more lines would re-wrap the lines
 * above the cut and move it, so those keep the engine's own `…`. It only reads, so a pass over many clamps
 * measures them all on one layout (bubble-more.ts).
 */
export function measureEllipsisTrim(
  clamp: HTMLElement,
  lines: number,
  geometry: ClampGeometry = domClampGeometry,
): MeasuredLine {
  const chars = geometry.chars(clamp, lines);
  // The last character on the shown lines, found as the cut is: by doubling and
  // halving, never by walking the line. A clamp with no laid-out character
  // shows none, and nothing else of it is measured.
  const last = lastFitting(chars, () => true);
  if (last === null) return { trim: 0, shown: 0 };
  return {
    trim: lines === 1 ? ellipsisTrim(chars, geometry.contentRight(clamp), geometry.ellipsisWidth(clamp)) : 0,
    shown: chars.end(last.index),
  };
}

/** Give CLAMP the trim measured for it (`measureEllipsisTrim`); 0 leaves it untrimmed. */
export function wearEllipsisTrim(clamp: HTMLElement, trim: number): void {
  if (trim <= 0) return;
  clamp.style.setProperty(ELLIPSIS_TRIM_PROPERTY, `${trim}px`);
  clamp.setAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE, "");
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
  chars(clamp, lines) {
    const doc = clamp.ownerDocument;
    const range = doc.createRange();
    const texts = doc.createTreeWalker(clamp, NodeFilter.SHOW_TEXT);
    // Every character read so far, with the text node and offset it starts at,
    // and its box once measured (null for none): one trim lays nothing out
    // anew, so a box asked for again is the same one.
    interface Char {
      readonly node: Text;
      readonly offset: number;
      readonly ch: string;
      readonly end: number;
      box?: DOMRect | null;
    }
    const read: Char[] = [];
    let node: Text | null = null;
    let offset = 0;
    /** The UTF-16 units of the text nodes read through before `node`. */
    let before = 0;
    /** The character at INDEX, the text read on as far as it, or undefined past the text's end. */
    const charAt = (index: number): Char | undefined => {
      while (read.length <= index) {
        while (node === null || offset >= node.data.length) {
          before += node?.data.length ?? 0;
          node = texts.nextNode() as Text | null;
          offset = 0;
          if (node === null) return undefined;
        }
        // A surrogate pair is one character.
        const ch = String.fromCodePoint(node.data.codePointAt(offset) ?? 0);
        offset += ch.length;
        read.push({ node, offset: offset - ch.length, ch, end: before + offset });
      }
      return read[index];
    };
    // The inked box of the character at INDEX. A character with none
    // (collapsed whitespace, text under a hidden element) is on no line.
    // WebKit also answers a zero-width rect at the END of the previous line
    // for the character that opens the next, so only a rect with width places
    // a character.
    const box = (index: number): DOMRect | null => {
      const char = charAt(index);
      if (char === undefined) throw new Error(`ellipsis-trim: the clamp's text has no character ${index}`);
      if (char.box === undefined) {
        range.setStart(char.node, char.offset);
        range.setEnd(char.node, char.offset + char.ch.length);
        char.box =
          Array.from(range.getClientRects())
            .filter((r) => r.width > 0)
            .at(-1) ?? null;
      }
      return char.box;
    };
    const below = (rect: DOMRect, bottom: number): boolean => (rect.top + rect.bottom) / 2 >= bottom;
    /** The first boxed character at or after INDEX, or null past the text's end. */
    const boxedFrom = (index: number): { index: number; rect: DOMRect } | null => {
      for (let at = index; charAt(at) !== undefined; at++) {
        const rect = box(at);
        if (rect !== null) return { index: at, rect };
      }
      return null;
    };
    /**
     * The first boxed character after FROM laid out below BOTTOM, or null when
     * the text ends first. Found by doubling and halving, as the cut is.
     */
    const opensBelow = (from: number, bottom: number): { index: number; rect: DOMRect } | null => {
      // True from the first index on whose next boxed character is below, or has none.
      const past = (index: number): boolean => {
        const next = boxedFrom(index);
        return next === null || below(next.rect, bottom);
      };
      let above = from;
      let step = 1;
      while (!past(above + step)) {
        above += step;
        step *= 2;
      }
      let beyond = above + step;
      while (above + 1 < beyond) {
        const middle = (above + beyond) >> 1;
        if (past(middle)) beyond = middle;
        else above = middle;
      }
      return boxedFrom(beyond);
    };
    // The shown lines start at the one the clamp's first boxed character is on.
    // Asked only once some character has a box, so there is one to find.
    let shownBottom: number | null = null;
    const lineBottom = (): number => {
      if (shownBottom !== null) return shownBottom;
      let opening = boxedFrom(0);
      if (opening === null) throw new Error("ellipsis-trim: no character of the clamp has a box");
      let bottom = opening.rect.bottom;
      for (let line = 1; line < lines; line++) {
        opening = opensBelow(opening.index, bottom);
        if (opening === null) break;
        bottom = opening.rect.bottom;
      }
      return (shownBottom = bottom);
    };
    return {
      ch: (index) => charAt(index)?.ch,
      end(index) {
        const char = charAt(index);
        if (char === undefined) throw new Error(`ellipsis-trim: the clamp's text has no character ${index}`);
        return char.end;
      },
      placeOf(index) {
        const rect = box(index);
        if (rect === null) return { on: "none" };
        if (below(rect, lineBottom())) return { on: "later" };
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
