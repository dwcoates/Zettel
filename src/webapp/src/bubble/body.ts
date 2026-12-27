/**
 * body — THE BUBBLE BODY: the element a bubble's content is painted into, and
 * the machinery that keeps a metaprompt tree in it wrapped to the bubble's cap.
 *
 * ONE BODY PIPELINE FOR EVERY BUBBLE. A prompt's blocks, a response's prose,
 * an agentic card's badges and plan, a peer message, a compaction summary and a
 * held prompt all go through `paintBody`: the content's nodes are placed, and
 * every MARKDOWN SLOT among them (`markdownSlot`) is rendered from its prose's
 * blocks (`proseBlocks`), so a metaprompt tree in ANY bubble is wrapped by the metaprompt
 * engine at that bubble's own cap — the budget `treeMeasure` resolves from
 * the bubble's CSS `max-width` (one token for every bubble) — and a bubble
 * below its cap never wraps. It paints on attach when it needs a width, and
 * re-wraps only when the containing block's width moves the budget.
 */
import { createConnectHookElement, type ConnectHookElement } from "../connect-hook.js";
import { createLogger } from "../log.js";
import { requireMessage } from "../rpc/strict.js";
import { create } from "@bufbuild/protobuf";
import {
  ParsedProseSchema,
  type ParsedProse,
  type ProseBlock,
  type ProseEntryTree,
  type ProsePlain,
  type ProseTree,
} from "../../../../proto/gen/ts/frontend/v1/prose_pb";
import { inline, renderMarkdown } from "../markdown.js";
import type { CodeBlockOptions } from "../code-block.js";
import {
  TREE_CLASS,
  TREE_RAILS_CLASS,
  TREE_LINE_CLASS,
  TreeLayouts,
  drawTreeRows,
  drawsWidth,
  pieceKey,
  readTree,
  stripTags,
  type TreeIssue,
  type TreeMeasure,
  type TreeMeasureItem,
  type TreeMeasureOf,
} from "../metaprompt-tree.js";
import { computedPx, pageFontsArrived, pageResizeObserver, placeChildren, queryAll, scrollbarWidthPx } from "../dom.js";
import { onDiscard, stopTicking } from "../feed/ticking.js";
import { drawEntryTreeRows, readEntryTree } from "../feed/entry-tree.js";
import { RESPONSE_RUN_CLASS } from "../feed/response-run.js";
import { SlotDraw, blocksHtml, type DrawnBlock } from "./slot-draw.js";
import type { RevealWindow } from "./text-reveal.js";
import {
  FEED_TEXT_SCALE_PROPERTY,
  feedTextLiveScale,
  feedTextMaxScale,
  feedTextScaleToMeasure,
  onFeedTextScaleApplied,
  onFeedTextScaleLiveFrame,
} from "../feed/feed-text-scale.js";
import { oncePerFrame, viewFrame } from "../frame.js";
import { perDocument } from "../per-document.js";
import { pageSightObserver } from "../sight-observer.js";
import { asWork } from "../work-ledger.js";

const log = createLogger("webapp.bubble.body");

/** The webapp surfaces a wrap issue through the client logger. */
const logTreeIssue: TreeIssue = (message, context) => {
  log.log("debug", message, { operation: "bubble.body.tree", context });
};

/** What one draw of a slot's prose asks its `KeptProse` for, by a block's place. */
interface ProseDraw {
  /** MARKDOWN drawn as CODE says. */
  readonly markdown: (index: number, markdown: string, code: CodeBlockOptions) => string;
  /** The tree's kept layouts. */
  readonly layouts: (index: number) => TreeLayouts;
}

/**
 * WHAT A SLOT KEEPS OF ITS PROSE BETWEEN DRAWS, so a push that grows it draws
 * only what grew: each plain block's markdown as last drawn, and each tree's
 * rows as last laid out (`TreeLayouts`), by the block's place in the prose.
 * Each is found by everything it was drawn from, so a stale one is never
 * drawn, and it holds the last draw alone.
 */
export class KeptProse {
  private plain: ReadonlyMap<number, { readonly from: string; readonly html: string }> = new Map();
  private trees: ReadonlyMap<number, TreeLayouts> = new Map();

  /** One draw of the prose: what it asks for is kept for the next, and nothing else is. */
  draw<T>(run: (kept: ProseDraw) => T): T {
    const plain = new Map<number, { from: string; html: string }>();
    const trees = new Map<number, TreeLayouts>();
    const drawn = run({
      markdown: (index, markdown, code) => {
        const from = JSON.stringify([code.runControl === true, markdown]);
        const last = this.plain.get(index);
        const html = last?.from === from ? last.html : renderMarkdown(markdown, code);
        plain.set(index, { from, html });
        return html;
      },
      layouts: (index) => {
        const layouts = this.trees.get(index) ?? new TreeLayouts();
        trees.set(index, layouts);
        return layouts;
      },
    });
    this.plain = plain;
    this.trees = trees;
    return drawn;
  }

  /** Every measured piece the last draw's trees were laid out from, by `pieceKey`. */
  pieces(): Set<string> {
    return new Set([...this.trees.values()].flatMap((layouts) => layouts.pieces()));
  }
}

/** What is done with a block of each kind, and with one that names none. */
interface ByKind<T> {
  plain(block: ProsePlain): T;
  tree(block: ProseTree): T;
  entries(block: ProseEntryTree): T;
  none(arm: string): never;
}

/** BLOCK handed to its kind in BY: the one reading of a block's kind, the draw's and the proof's alike. */
function byKind<T>({ block }: ProseBlock, by: ByKind<T>): T {
  switch (block.case) {
    case "plain":
      return by.plain(block.value);
    case "tree":
      return by.tree(block.value);
    case "entries":
      return by.entries(block.value);
    default:
      return by.none(String(block.case));
  }
}

/**
 * Throw unless painting PROSE's blocks is sure to refuse none of them: the
 * proof a waiting push may be replaced undrawn by (feed/feed-delivery.ts). It
 * reads each block through the readers its drawing calls, draws nothing, and
 * records nothing, since what it throws on is drawn and refused, and recorded,
 * there. What the page itself refuses (a bubble with no width) it cannot say.
 */
export function proveProse(prose: ParsedProse): void {
  const proveTree = (tree: ProseTree): void => {
    readTree(tree);
    if (!drawsWidth(tree)) throw new Error("a tree's text may measure no width");
  };
  for (const block of prose.blocks) {
    byKind<void>(block, {
      plain: () => undefined,
      tree: proveTree,
      entries: (tree) => proveTree(readEntryTree(tree).tree),
      none: (arm) => {
        throw new Error(`a prose block has no arm: ${arm}`);
      },
    });
  }
}

/**
 * Served prose, drawn block by block: each plain block as markdown, each tree
 * and each run of a prompt's entries WRAPPED by the MEASURE, row by row.
 *
 * The daemon serves every drawn text parsed (prose.proto): runs of plain
 * markdown and the trees between them, each tree a graph. The wrapper
 * (metaprompt-tree.ts) draws a tree's rails from its graph and breaks every
 * branch too wide for the measure's budget onto continuation lines under its
 * own text, so the tree fills the bubble and re-flows when the bubble's width
 * changes. MEASURE is asked for only when a tree is actually drawn, and told
 * whether the tree is PROSE's first block, whose first line is the slot's.
 * Every code block among the blocks is drawn as CODE says (code-block.ts).
 * What KEPT holds of an earlier draw is not drawn again.
 */
export function proseBlocks(
  prose: ParsedProse,
  measure: TreeMeasureOf,
  code: CodeBlockOptions = {},
  kept: KeptProse = new KeptProse(),
): DrawnBlock[] {
  return kept.draw(({ markdown, layouts }) =>
    prose.blocks.map((block, index) => {
      const opens = index === 0;
      return byKind<DrawnBlock>(block, {
        plain: (plain) => ({ container: null, html: markdown(index, plain.markdown, code) }),
        tree: (tree) => ({
          container: TREE_CLASS,
          rows: drawTreeRows(tree, inline, measure(opens), logTreeIssue, { code }, layouts(index)),
        }),
        entries: (tree) => ({
          container: `${TREE_CLASS} mp-entry-tree`,
          rows: drawEntryTreeRows(tree, inline, measure(opens), logTreeIssue, layouts(index)),
        }),
        none: (arm) => invariant("a prose block has no arm", { case: arm }),
      });
    }),
  );
}

/** Served prose → HTML: every block (`proseBlocks`) drawn afresh. */
export function proseHtml(prose: ParsedProse, measure: TreeMeasureOf, code: CodeBlockOptions = {}): string {
  return blocksHtml(proseBlocks(prose, measure, code));
}

/** PROSE's text as the daemon served it: the source its blocks were parsed from. */
export function proseSource(prose: ParsedProse): string {
  return requireMessage(prose.source, "ParsedProse.source").markdown;
}

/** How many characters PROSE's text holds, for the records that draw it. */
export function proseCharacters(prose: ParsedProse): number {
  return proseSource(prose).length;
}

/**
 * MARKDOWN no daemon parsed, as one plain block: the drawing of text the page
 * holds while no daemon is in reach (an editor ingress entry), so a tree in it
 * is drawn as the markdown it was typed as. Never a stand-in for a parse the
 * daemon could have served.
 */
export function unparsedProse(markdown: string): ParsedProse {
  const run = markdown.endsWith("\n") ? markdown.slice(0, -1) : markdown;
  return create(ParsedProseSchema, {
    blocks: run.trim() === "" ? [] : [{ block: { case: "plain", value: { markdown: run } } }],
    source: { markdown },
  });
}

/**
 * Whether drawing PROSE needs a measured budget: it holds a tree or a
 * run of a prompt's entries, both wrapped to the budget (proseHtml). Prose
 * that holds neither draws the same at every width, so it can be drawn before
 * the body has a containing block.
 */
export function proseNeedsWidth(prose: ParsedProse): boolean {
  return prose.blocks.some((block) => block.block.case === "tree" || block.block.case === "entries");
}

/** The operation every unmeasurable-width violation is recorded under. */
export const TREE_WIDTH_UNMEASURABLE = "bubble.body.tree-width-unmeasurable";

/**
 * A tree's budget could not be measured: record it once, with what was
 * read, and fail. There is no default width to fall back to — a guessed width is
 * how trees came to wrap at 105 columns inside bubbles with room for 140.
 */
function unmeasurable(reason: string, context: Record<string, unknown>): never {
  log.error("a metaprompt tree's budget could not be measured: {reason}", {
    operation: TREE_WIDTH_UNMEASURABLE,
    context: { ...context },
  }, { reason });
  throw new Error(`metaprompt tree width unmeasurable: ${reason}`);
}

/** A computed length, which a laid-out element always reports in px. */
function computedLength(el: Element, style: CSSStyleDeclaration, property: ComputedLength): number {
  const value = style[property];
  const px = computedPx(value);
  if (px === null) {
    unmeasurable("a computed length is not in px", { element: el.className, property, value });
  }
  return px;
}

/** The computed lengths the budget reads. */
type ComputedLength =
  | "paddingLeft"
  | "paddingRight"
  | "borderLeftWidth"
  | "borderRightWidth"
  | "marginLeft"
  | "marginRight";

/** One element's horizontal padding (plus border, when BORDER), from computed styles. */
function insetXPx(el: Element, view: Window, parts: { border: boolean; margin: boolean }): number {
  const s = view.getComputedStyle(el);
  let px = computedLength(el, s, "paddingLeft") + computedLength(el, s, "paddingRight");
  if (parts.border) px += computedLength(el, s, "borderLeftWidth") + computedLength(el, s, "borderRightWidth");
  if (parts.margin) px += computedLength(el, s, "marginLeft") + computedLength(el, s, "marginRight");
  return px;
}

/**
 * The budget a tree in BODY wraps to: the body's content width WHEN THE
 * BUBBLE IS AT ITS CAP, in whole px.
 *
 * We never scroll horizontally; lines wider than the max bubble width wrap instead.
 *
 * The budget derives from the CAP ALONE — the bubble's `max-width` resolved
 * against its containing block, less the bubble's fixed chrome summed from
 * computed styles and the EXPANDED scroll box's scrollbar gutter — and never
 * from the bubble's current fit-content width or fold, so a tree below the cap
 * never wraps, a shrink cannot feed back into a re-wrap, and an expand (whose
 * scrollbar appears past 50vh) never re-wraps it.
 *
 * It measures only a body that is IN THE DOCUMENT, and anything it cannot read
 * is an invariant violation (`unmeasurable`), never a default.
 *
 * REGRESSION WATCH (breadcrumb, per AGENTS.md): this used to run while the
 * bubble was still DETACHED (drawFeedResponse paints before feed-view attaches
 * the row) and fall back to 105 columns when it read nothing. A real engine
 * neither lays out nor styles a detached node — the character probe it then read measured
 * 0px and `getComputedStyle` answered empty strings — so EVERY first paint
 * wrapped at the fallback, whatever the bubble's room. jsdom styles detached
 * nodes and the unit suite stubbed geometry regardless of attachment, which is
 * why the tests never saw it. The first paint of a tree now waits for the body
 * to be laid out (`armPainter`). This is a watch flag, not a lock.
 */
export function measureTreeWidth(body: HTMLElement): number {
  if (!body.isConnected) unmeasurable("the bubble body is not in the document", {});
  const view = body.ownerDocument.defaultView;
  if (view === null) unmeasurable("the bubble body's document has no window", {});
  const bubble = requireBubble(body);
  const capped = cappedBoxOf(bubble);
  const containing = containingBlockOf(capped);

  const containingPx =
    containing.clientWidth - insetXPx(containing, view, { border: false, margin: false });
  if (!(containingPx > 0)) {
    unmeasurable("the bubble's containing block has no width", { containing_px: containingPx });
  }
  const maxWidth = view.getComputedStyle(capped).maxWidth;
  const capPx = resolveCapPx(maxWidth, containingPx);
  if (capPx === null) {
    unmeasurable("the bubble's max-width does not resolve", { max_width: maxWidth, capped_by: capped.className });
  }

  // The fixed chrome from the capped box's border box in to the body's content
  // box: every border and padding on the way, plus the margins of the boxes
  // inside it (a run member's bubble included). None of it depends on content.
  let chromePx = insetXPx(capped, view, { border: true, margin: false });
  for (let el: HTMLElement | null = body; el !== null && el !== capped; el = el.parentElement) {
    chromePx += insetXPx(el, view, { border: true, margin: true });
  }
  // WRAP AS IF EXPANDED (owner ruling, 2026-09-23): the gutter an expanded
  // bubble's scrollbar takes inside the scroll box comes off ALWAYS, so a tree
  // is wrapped the same collapsed and expanded and never re-wraps on a click.
  const gutterPx = scrollbarGutterPx(body, view);
  chromePx += gutterPx;

  const widthPx = Math.floor(capPx - chromePx);
  const context = {
    width_px: widthPx,
    cap_px: capPx,
    chrome_px: chromePx,
    gutter_px: gutterPx,
    containing_px: containingPx,
  };
  if (widthPx < 1) unmeasurable("the bubble's content width at its cap holds no pixel", context);
  log.debug("measured a metaprompt tree's budget", {
    operation: "bubble.body.tree-width",
    context,
  });
  return widthPx;
}

/**
 * The first-line budget of a tree opening a slot that keeps ROOM free at the
 * end of its first line: BUDGETPX less the room, in whole px. A room that
 * measures no width, or leaves the line no pixel, is `unmeasurable`.
 */
export function firstLineBudgetPx(body: HTMLElement, budgetPx: number, room: FirstLineRoom): number {
  const roomPx = room.px(body);
  const firstPx = Math.floor(budgetPx - roomPx);
  const context = { budget_px: budgetPx, room_px: roomPx, first_px: firstPx };
  if (!Number.isFinite(roomPx) || roomPx <= 0) unmeasurable("a slot's first-line room measured no width", context);
  if (firstPx < 1) unmeasurable("a slot's first-line room leaves its first line no pixel", context);
  log.debug("measured a metaprompt tree's first-line budget", {
    operation: "bubble.body.tree-first-line-width",
    context,
  });
  return firstPx;
}

/** The class of the hidden probe a tree's pieces are measured in. */
export const TREE_MEASURE_CLASS = "mp-measure";

/**
 * The measure a tree in BODY wraps by: BUDGET px of room, and every piece's
 * drawn width read off the page. The pieces are drawn in a hidden probe inside
 * the body, each in its own tree line and in the element it is drawn in (the
 * rails in `TREE_RAILS_CLASS`, a label or a body piece in the text's), so each
 * is set in the face, size and markup it draws in. One probe and one layout for
 * all the pieces asked for at once; a tree asks in a few rounds, each for the
 * finer pieces the last one's widths called for (`drawTreeRows`).
 *
 * A piece with text that measures no width is unmeasurable: the probe is not
 * laid out, and its widths would wrap every line at its first word.
 *
 * A MARK THAT CHANGES HOW WIDE ITS TEXT DRAWS runs over the probe too
 * (PIECEMARK, the slot's `measureSlotPiecesMarked`), so each piece is
 * measured as the mark draws it rather than as the markdown first rendered it.
 *
 * WHILE THE FEED TEXT ZOOM GLIDES the probe is set at the wider of the size
 * drawn now and the size the zoom glides to (`feedTextScaleToMeasure`), so a
 * line wrapped to its widths fits at every size the glide passes through.
 *
 * GIVEN KNOWN, A SLOT'S MEMORY OF ITS PIECES (`PieceWidths`), every width the
 * probe measures is kept in it with the scale it was measured at, and a piece
 * it holds AT THE SCALE MEASURED NOW is not probed again: only the text a push
 * brought is. KNOWN is only ever handed over for the FACE its widths were
 * measured in (`SlotPieces`). WHILE A PINCH DRAWS THE SCALE LIVE
 * (`feedTextLiveScale`) a piece KNOWN holds at any scale is not probed: its
 * width is the kept one scaled to the live scale, since a piece's drawn width
 * grows with the font size. A probe is a forced layout of the whole restyled
 * feed, which a pinch frame cannot pay per tree, so only a piece KNOWN lacks
 * (text streamed in mid-pinch) is probed, at the live scale. The pinch's end
 * lands the scale and every tree is measured exactly again.
 *
 * THE BASIS IS THE FACE, WHICH NAMES WHAT THE SLOT'S MARKS DRAW BY (`marksBasis`),
 * THE SCALE, AND WHETHER THE WIDTHS ARE SCALED ONES. Beyond the piece itself
 * nothing else moves a width, so a kept layout found
 * by it is never stale (`TreeLayouts`). The reach is how much wider the widest
 * pinch would draw a piece than it is measured now.
 */
export function treeMeasure(
  body: HTMLElement,
  budget: number,
  firstLineBudget: number = budget,
  pieceMark?: SlotMark,
  known?: PieceWidths,
  face = "",
): TreeMeasure {
  const doc = body.ownerDocument;
  const live = feedTextLiveScale(doc);
  const scale = live ?? feedTextScaleToMeasure(doc);
  // Whether a width kept in KNOWN is the width at SCALE, or gives it.
  const answers = (kept: MeasuredPx | undefined): boolean => kept !== undefined && (live !== null || kept.scale === scale);
  return {
    unit: "px",
    budget,
    firstLineBudget,
    basis: JSON.stringify([face, scale, live === null ? "measured" : "scaled"]),
    reach: Math.max(1, (feedTextMaxScale(doc) ?? scale) / scale),
    widths: (items: readonly TreeMeasureItem[]): number[] => {
      if (known === undefined) return probeWidths(body, items, scale, pieceMark);
      const missing = items.filter((item) => !answers(known.get(pieceKey(item))));
      if (missing.length > 0) {
        const probed = probeWidths(body, missing, scale, pieceMark);
        missing.forEach((item, i) => known.set(pieceKey(item), { px: probed[i], scale }));
      }
      return items.map((item) => {
        const kept = known.get(pieceKey(item));
        if (kept === undefined) invariant("a tree piece was wrapped with no width kept for it", { kind: item.kind, html: item.html });
        return kept.scale === scale ? kept.px : scaledPx(kept, scale);
      });
    },
  };
}

/** A width drawn in px, and the feed text scale it was drawn at. */
export interface MeasuredPx {
  readonly px: number;
  readonly scale: number;
}

/**
 * A slot's tree pieces as last measured, by `pieceKey`: what a later push, and
 * a pinch frame, wraps the slot's trees from without a probe (`treeMeasure`).
 */
export type PieceWidths = Map<string, MeasuredPx>;

/** A slot's piece widths, and the one face they were all measured in: another face starts them again. */
interface SlotPieces {
  readonly face: string;
  readonly widths: PieceWidths;
  /** How many pieces it may hold before those no tree of the slot draws are dropped. */
  room: number;
}

/** The fewest pieces a slot holds before it looks for ones its trees no longer draw. */
const PIECES_ROOM = 256;

/**
 * Drop from PIECES every one a slot's trees no longer draw (KEPT's last draw),
 * once it holds twice what they drew when it last looked: so it is bounded by
 * what the slot draws, and the look costs each piece once.
 */
function boundPieces(pieces: SlotPieces, kept: KeptProse): void {
  if (pieces.widths.size <= pieces.room) return;
  const drawn = kept.pieces();
  for (const key of [...pieces.widths.keys()]) if (!drawn.has(key)) pieces.widths.delete(key);
  pieces.room = Math.max(PIECES_ROOM, 2 * pieces.widths.size);
}

/**
 * THE FACE A BODY'S TREE PIECES ARE SET IN, spelled out: every page fact but
 * the feed text scale that moves how wide a piece draws. It is what the body
 * hands down to its trees (the family, weight, style and spacing, and the
 * tree's own size token), the root size a rem is, the device's pixels, which
 * fonts have arrived, and the bubble's classes, which the stylesheet picks a
 * tree's markup faces by. The body's computed font size is left out, because
 * it holds the scale.
 */
function faceOf(body: HTMLElement): string {
  const doc = body.ownerDocument;
  const view = doc.defaultView;
  if (view === null) unmeasurable("the bubble body's document has no window", {});
  const s = view.getComputedStyle(body);
  return JSON.stringify([
    s.fontFamily,
    s.fontWeight,
    s.fontStyle,
    s.fontStretch,
    s.letterSpacing,
    s.wordSpacing,
    s.getPropertyValue("--bubble-base-font-rem"),
    view.getComputedStyle(doc.documentElement).fontSize,
    view.devicePixelRatio,
    pageFontsArrived(doc),
    requireBubble(body).className,
  ]);
}

/** MEASURED as it draws at SCALE: a drawn width grows with the font size. */
export function scaledPx(measured: MeasuredPx, scale: number): number {
  return (measured.px * scale) / measured.scale;
}

/** Each of ITEMS' drawn width in px, set at SCALE in a hidden probe inside BODY. */
function probeWidths(body: HTMLElement, items: readonly TreeMeasureItem[], scale: number, pieceMark?: SlotMark): number[] {
  const probe = body.ownerDocument.createElement("div");
  probe.className = `${TREE_CLASS} ${TREE_MEASURE_CLASS}`;
  probe.style.cssText = "position:absolute;visibility:hidden;white-space:pre;left:-9999px;top:0;";
  probe.style.setProperty(FEED_TEXT_SCALE_PROPERTY, String(scale));
  const spans = items.map((item) => {
    const line = body.ownerDocument.createElement("div");
    line.className = TREE_LINE_CLASS;
    const span = body.ownerDocument.createElement("span");
    span.className = item.kind === "rails" ? TREE_RAILS_CLASS : "mp-content";
    span.innerHTML = item.html;
    line.append(span);
    probe.append(line);
    return span;
  });
  pieceMark?.(probe);
  body.appendChild(probe);
  const widths = spans.map((span) => span.getBoundingClientRect().width);
  probe.remove();
  items.forEach((item, i) => {
    if (stripTags(item.html) !== "" && !(widths[i] > 0)) {
      unmeasurable("a tree piece with text measured no width", { kind: item.kind, html: item.html, width_px: widths[i] });
    }
  });
  return widths;
}

/**
 * The width the bubble scroll box's scrollbar gutter takes from its content,
 * in px, MEASURED off the `.bubble-box` ancestor of BODY:
 * `offsetWidth - clientWidth - borderLeft - borderRight`. The box declares
 * `scrollbar-gutter: stable` and styles no bar of its own (owner ruling,
 * 2026-09-24), so this is the SYSTEM bar's width -- 0px overlay, about 14px
 * classic -- reserved identically collapsed and expanded. A body with no scroll
 * box, or a measurement that is negative or not finite, is unmeasurable, never
 * a clamped or guessed width.
 */
function scrollbarGutterPx(body: HTMLElement, view: Window): number {
  const scroll = body.closest<HTMLElement>(".bubble-box");
  if (scroll === null) unmeasurable("the bubble body has no scroll box", {});
  const s = view.getComputedStyle(scroll);
  const borderPx = computedLength(scroll, s, "borderLeftWidth") + computedLength(scroll, s, "borderRightWidth");
  const offsetPx = scroll.offsetWidth;
  const clientPx = scroll.clientWidth;
  const gutterPx = scrollbarWidthPx(scroll, borderPx);
  if (!Number.isFinite(gutterPx) || gutterPx < 0) {
    unmeasurable("the scroll box's scrollbar gutter measured negative or not finite", {
      offset_px: offsetPx,
      client_px: clientPx,
      border_px: borderPx,
      gutter_px: gutterPx,
    });
  }
  return gutterPx;
}

/** The block the bubble's percentage cap resolves against: its parent. */
/**
 * The box whose `max-width` caps BUBBLE. A final response coalesced into a
 * run (feed/response-run.ts) gives up its own cap -- the stylesheet sets its
 * `max-width` to `none` and caps the RUN at `--bubble-max-width` -- so a tree
 * in it wraps to the run's cap. Every other bubble caps itself. Reading the
 * member's own `none` recorded every tree in a run as unmeasurable
 * (2026-10-25).
 */
function cappedBoxOf(bubble: HTMLElement): HTMLElement {
  return bubble.closest<HTMLElement>(`.${RESPONSE_RUN_CLASS}`) ?? bubble;
}

function containingBlockOf(bubble: HTMLElement): HTMLElement {
  const containing = bubble.parentElement;
  if (containing === null) unmeasurable("the bubble has no containing block", {});
  return containing;
}

/**
 * The bubble's `max-width`, resolved to px against CONTAININGPX. Per CSSOM the
 * resolved value of `max-width` is the COMPUTED value (a percentage stays a
 * percentage, a calc of one percentage serializes as `calc(N%)`), so a
 * percentage is resolved here; a browser that hands back px is honored as is.
 * Anything else answers `null`.
 */
function resolveCapPx(maxWidth: string, containingPx: number): number | null {
  const px = computedPx(maxWidth);
  if (px !== null) return px;
  const pct = /^(?:calc\()?\s*(-?[\d.]+)%\s*\)?$/.exec(maxWidth);
  if (pct !== null) return (Number.parseFloat(pct[1]) / 100) * containingPx;
  return null;
}

/** The tag of every bubble's body: a custom element, so it knows when it joins the document. */
export const BUBBLE_BODY_TAG = "bubble-body";

/** The class the stylesheet's body rules key on. */
export const BUBBLE_BODY_CLASS = "bubble-body";

/** The attribute every markdown slot wears; its source is held beside it. */
export const MARKDOWN_SLOT_ATTRIBUTE = "data-markdown";

/**
 * A bubble's body, which runs its hooks every time it joins the document
 * (connect-hook.ts). `connectedCallback` runs synchronously inside the DOM
 * operation that attaches the row, which is what lets a tree's first paint
 * wait for a containing block without ever showing a wrong-width frame.
 */
export type BubbleBody = ConnectHookElement;

/** What paints one body: all of its slots, or one of them, at the cap's budget. */
interface Painter {
  paint(only?: HTMLElement): void;
}

/** Every body's painter, armed once when the body is created. */
const painters = new WeakMap<Element, Painter>();

/** Every markdown slot's source, held beside the element it paints. */
const slotSources = new WeakMap<Element, ParsedProse>();

/**
 * What a slot's kind adds to its rendered markdown before it is placed: a
 * prompt's known slash commands marked, say. It runs on the DETACHED render of
 * whatever a paint draws again (all of the slot, or its changed lines alone,
 * `markSlotByLine`), so a repaint reconciles against marked text and never
 * drops a mark it would otherwise have to add back.
 */
export type SlotMark = (rendered: HTMLElement) => void;

/** Every marked slot's own mark, held beside the element it paints. */
const slotMarks = new WeakMap<Element, SlotMark>();

/** A mark added to a slot (`addSlotMark`), and whether it draws anything on the paint at hand. */
interface AddedMark {
  readonly mark: SlotMark;
  readonly active: () => boolean;
}

/** Every slot's added marks, in the order they were added. */
const addedMarks = new WeakMap<Element, readonly AddedMark[]>();

/** The slots whose own mark draws each line by itself (`markSlotByLine`). */
const lineMarkedSlots = new WeakSet<Element>();

/** The own mark of a slot that was given none. */
const NO_MARK: SlotMark = () => undefined;

/**
 * A MARK THAT CHANGES HOW WIDE THE TEXT IT MARKS DRAWS (a workspace mention
 * drawn as plain text in place of a smaller code span, feed/workspace-mentions.ts)
 * runs on the render AFTER a tree's lines were fitted, so the wrap never saw
 * the width it draws: a line holding a mention drew wider than its budget and
 * the browser wrapped its last word back to the line's start (2026-11-27).
 * A slot's piece mark therefore runs over the hidden probe every tree piece is
 * measured in (`treeMeasure`), so each piece is fitted at its drawn width.
 */
const slotPieceMarks = new WeakMap<Element, PieceMark>();

/** A slot's piece mark, and what it reads beyond the text it is handed. */
interface PieceMark {
  readonly mark: SlotMark;
  /** What MARK reads now: another object whenever it may draw something else. */
  readonly reads: () => object;
}

/** What a mark that goes by the text alone reads. */
const NOTHING_READ = {};

/** How many times each slot was told its marks draw something else (`repaintSlot`). */
const markChanges = new WeakMap<Element, number>();

/** A number naming each object `identityOf` was asked about, by the object it is. */
const identities = new WeakMap<object, number>();
let identityCount = 0;

/** The number naming THING, the same each time it is asked and no other object's. */
function identityOf(thing: object): number {
  const known = identities.get(thing);
  if (known !== undefined) return known;
  identities.set(thing, ++identityCount);
  return identityCount;
}

/**
 * WHAT SLOT'S MARKS DRAW BY NOW, spelled out: its piece mark, what that reads,
 * and how often the slot was told its marks changed. Pieces measured and lines
 * marked under another basis are not kept.
 */
function marksBasis(slot: Element): string {
  const piece = slotPieceMarks.get(slot);
  const read = piece === undefined ? "unmarked" : `mark ${identityOf(piece.mark)} reads ${identityOf(piece.reads())}`;
  return `${read} change ${markChanges.get(slot) ?? 0}`;
}

/**
 * Measure every tree piece SLOT wraps as MARK draws it (`slotPieceMarks`).
 * READS answers what MARK reads beyond the text it is handed (the page's
 * mention targets), another object whenever that changed, so nothing measured
 * or marked under the old one is kept. Like a mark, it is carried to the live
 * slot by `paintBody`.
 */
export function measureSlotPiecesMarked(slot: HTMLElement, mark: SlotMark, reads: () => object = () => NOTHING_READ): void {
  requireMarkdownSlot(slot, "a piece mark was given to");
  slotPieceMarks.set(slot, { mark, reads });
}

/**
 * ROOM KEPT FREE AT THE END OF A SLOT'S FIRST LINE (src/bubble/copy-room.ts
 * keeps it for a bubble's copy control). Prose flows around the stylesheet's
 * reservation on its own, but a tree's lines are fitted before they are drawn,
 * so a tree that opens the slot is fitted with its first line `px(body)`
 * shorter: the room's width in px, measured off the page at every paint.
 */
export interface FirstLineRoom {
  /** The room's width in px, measured inside BODY. */
  px(body: HTMLElement): number;
}

/** Every slot's first-line room, held beside the element it paints. */
const slotRooms = new WeakMap<Element, FirstLineRoom>();

/**
 * Keep ROOM free at the end of SLOT's first line on every paint, a tree that
 * opens the slot fitted short of it (`FirstLineRoom`). Like a mark, it is
 * carried to the live slot by `paintBody`.
 */
export function reserveSlotFirstLine(slot: HTMLElement, room: FirstLineRoom): void {
  requireMarkdownSlot(slot, "a first-line room was kept in");
  slotRooms.set(slot, room);
}

/**
 * THE SLOTS WHOSE SHELL BLOCKS CARRY A RUN CONTROL (run-control.ts): only a
 * response bubble's prose (owner request, 2026-11-10), so a prompt's shell
 * block, or any other slot's, draws its copy control alone.
 */
const shellRunSlots = new WeakSet<Element>();

/**
 * Draw a run control on every shell block SLOT paints. Like a mark, it is
 * carried to the live slot by `paintBody`.
 */
export function offerShellRuns(slot: HTMLElement): void {
  requireMarkdownSlot(slot, "shell runs were offered in");
  shellRunSlots.add(slot);
}

/** A fresh bubble body, the custom element defined on first use, its painter armed. */
export function createBubbleBody(): BubbleBody {
  const body = createConnectHookElement(BUBBLE_BODY_TAG);
  body.className = BUBBLE_BODY_CLASS;
  painters.set(body, armPainter(body));
  return body;
}

/**
 * A MARKDOWN SLOT: the one way a bubble's content says "this is prose". Every
 * kind's markdown — a response's prose, a prompt's text block, a plan, a peer
 * message, a compaction summary — is a slot, and only the body paints one, so
 * every tree in every bubble is wrapped by the metaprompt engine at the
 * bubble's own cap. A slot is an ordinary element (CLASSNAME is the kind's), so
 * a kind can nest it in whatever structure it draws around its prose.
 */
export function markdownSlot(className: string, prose: ParsedProse, mark?: SlotMark): HTMLElement {
  const slot = document.createElement("div");
  slot.className = className;
  slot.setAttribute(MARKDOWN_SLOT_ATTRIBUTE, "");
  slotSources.set(slot, prose);
  slotDraws.set(slot, new SlotDraw(slot));
  if (mark !== undefined) slotMarks.set(slot, mark);
  return slot;
}

/** Every slot's drawn prose (slot-draw.ts), which lives and dies with it. */
const slotDraws = new WeakMap<Element, SlotDraw>();

/** SLOT's drawn prose, which every slot has from its making. */
function drawOf(slot: Element): SlotDraw {
  const draw = slotDraws.get(slot);
  if (draw === undefined) invariant("a markdown slot holds no draw", { slot: slot.className });
  return draw;
}

/**
 * SLOT'S OWN MARK DRAWS EACH LINE BY ITSELF: what it does to one top-level
 * element, or one line of a tree, hangs on that element and on what the slot's
 * piece mark says it reads (`measureSlotPiecesMarked`), and on nothing else. So
 * a push runs it over the lines it changed and leaves the rest, already marked,
 * standing. It is said of a slot that GROWS by many pushes: the painter then
 * watches the slot, and one it is not said of is drawn whole every time. Like
 * the mark, it is carried to the live slot by `paintBody`.
 */
export function markSlotByLine(slot: HTMLElement): void {
  requireMarkdownSlot(slot, "a mark by line was declared of");
  lineMarkedSlots.add(slot);
}

/**
 * Add MARK to SLOT's paints, after the mark it was made with: a mark that is
 * not the slot kind's own (the copy control's room on a bubble's first line,
 * src/bubble/copy-room.ts) composes with it rather than replacing it, and,
 * like the kind's own, is carried to the live slot by `paintBody`.
 *
 * IT READS THE WHOLE SLOT, so a paint it draws on renders the slot whole and
 * runs it over all of it: a box whose right edge covers its widest line moves
 * on every line when one line grows. ACTIVE says, at each paint, whether it
 * draws anything; a paint on which no added mark does is free to touch only
 * the lines a push changed.
 */
export function addSlotMark(slot: HTMLElement, mark: SlotMark, active: () => boolean = () => true): void {
  requireMarkdownSlot(slot, "a mark was added to");
  addedMarks.set(slot, [...(addedMarks.get(slot) ?? []), { mark, active }]);
}

/**
 * Carry the slot setting SETTINGS holds for WANT, the slot a repaint asked
 * for, to HAVE, the live slot it reconciles into: the live slot holds exactly
 * what the new slot was given, and nothing when it was given none.
 */
function carrySetting<T>(settings: WeakMap<Element, T>, want: Element, have: Element): void {
  const setting = settings.get(want);
  if (setting === undefined) settings.delete(have);
  else settings.set(have, setting);
}

/** `carrySetting` for a setting a slot either has or has not. */
function carryFlag(flags: WeakSet<Element>, want: Element, have: Element): void {
  if (flags.has(want)) flags.add(have);
  else flags.delete(have);
}

/**
 * Paint BODY with CONTENT: its nodes, every markdown slot among them drawn.
 * Answers the nodes the body now holds, position for position with CONTENT.
 *
 * A REPAINT IS IN PLACE (owner rule, 2026-09-23: the user owns the scroll). On
 * a body that already holds content, a top-level markdown slot of the same
 * class keeps its element and takes the new source, which the painter then
 * RECONCILES node by node, so prose that did not change keeps its nodes. Every
 * other node is the new content's own — a kind's badges and links carry
 * listeners bound to the push that drew them, so a stale one is never kept —
 * and nothing already in place is moved (`placeChildren`). Every paint takes
 * the body's next generation (`paintGeneration`).
 */
export function paintBody(body: BubbleBody, content: readonly ChildNode[]): readonly ChildNode[] {
  const painter = painterOf(body);
  const live = [...body.childNodes];
  const next = content.map((want, i) => {
    const have = live[i];
    if (isMarkdownSlot(have) && isMarkdownSlot(want) && have.className === want.className) {
      slotSources.set(have, sourceOf(want));
      carrySetting(slotMarks, want, have);
      carrySetting(slotRooms, want, have);
      carrySetting(slotPieceMarks, want, have);
      carrySetting(addedMarks, want, have);
      carryFlag(shellRunSlots, want, have);
      carryFlag(lineMarkedSlots, want, have);
      return have;
    }
    return want;
  });
  const kept = new Set<Node>(next);
  for (const have of live) {
    if (!kept.has(have) && have instanceof Element) stopTicking(have);
  }
  placeChildren(body, next);
  generations.set(body, paintGeneration(body) + 1);
  painter.paint();
  return next;
}

/** Every body's paint generation, taken by each `paintBody`. */
const generations = new WeakMap<Element, number>();

/**
 * BODY's current paint generation. A loop that repaints a body over time (the
 * response's type-out) reads it when it starts and stops the moment it moved:
 * a later `paintBody` — an in-place update — owns the body from then on.
 */
export function paintGeneration(body: BubbleBody): number {
  return generations.get(body) ?? 0;
}

/** Whether NODE is a markdown slot this pipeline made. */
export function isMarkdownSlot(node: ChildNode | undefined): node is HTMLElement {
  return node instanceof HTMLElement && slotSources.has(node);
}

/**
 * SLOT is a markdown slot, or the pipeline broke an invariant: a slot-only
 * setting (a mark, a first-line room, shell runs) given to any other element,
 * recorded as WHAT was done to it.
 */
export function requireMarkdownSlot(slot: HTMLElement, what: string): void {
  const name = slot.className;
  if (!isMarkdownSlot(slot)) invariant(`${what} an element that is not a markdown slot`, { slot: name });
}

/** Whether EL is a bubble body this pipeline made (and so can repaint). */
export function isBubbleBody(el: Element | null | undefined): el is BubbleBody {
  return el !== null && el !== undefined && painters.has(el);
}

/** Each revealing slot's reveal window in rendered characters; absent = whole. */
const slotReveals = new WeakMap<Element, RevealWindow>();

/** Callbacks waiting for a slot's first paint. */
const paintWaiters = new WeakMap<HTMLElement, (() => void)[]>();

/**
 * Show only the first SHOWN rendered characters of SLOT, already in BODY (or
 * a window that also keeps an already-shown tail, text-reveal.ts
 * `RevealWindow`), or the whole of it for undefined: the arriving response's type-out reveals
 * through here every frame (src/bubble/text-reveal.ts), each frame walking only
 * the lines its characters are in (slot-draw.ts). The slot is rendered
 * once per push and only its text is cut, so no frame re-parses markdown and
 * no half-typed syntax is ever drawn. The painter re-applies the reveal after
 * every paint (a push, a re-wrap), so a repaint never flashes the whole text.
 */
export function revealSlot(body: BubbleBody, slot: HTMLElement, shown: number | RevealWindow | undefined): void {
  if (!slotSources.has(slot) || !body.contains(slot)) {
    invariant("a reveal named an element that is not a markdown slot of this body", {
      slot: slot.className,
    });
  }
  if (shown === undefined) {
    slotReveals.delete(slot);
    drawOf(slot).reveal(undefined);
    return;
  }
  const window = typeof shown === "number" ? { shown, tailFrom: Number.POSITIVE_INFINITY } : shown;
  slotReveals.set(slot, window);
  drawOf(slot).reveal(window);
}

/** Whether a type-out shows only part of SLOT's text now (`revealSlot`). */
export function isRevealingSlot(slot: Element): boolean {
  return slotReveals.has(slot);
}

/**
 * SLOT's whole rendered text, or undefined while the painter has not drawn it
 * yet (prose holding a tree waits for a layout, see `armPainter`).
 */
export function slotText(slot: HTMLElement): string | undefined {
  return drawOf(slot).text();
}

/**
 * How many characters `slotText` answered when the painter last drew SLOT,
 * without building the text: what the type-out paces every frame by.
 */
export function slotTextLength(slot: HTMLElement): number | undefined {
  return drawOf(slot).textLength();
}

/** Run FN once, right after SLOT's first paint. */
export function whenSlotPainted(slot: HTMLElement, fn: () => void): void {
  if (drawOf(slot).textLength() !== undefined) {
    fn();
    return;
  }
  paintWaiters.set(slot, [...(paintWaiters.get(slot) ?? []), fn]);
}

/** The source SLOT paints, which every slot has from its making. */
function sourceOf(slot: Element): ParsedProse {
  const source = slotSources.get(slot);
  if (source === undefined) {
    invariant("a markdown slot carries no source", { slot: slot.className });
  }
  return source;
}

/**
 * Paint SLOT again, in the bubble body that draws it: what a slot needs when
 * its marks' own inputs move and its source does not (a push of mention
 * targets). Its text is marked afresh, and its trees are fitted again to what
 * the marks now draw: the call says the marks draw something else over the same
 * source, so nothing drawn or measured under them is kept. A slot outside any
 * body is the invariant broken: only a body paints a slot.
 */
export function repaintSlot(slot: HTMLElement): void {
  requireMarkdownSlot(slot, "a repaint was asked of");
  const body = slot.closest(BUBBLE_BODY_TAG);
  if (body === null) invariant("a markdown slot was repainted outside any bubble body", { slot: slot.className });
  markChanges.set(slot, (markChanges.get(slot) ?? 0) + 1);
  painterOf(body).paint(slot);
}

/** BODY's painter, which every body made by `createBubbleBody` has. */
function painterOf(body: Element): Painter {
  const painter = painters.get(body);
  if (painter === undefined) invariant("a bubble body was painted that has no painter", {});
  return painter;
}

/** The operation a body pipeline invariant violation is recorded under. */
export const BODY_INVARIANT = "bubble.body.invariant";

/** A body-pipeline invariant broke: record it once, and fail. */
function invariant(reason: string, context: Record<string, unknown>): never {
  log.error("the bubble body pipeline broke an invariant: {reason}", {
    operation: BODY_INVARIANT,
    context: { ...context },
  }, { reason });
  throw new Error(`bubble body invariant: ${reason}`);
}

/**
 * Keep BODY's slots painted, and every tree in them wrapped to the cap, for the
 * body's whole life.
 *
 * A PAINT THAT NEEDS A WIDTH WAITS FOR A LAYOUT. Prose with no tree draws the
 * same at every width, so it paints at once, detached or not. Prose holding a
 * tree waits until the bubble is LAID OUT — in the document, and not inside
 * anything `display: none` (a folded compaction summary, a collapsed sub-feed):
 * `getClientRects()` is empty exactly when an element has no box — and then
 * paints at the budget measured from the cap. Waiting is not a fallback: no
 * width is guessed, and a laid-out bubble whose width cannot be read is still
 * the `unmeasurable` violation.
 *
 * Every later attach (a tool-group re-arrange moves the row) re-measures, and a
 * `ResizeObserver` on the CONTAINING BLOCK — the box the cap is a percentage
 * of, not the fit-content body, which keeps its width when the column grows
 * around a bubble below its cap — re-wraps only when the column's width moves
 * the budget. The same observer is what sees a hidden bubble come back. It is
 * torn down with the body through `stopTicking` (see ticking.ts).
 *
 * A FEED TEXT SCALE MOVES EVERY PIECE'S DRAWN WIDTH but not the budget, which
 * the observer would never see: a tree is redrawn, its pieces measured again,
 * whenever the page lands a new scale (feed-text-scale.ts), so the engine
 * never breaks a line the wrap fitted at the old scale.
 *
 * A PINCH WRAPS THE TREES IN VIEW ON EVERY FRAME IT DRAWS. While the fingers
 * move, the page draws each frame's scale without landing it, and a tree kept
 * at its old wrap would either run past the bubble (the browser breaking its
 * lines under the rails) or hang its continuation lines off a label pad as wide
 * as the old scale drew it. So each live frame (`onFeedTextScaleLiveFrame`)
 * redraws a body in view (`pageViewObserver`) from the widths its slots last
 * measured, scaled to the live scale (`PieceWidths`), and the first-line room
 * likewise: no probe, no layout read. A body that comes into view mid-pinch
 * is redrawn then. The pinch's end lands the scale, and every tree is
 * measured exactly again.
 */
function armPainter(body: BubbleBody): Painter {
  let budgetPx: number | null = null;
  let deferred = false;
  let observer: ResizeObserver | null = null;
  let inView = false;
  // What each slot keeps between draws: its drawn prose, its pieces and its
  // first-line room as last measured (`treeMeasure`).
  const keptProse = new WeakMap<HTMLElement, KeptProse>();
  const slotPieces = new WeakMap<HTMLElement, SlotPieces>();
  const roomWidths = new WeakMap<HTMLElement, MeasuredPx>();

  // The face BODY was set in when a tree was last fitted at a landed scale.
  let landedFace: string | null = null;
  // SLOT's piece widths in the face it draws in now: a new face starts them
  // again. A pinch's frame reads no style, so it goes by the face the last
  // landed paint read; the pinch's end lands the scale, and reads it again.
  const piecesIn = (slot: HTMLElement): SlotPieces => {
    if (landedFace === null || feedTextLiveScale(body.ownerDocument) === null) landedFace = faceOf(body);
    const face = JSON.stringify([landedFace, marksBasis(slot)]);
    let pieces = slotPieces.get(slot);
    if (pieces?.face !== face) {
      pieces = { face, widths: new Map(), room: PIECES_ROOM };
      slotPieces.set(slot, pieces);
    }
    return pieces;
  };

  // The room ROOM keeps in SLOT, measured off the page, or while a pinch draws
  // the scale live the room last measured, scaled to it.
  const roomIn = (slot: HTMLElement, room: FirstLineRoom): FirstLineRoom => ({
    px: (inBody) => {
      const live = feedTextLiveScale(inBody.ownerDocument);
      const kept = roomWidths.get(slot);
      if (live !== null && kept !== undefined) return scaledPx(kept, live);
      const px = room.px(inBody);
      roomWidths.set(slot, { px, scale: live ?? feedTextScaleToMeasure(inBody.ownerDocument) });
      return px;
    },
  });
  // The measure a tree in SLOT wraps by: the cap's budget, its first line
  // the slot's first-line room shorter when the tree opens the slot.
  const measureIn =
    (slot: HTMLElement): TreeMeasureOf =>
    (opensFirstLine) => {
      budgetPx ??= measureTreeWidth(body);
      const room = opensFirstLine ? slotRooms.get(slot) : undefined;
      const { face, widths } = piecesIn(slot);
      return treeMeasure(
        body,
        budgetPx,
        room === undefined ? budgetPx : firstLineBudgetPx(body, budgetPx, roomIn(slot, room)),
        slotPieceMarks.get(slot)?.mark,
        widths,
        face,
      );
    };
  const slots = (): HTMLElement[] => [
    ...queryAll<HTMLElement>(body, `[${MARKDOWN_SLOT_ATTRIBUTE}]`),
  ];
  const draw = (targets: readonly HTMLElement[]): void => {
    // A paint at a landed scale measures the first-line room afresh; a live
    // one scales the room last measured.
    const live = feedTextLiveScale(body.ownerDocument) !== null;
    for (const slot of targets) {
      if (!live) roomWidths.delete(slot);
      const kept = keptProse.get(slot) ?? new KeptProse();
      keptProse.set(slot, kept);
      const blocks = proseBlocks(sourceOf(slot), measureIn(slot), { runControl: shellRunSlots.has(slot) }, kept);
      const pieces = slotPieces.get(slot);
      if (pieces !== undefined) boundPieces(pieces, kept);
      const own = slotMarks.get(slot);
      const whole = (addedMarks.get(slot) ?? []).filter((added) => added.active()).map((added) => added.mark);
      const byLine = lineMarkedSlots.has(slot);
      drawOf(slot).draw(blocks, {
        byLine: byLine ? (own ?? NO_MARK) : undefined,
        whole: byLine || own === undefined ? whole : [own, ...whole],
        basis: marksBasis(slot),
      }, slotReveals.get(slot));
      const waiters = paintWaiters.get(slot);
      paintWaiters.delete(slot);
      for (const fn of waiters ?? []) fn();
    }
  };
  const drawsTree = (): boolean => body.querySelector(`.${TREE_CLASS}`) !== null;
  const needsWidth = (): boolean => slots().some((slot) => proseNeedsWidth(sourceOf(slot)));
  // LAID OUT MEANS THERE IS A WIDTH TO WRAP TO: the bubble has a box AND
  // its containing block has width. A bubble drawn in a column that has none
  // yet (a page shown at no width) has a box and nothing to measure, and
  // measuring it was the unmeasurable violation (2026-11-18,
  // eval-cache-torch-human); the containing block's observer paints it once
  // the column has width.
  const laidOut = (): boolean => {
    if (!body.isConnected) return false;
    const bubble = requireBubble(body);
    return bubble.getClientRects().length > 0 && containingBlockOf(cappedBoxOf(bubble)).clientWidth > 0;
  };
  const watch = (): void => {
    if (observer === null) {
      onDiscard(body, () => observer?.disconnect());
      watchView(body, (seen) => {
        inView = seen;
        if (seen) rewrapLive();
      });
    } else observer.disconnect();
    observer = observeContainingBlock(body, () => rewrap());
  };

  function paint(only?: HTMLElement): void {
    if (needsWidth() && !laidOut()) {
      deferred = true;
      log.debug("a bubble's tree waits for the bubble to be laid out", {
        operation: "bubble.body.paint-deferred",
        context: { connected: body.isConnected },
      });
      if (body.isConnected) watch();
      return;
    }
    const whole = only === undefined || deferred;
    draw(whole ? slots() : [only]);
    // Only a paint that drew is no longer owed: one that threw is tried again.
    deferred = false;
    if (body.isConnected && observer === null && drawsTree()) watch();
  }

  function rewrap(): void {
    // Not laid out (hidden, or detached): there is no width to wrap to, and
    // the observer fires again when the bubble has a box once more.
    if (!body.isConnected || (!deferred && !drawsTree()) || !laidOut()) return;
    if (deferred) {
      paint();
      return;
    }
    const next = measureTreeWidth(body);
    if (next === budgetPx) return;
    budgetPx = next;
    draw(slots());
  }

  body.onConnect(() => {
    rewrap();
    if (deferred || drawsTree()) watch();
  });

  const stopRescale = onFeedTextScaleApplied(body.ownerDocument, () => {
    if (needsWidth()) paint();
  });
  onDiscard(body, stopRescale);

  // A live frame redraws only a tree already wrapped once and in view, so it
  // never measures a budget or reads whether the bubble is laid out.
  function rewrapLive(): void {
    if (feedTextLiveScale(body.ownerDocument) === null) return;
    if (!inView || deferred || budgetPx === null || !body.isConnected || !drawsTree()) return;
    draw(slots());
  }
  onDiscard(body, onFeedTextScaleLiveFrame(body.ownerDocument, rewrapLive));

  return { paint };
}

/** What each body the page's view observer watches is told: whether it is in view. */
const viewWatches = new WeakMap<Element, (inView: boolean) => void>();

/**
 * The page's one observer of which bodies are in the viewport, for the pinch's
 * live rewrap (`armPainter`). The webview always has one, so a page without it
 * is the invariant broken.
 */
const pageViewObserver = perDocument(
  (): IntersectionObserver => {
    const Observer = pageSightObserver();
    if (Observer === null) invariant("the page has no IntersectionObserver to see which trees are in view", {});
    return new Observer(asWork("observer", "bubble-in-view", (entries: IntersectionObserverEntry[]) => {
      for (const entry of entries) viewWatches.get(entry.target)?.(entry.isIntersecting);
    }));
  },
  (observer) => observer.disconnect(),
);

/** Tell SEEN whether BODY is in the viewport each time that changes, until BODY is discarded. */
function watchView(body: HTMLElement, seen: (inView: boolean) => void): void {
  const observer = pageViewObserver(body.ownerDocument);
  viewWatches.set(body, seen);
  observer.observe(body);
  onDiscard(body, () => {
    observer.unobserve(body);
    viewWatches.delete(body);
  });
}

/**
 * Run REWRAP, handed the block, whenever the CONTAINING BLOCK of BODY's
 * bubble (the box its percentage cap resolves against) changes size: the one
 * observer of a bubble's column, for the tree painter here (which repaints
 * only when the whole-px budget moved) and the collapsed width
 * (src/feed/collapsed-width.ts). The recompute is deferred to an animation
 * frame so a burst of resizes coalesces and the caller's own reaction is not
 * re-observed inside the same delivery. The block is the bubble's parent when
 * this is called: a caller that follows a moving bubble calls it again on
 * every attach.
 */
export function observeContainingBlock(body: HTMLElement, rewrap: (containing: HTMLElement) => void): ResizeObserver {
  const Observer = pageResizeObserver(body);
  // A page with an observer has a view; naming both narrows both.
  const view = body.ownerDocument.defaultView;
  if (Observer === null || view === null) {
    unmeasurable("the page has no ResizeObserver to follow the column's width", {});
  }
  const containing = containingBlockOf(requireBubble(body));
  const atFrame = (fn: () => void): void => {
    const frame = viewFrame(view, "bubble-rewrap");
    if (frame !== undefined) frame(fn);
    else fn();
  };
  const observer = new Observer(asWork("observer", "bubble-rewrap", oncePerFrame(atFrame, () => rewrap(containing))));
  observer.observe(containing);
  return observer;
}

/** The bubble around BODY, which a drawn bubble body always has. */
function requireBubble(body: HTMLElement): HTMLElement {
  const bubble = body.closest<HTMLElement>(".bubble");
  if (bubble === null) unmeasurable("the body has no bubble around it", {});
  return bubble;
}
