/**
 * bubble-more — THE ONE has-more measurer: the "more below" affordance on a
 * COLLAPSED bubble (any kind) whose text overruns its height cap.
 *
 * FIX2 (owner ruling, 2026-09-15): the owner asked for "a signal that there's
 * more to reveal" on the response and prompt bubbles. When a bubble is collapsed
 * and its body's rendered lines actually run past the cap
 * (`hidesContentBeyondCap`), the `.bubble-scroll` box wears `has-more`; the
 * stylesheet draws a bottom fade into the bubble's own background from that class — the fade
 * ONLY, never a chevron (owner ruling, 2026-09-23). Every bubble's scroll box
 * is served (owner ruling, 2026-09-23: one measurer for every blue and purple
 * bubble) — never a tool-call section or any other capped box — which is what
 * MORE_BUBBLE_SELECTOR encodes.
 *
 * TITLE FOLDS (owner ruling, 2026-09-23): a tool card's TITLE — the command a
 * shell bubble runs, a tool call's input line, and the other title lines
 * title-fold.ts marks — is capped at one line while its fold is collapsed; it
 * wears `has-more` when it overflows that line, but draws no fade from it (its
 * clamp writes an ellipsis). It is the one other kind in MORE_KINDS; an output
 * section still never wears the affordance.
 *
 * THE ELLIPSIS (owner rulings, 2026-09-27): a bubble whose spec chooses it
 * (`data-more="ellipsis"`: a thinking bubble, an interim response) shows no
 * fade. Its collapsed body is clamped to its one line by the stylesheet,
 * which ends that line in `…` exactly when anything follows it; the measurer
 * still decides `has-more` for it, from the body's lines (see
 * `hidesContentBeyondCap`), and the class draws nothing on it.
 *
 * Nothing here draws the fade: it is pure CSS keyed on
 * `has-more` (styles.css). This module only MEASURES the overflow and toggles
 * the class, at the three moments it can change: on draw and on width re-wrap
 * (the page's one `ResizeObserver`, `installHasMore`, which also catches a
 * viewport change moving the 50vh cap), and on expand/collapse (a synchronous
 * refresh driven from the expand toggle, since a short-window expand leaves the
 * box the same height and so fires no resize).
 *
 * PERFORMANCE: EVERY BOX OF THE PAGE IS MEASURED IN ONE PASS. A box is
 * cleared, measured, fitted and measured again, and each measurement after a
 * write lays the page out. Done box by box, each from an observer of its own,
 * a page of 41 to 58 boxes made 97 to 136 such measurements as it opened, 42
 * to 269ms between its rows and its first frame (three served pages in a
 * WKWebView, 2026-12-23). So the boxes share one observer, which hands over all
 * that resized at once; the pass (`refreshAllHasMore`) does all its writes
 * together and all its reads together; and a box that stands as it was last
 * measured is not measured again (`Stand`).
 */
import { BUBBLE_BODY_CLASS } from "../bubble/body.js";
import { EXPANDED_CLASS } from "../expand.js";
import { pageMutationObserver, pageResizeObserver } from "../dom.js";
import { createLogger } from "../log.js";
import { perDocument } from "../per-document.js";
import { clearCollapsedWidth, collapsedWidthOf, measureCollapsedWidth, wearCollapsedWidth } from "./collapsed-width.js";
import { clearEllipsisTrim, measureEllipsisTrim, wearEllipsisTrim } from "./ellipsis-trim.js";
import { forgetLine, lineStands, rememberLine } from "./line-stands.js";
import { onDiscard } from "./ticking.js";
import { asWork } from "../work-ledger.js";

const log = createLogger("webapp.feed.bubble-more");

/** The class the stylesheet turns into the bottom fade. */
export const HAS_MORE_CLASS = "has-more";

/**
 * The attribute a capped bubble states its MORE SIGNAL on, and its two values:
 * the shared bottom fade, or the one-line ellipsis (what each looks like:
 * src/bubble/draw.ts). Declared HERE, beside the measurer that reads it, because
 * draw.ts reaches this module through bubble-scroll.ts and the reverse import
 * would be a module cycle; draw.ts re-exports them.
 */
export const BUBBLE_MORE_ATTRIBUTE = "data-more";
export const BUBBLE_MORE_FADE = "fade";
export const BUBBLE_MORE_ELLIPSIS = "ellipsis";

/**
 * The bubble scroll boxes the "more below" affordance serves: EVERY bubble's
 * (src/bubble/draw.ts builds them all, and only it builds a `.bubble`), so a
 * response, a prompt, a peer message, a held prompt, a compaction summary and
 * an agentic card all fade the same way. A tool-call section is not a
 * `.bubble` and can never match it.
 *
 * The class name here is the LITERAL of `BUBBLE_SCROLL_CLASS` (bubble-scroll.ts)
 * rather than an import of it: bubble-scroll.ts imports `installHasMore` from
 * this module, and importing the constant back would form a module cycle that
 * reads the const in its temporal dead zone. bubble-more.test.ts holds this
 * literal to the exported constant so the two cannot drift.
 */
export const MORE_BUBBLE_SELECTOR = ".bubble > .bubble-scroll";

/**
 * The class every TITLE fold wears (title-fold.ts): a tool card's title line —
 * the command a shell runs, a tool call's input line, a skill's invocation, a
 * hook's headline, a subagent's description — capped at one line while its
 * fold is collapsed. Declared HERE rather than in title-fold.ts because the
 * measurer must know every kind it serves, and title-fold.ts imports the
 * measurer; the reverse import would be a module cycle.
 */
export const TITLE_FOLD_CLASS = "title-fold";

/**
 * A title fold that is its OWN fold, for a card with no card-level fold to
 * defer to (a hook card, a skill card that is not loaded). It is a
 * CAPPED_CLASSES entry in expand.ts, so the feed-wide click toggles `.expanded`
 * on the title itself; title-fold.test.ts holds the two literals together.
 */
export const TITLE_FOLD_STANDALONE_CLASS = "title-fold-standalone";

/**
 * When a title fold's FOLD is open — whichever fold owns it: the title itself
 * (a standalone title), the tool-call/skill card it sits in (`.tool-fold`,
 * toggled by expand.ts), or the bubble whose head it heads (`.bubble-fold`,
 * toggled by bubble.ts). The stylesheet lifts the one-line cap on exactly this
 * selector list, and styles.test.ts holds the two to each other.
 *
 * Child combinators on the bubble arm keep an OPEN bubble from lifting the cap
 * on the titles of the cards inside its sub-feed; a `.tool-fold` card holds no
 * other card, so its descendant combinator reaches only its own titles.
 */
export const TITLE_FOLD_OPEN_SELECTOR = [
  `.${TITLE_FOLD_CLASS}.${EXPANDED_CLASS}`,
  `.tool-fold.${EXPANDED_CLASS} .${TITLE_FOLD_CLASS}`,
  `.bubble-fold[data-expanded="true"] > .bubble-head .${TITLE_FOLD_CLASS}`,
].join(", ");

/** True when a title's text is taller than its one-line clamp can show. */
export function overflowsCap(box: { scrollHeight: number; clientHeight: number }): boolean {
  return box.scrollHeight > box.clientHeight;
}

/** The class of the one bubble body (src/bubble/body.ts), as its box holds it. */
const BODY_SELECTOR = `:scope > .${BUBBLE_BODY_CLASS}`;

/** The operation a has-more measurement that cannot be taken is recorded under. */
export const HAS_MORE_UNMEASURABLE = "feed.has-more.unmeasurable";

/**
 * True when a bubble's scroll box ACTUALLY HIDES CONTENT: its body — the
 * rendered lines — is taller than the box shows at its collapsed cap
 * (`--bubble-cap-lines` lines, or the 50vh ceiling, whichever is less).
 *
 * STRUCTURAL, NOT A PIXEL READING (owner ruling, 2026-09-23). This used to be
 * the box's own `scrollHeight > clientHeight`, and `scrollHeight` is the box's
 * SCROLLABLE OVERFLOW: every descendant's border box, not only its lines. The
 * response's usage corner (since retired: the footer shows a hovered
 * response's usage) floated inside the box with a `0.4rem` vertical padding
 * cancelled by `-0.4rem` margins — a hit area that is cancelled in LAYOUT (its
 * margin box is one line) but not in the overflow, so its border box hung
 * `0.4rem` above the box's top and `0.4rem` below its first line. On a one-line answer ("?") that bottom edge sat a few
 * px below the body's one line, `scrollHeight` beat `clientHeight`, and a
 * bubble with nothing hidden drew "more below". The body holds exactly the
 * rendered lines and nothing floated beside them, so the comparison is lines
 * against the cap: a bubble at or under its cap never wears the fade, whatever
 * decoration its box carries.
 *
 * THE ELLIPSIS CLAMPS THE BODY ITSELF. On a bubble in the ellipsis mode the
 * collapsed body is the line clamp's container, so its own box ends at its
 * one line whatever it holds, and its `offsetHeight` can no longer say what
 * it hides. Its rendered lines are then its `scrollHeight`: the lines past the
 * clamp are still laid out, only clipped, and the body holds nothing but those
 * lines (a copy control sits in the box, beside it, never in it).
 *
 * A REPLY'S QUOTE NEVER COUNTS (owner ruling, 2026-10-14). The collapsed
 * bubble does not draw a quote at all (src/bubble/quote.ts), so the body's
 * lines are the person's words alone, and the fade reads them as though no
 * quote were there: a one-line reply to a long quote shows its line unfaded.
 *
 * A bubble box with no body is not a bubble this app drew: an invariant
 * violation, recorded once and thrown, never read as "nothing hidden".
 */
export function hidesContentBeyondCap(box: HTMLElement): boolean {
  return renderedLinesHeight(box, requireBody(box)) > box.clientHeight;
}

/** The body BOX, a bubble's scroll box, holds; its absence is the invariant violation above. */
function requireBody(box: HTMLElement): HTMLElement {
  const body = box.querySelector<HTMLElement>(BODY_SELECTOR);
  if (body === null) {
    log.error("a bubble's has-more cannot be measured: its scroll box holds no body", {
      operation: HAS_MORE_UNMEASURABLE,
      context: { box: box.className, children: box.childElementCount },
    });
    throw new Error("has-more unmeasurable: the bubble's scroll box holds no body");
  }
  return body;
}

/** The height of BODY's rendered lines, clamped or not (see `hidesContentBeyondCap`). */
function renderedLinesHeight(box: HTMLElement, body: HTMLElement): number {
  return isEllipsisBox(box) ? body.scrollHeight : body.offsetHeight;
}

/** Whether BOX is the box of a bubble in the ellipsis mode, whose body is its clamp. */
function isEllipsisBox(box: HTMLElement): boolean {
  return box.parentElement?.getAttribute(BUBBLE_MORE_ATTRIBUTE) === BUBBLE_MORE_ELLIPSIS;
}

/**
 * How many lines CLAMP, of an ellipsis bubble's BOX or a title fold, shows:
 * the bubble's cap, and one for a title fold. Its `…` is trimmed
 * (ellipsis-trim.ts) on a one-line clamp alone.
 */
function clampLines(box: HTMLElement): number {
  if (!isEllipsisBox(box)) return 1;
  const cap = box.parentElement?.getAttribute("data-cap-lines");
  const lines = Number(cap);
  if (!Number.isInteger(lines) || lines < 1) {
    log.error("an ellipsis bubble states no line count: its clamp cannot be measured", {
      operation: "feed.bubble-more.no-line-count",
      context: { box: box.className, cap },
    });
    throw new Error(`has-more unmeasurable: the ellipsis bubble's cap is ${cap}`);
  }
  return lines;
}

/**
 * One kind of box the affordance serves: the selector a box is recognized by,
 * when that box's FOLD is open, and whether it hides content. The affordance
 * only ever points at content a collapsed fold is hiding, so each kind states
 * whose fold it reads and what it measures.
 */
interface MoreKind {
  readonly selector: string;
  isOpen(box: HTMLElement): boolean;
  hidesContent(box: HTMLElement): boolean;
  /**
   * The element whose line clamp writes the box's `…`, whose shown lines are
   * remembered (line-stands.ts) and, on one line, whose ellipsis
   * ellipsis-trim.ts places; null for a box that draws no `…` (a fade bubble).
   */
  clamp(box: HTMLElement): HTMLElement | null;
  /**
   * Whether a collapsed box of this kind is as wide as the lines it shows
   * (collapsed-width.ts): a bubble is, a title fold spans its card.
   */
  readonly fitsWidth: boolean;
}

/**
 * Every kind of box that may wear `has-more`, and nothing else. A bubble's
 * scroll box is its own fold (open when it is `.expanded`) and measures its
 * body's lines against its cap; a title fold measures its clamped text.
 */
const MORE_KINDS: readonly MoreKind[] = [
  {
    selector: MORE_BUBBLE_SELECTOR,
    isOpen: (box) => box.classList.contains(EXPANDED_CLASS),
    hidesContent: hidesContentBeyondCap,
    clamp: (box) => (isEllipsisBox(box) ? box.querySelector<HTMLElement>(BODY_SELECTOR) : null),
    fitsWidth: true,
  },
  {
    selector: `.${TITLE_FOLD_CLASS}`,
    isOpen: (box) => box.matches(TITLE_FOLD_OPEN_SELECTOR),
    hidesContent: overflowsCap,
    clamp: (box) => box,
    fitsWidth: false,
  },
];

/** The kind BOX is, or undefined for a box the affordance does not serve. */
function kindOf(box: HTMLElement): MoreKind | undefined {
  return MORE_KINDS.find((k) => box.matches(k.selector));
}

/**
 * True when the box should wear `has-more`: it is one of the kinds the
 * affordance serves, its fold is COLLAPSED, and it hides content. An open fold
 * never shows it (the whole content is reachable), and a box that fits its cap
 * has nothing below the fold to point at.
 */
export function shouldShowMore(box: HTMLElement): boolean {
  const kind = kindOf(box);
  return kind !== undefined && !kind.isOpen(box) && kind.hidesContent(box);
}

/**
 * Whether BOX is known to hide text: collapsed, and found hiding some when it
 * was last measured (`refreshAllHasMore`). It lays nothing out.
 */
export function standsFull(box: HTMLElement): boolean {
  return box.classList.contains(HAS_MORE_CLASS) && kindOf(box)?.isOpen(box) === false;
}

/** One box on its way through a pass of the measurer. */
interface Measuring {
  readonly box: HTMLElement;
  readonly kind: MoreKind;
  /** The clamp whose `…` is placed, or null. */
  readonly clamp: HTMLElement | null;
  /** The width it wore before the pass cleared it. */
  readonly fitted: string;
  /** Whether it hides content, once measured. */
  more: boolean;
  /** The width measured for it, or null for its natural one. */
  width: number | null;
  /** The trim measured for its clamp, px. */
  trim: number;
}

/**
 * HOW A BOX STOOD WHEN IT WAS LAST MEASURED: every size its measurement
 * depends on, and its fold. A box that stands so still has nothing new to
 * measure, and most reports are of such a box: the pass's own fit resizes it,
 * and its column reports its width once as the box is drawn.
 */
interface Stand {
  readonly open: boolean;
  readonly sizes: readonly number[];
}

const stands = new WeakMap<HTMLElement, Stand>();

/** How BOX, of KIND, stands now (a layout read). */
function standOf(box: HTMLElement, kind: MoreKind): Stand {
  const shown = box.getBoundingClientRect();
  const sizes = [shown.width, shown.height, box.clientHeight, box.scrollHeight];
  if (kind.fitsWidth) {
    const body = requireBody(box);
    const lines = body.getBoundingClientRect();
    sizes.push(lines.width, lines.height, body.scrollHeight);
    // The column its bubble stands in caps a fitted box, which does not
    // resize when the column does (collapsed-width.ts). A box not yet in one
    // has no column to change.
    const column = box.parentElement?.parentElement;
    if (column !== null && column !== undefined) sizes.push(column.getBoundingClientRect().width);
  }
  return { open: kind.isOpen(box), sizes };
}

/** Whether BOX stands as it did when it was last measured. */
function standsAsMeasured(box: HTMLElement): boolean {
  const last = stands.get(box);
  const kind = kindOf(box);
  if (last === undefined || kind === undefined) return false;
  const now = standOf(box, kind);
  return (
    now.open === last.open && now.sizes.length === last.sizes.length && now.sizes.every((size, i) => size === last.sizes[i])
  );
}

/**
 * Add or drop `has-more` on each of BOXES to match its current overflow and
 * state, fit a collapsed bubble's width to the lines it shows
 * (collapsed-width.ts), and place a clamp's `…` (ellipsis-trim.ts).
 *
 * The clamp's trim and the bubble's width are cleared BEFORE the overflow is
 * measured, since each narrows the lines and a stale one could make text that
 * now fits read as overflowing. Each is put back only on a collapsed box that
 * hides content: the width first, since the `…` is placed on the line the
 * fitted box lays out.
 *
 * EACH STEP RUNS OVER EVERY BOX BEFORE THE NEXT, so the page is laid out once
 * for all the reads of a step, never once a box. A box that cannot be measured
 * leaves the pass, which finishes the others and then fails with its cause.
 */
export function refreshAllHasMore(boxes: Iterable<HTMLElement>): void {
  failWith(measureAll(boxes));
}

/** Fail with the one cause in FAILURES, or with all of them; nothing when there is none. */
function failWith(failures: readonly unknown[]): void {
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) throw new AggregateError(failures, `has-more: ${failures.length} boxes cannot be measured`);
}

/** The pass of `refreshAllHasMore`, answering the cause of each box it could not measure. */
function measureAll(boxes: Iterable<HTMLElement>): unknown[] {
  const failures: unknown[] = [];
  let pass: Measuring[] = [];
  const step = (run: (m: Measuring) => void): void => {
    pass = pass.filter((m) => {
      try {
        run(m);
        return true;
      } catch (cause) {
        stands.delete(m.box);
        if (m.clamp !== null) forgetLine(m.clamp);
        failures.push(cause);
        return false;
      }
    });
  };
  for (const box of boxes) {
    const kind = kindOf(box);
    if (kind === undefined) box.classList.remove(HAS_MORE_CLASS);
    else pass.push({ box, kind, clamp: kind.clamp(box), fitted: collapsedWidthOf(box), more: false, width: null, trim: 0 });
  }
  reclamp(pass);
  // WRITE: off with what the last pass put on.
  step(({ box, kind, clamp }) => {
    if (clamp !== null) {
      forgetLine(clamp);
      clearEllipsisTrim(clamp);
    }
    if (kind.fitsWidth) clearCollapsedWidth(box);
  });
  // READ: what each box hides, and the width its lines need.
  step((m) => {
    m.more = !m.kind.isOpen(m.box) && m.kind.hidesContent(m.box);
    if (m.more && m.kind.fitsWidth) {
      m.width = measureCollapsedWidth(m.box, requireBody(m.box), isEllipsisBox(m.box), m.fitted);
    }
  });
  // WRITE: the signal and the fit.
  step(({ box, more, width }) => {
    box.classList.toggle(HAS_MORE_CLASS, more);
    wearCollapsedWidth(box, width);
  });
  // READ: where each clamp's `…` falls on its fitted line, and what of its text
  // decides that line (line-stands.ts).
  step((m) => {
    if (!m.more || m.clamp === null) return;
    const { trim, shown } = measureEllipsisTrim(m.clamp, clampLines(m.box));
    m.trim = trim;
    rememberLine(m.clamp, shown, !m.kind.fitsWidth || m.width !== null);
  });
  // WRITE: the trims.
  step(({ clamp, trim }) => {
    if (clamp !== null) wearEllipsisTrim(clamp, trim);
  });
  // READ: how each box stands, on the layout the frame draws.
  step(({ box, kind }) => stands.set(box, standOf(box, kind)));
  return failures;
}

/** Worn by a clamp for the one layout `reclamp` lifts it in (styles.css). */
const CLAMP_LIFTED_ATTRIBUTE = "data-clamp-lifted";

/**
 * MAKE THE ENGINE CLAMP AGAIN, for each clamp of PASS holding a hard break.
 * WebKit keeps its old line count when text after a `<br>` grows in place (a
 * type-out, a streamed push), so a clamp showed a line past its cap (measured
 * in WebKit, 2026-12-27). Its clamp is lifted and put back around one layout,
 * which all of them share; the lift itself is the stylesheet's, keyed on
 * CLAMP_LIFTED_ATTRIBUTE. The resize observer runs this before the frame
 * paints (the body grew).
 */
function reclamp(pass: readonly Measuring[]): void {
  const broken = pass.flatMap((m) => (m.clamp !== null && m.clamp.querySelector("br") !== null ? [m.clamp] : []));
  if (broken.length === 0) return;
  for (const clamp of broken) clamp.setAttribute(CLAMP_LIFTED_ATTRIBUTE, "");
  void broken[0].offsetHeight;
  for (const clamp of broken) clamp.removeAttribute(CLAMP_LIFTED_ATTRIBUTE);
}

/** `refreshAllHasMore` of one box: a fold's toggle, which draws its own section alone. */
export function refreshHasMore(box: HTMLElement): void {
  refreshAllHasMore([box]);
}

/** The content a bubble's scroll box holds: its body, never the corner beside it. */
export function bubbleBodyOf(scroll: HTMLElement): Element | null {
  return scroll.querySelector(BODY_SELECTOR);
}

/** One box kept in step for its life (`installHasMore`). */
interface Followed {
  readonly box: HTMLElement;
  /** What runs before each of its measurements, on a box that states one. */
  readonly beforeMeasure: ((box: HTMLElement) => void) | undefined;
}

/** The boxes one page follows, and the observer they share. */
interface Follower {
  readonly observer: ResizeObserver;
  /** Whose size each watched element's is: a box's own, or its body's. */
  readonly watched: Map<Element, Followed>;
}

/** PAGE's one follower, or null on a page that cannot tell a resize. */
const followerOf = perDocument(
  (doc): Follower | null => {
    const Observer = pageResizeObserver(doc.documentElement);
    if (Observer === null) return null;
    const watched = new Map<Element, Followed>();
    const observer = new Observer(asWork("observer", "bubble-more-resize", (entries: ResizeObserverEntry[]) => {
      const reported = new Set<Followed>();
      for (const { target } of entries) {
        // An element let go since its size was gathered is nobody's.
        const followed = watched.get(target);
        if (followed !== undefined) reported.add(followed);
      }
      const due: HTMLElement[] = [];
      const failures: unknown[] = [];
      for (const { box, beforeMeasure } of reported) {
        // One box's failure costs no other box of the frame its measurement.
        try {
          if (standsAsMeasured(box)) continue;
          beforeMeasure?.(box);
          due.push(box);
        } catch (cause) {
          stands.delete(box);
          failures.push(cause);
        }
      }
      failWith([...failures, ...measureAll(due)]);
    }));
    return { observer, watched };
  },
  (follower) => follower?.observer.disconnect(),
);

/** Watch EL's size for FOLLOWED, reporting it afresh in this frame's resize step. */
function watch({ observer, watched }: Follower, el: Element, followed: Followed): void {
  watched.set(el, followed);
  // An observer reports what it has just begun to watch, and WebKit takes no
  // second `observe` of an element it already watches for a new beginning.
  observer.unobserve(el);
  observer.observe(el);
}

/** Let EL go, unless another box has taken it since. */
function unwatch({ observer, watched }: Follower, el: Element, followed: Followed): void {
  if (watched.get(el) !== followed) return;
  watched.delete(el);
  observer.unobserve(el);
}

/**
 * Ask the page for BOX's report again, so it is measured with every other box
 * of this frame if it no longer stands as measured. A box nobody follows
 * (discarded, or on a page with no observer) has none to give.
 */
export function reportHasMore(box: HTMLElement): void {
  const follower = followerOf(box.ownerDocument);
  const followed = follower?.watched.get(box);
  if (follower === null || followed === undefined) return;
  watch(follower, box, followed);
}

/** How a box is kept in step (`installHasMore`). */
export interface HasMoreOptions {
  /** Run before each measurement of the box (title-fold.ts's orphan check). */
  readonly beforeMeasure?: (box: HTMLElement) => void;
  /**
   * The child whose growth moves the answer, the first unless stated. A
   * bubble's box passes `bubbleBodyOf`, since a bubble's copy control sits
   * BEFORE its body and a first-child reading followed the corner instead, so a
   * body growing past a cap the box had already reached was never re-measured.
   */
  readonly content?: (box: HTMLElement) => Element | null;
}

/**
 * Keep SCROLL's `has-more` in step with its size for the life of the box. The
 * page's one `ResizeObserver` watches the box (its `clientHeight` — the cap
 * moving under a viewport change or an expand/collapse) and its body (its
 * `scrollHeight` — the prose growing or re-wrapping), refreshing on either,
 * between a frame's layout and its paint. The box is let go with the bubble
 * through `onDiscard`/`stopTicking` (ticking.ts), so no box is watched past its
 * own life. A host with no `ResizeObserver` simply never auto-refreshes; the
 * expand toggle's synchronous refresh still keeps it correct across a click.
 */
export function installHasMore(scroll: HTMLElement, options: HasMoreOptions = {}): void {
  const follower = followerOf(scroll.ownerDocument);
  if (follower === null) return;
  const content = options.content ?? ((box: HTMLElement) => box.firstElementChild);
  const followed: Followed = { box: scroll, beforeMeasure: options.beforeMeasure };
  watch(follower, scroll, followed);
  // THE BODY IS FOLLOWED, NOT CAPTURED: a redraw that keeps the box a reader
  // is scrolled inside hands it a new body (keep-scroll.ts), and the observer
  // must measure the body the box now holds rather than the one it was built
  // with.
  let body = content(scroll);
  if (body !== null) watch(follower, body, followed);
  /**
   * Measure the box this frame, however it stands: what it holds has changed.
   *
   * A CLAMP'S TEXT IS NEVER REWRITTEN INSIDE A `ResizeObserver` CALLBACK. The
   * measurement asked for here comes with this frame's resize reports, so text
   * rewritten while they are delivered is measured in the next frame's, and
   * would be painted for one frame with the trim of the text it replaced.
   */
  const changed = (): void => {
    stands.delete(scroll);
    watch(follower, scroll, followed);
  };
  const retarget = (): void => {
    const next = content(scroll);
    if (next === body) return;
    if (body !== null) unwatch(follower, body, followed);
    body = next;
    if (body !== null) watch(follower, body, followed);
    changed();
  };
  // A box that writes a `…` also follows its TEXT: the type-out and the body
  // painter rewrite a clamp's text without resizing it, and the `…`'s place
  // moves with the text. A fade bubble's text is not followed, so a
  // streaming response re-measures only on resize, as before.
  //
  // ONLY THE CLAMP'S OWN TEXT MOVES THE `…`. A change elsewhere in the box
  // (a ticking age, rewritten every second) leaves the
  // clamp's line as it was, and re-measuring it a character at a time on
  // every tick of every bubble was the largest share of an idle page's
  // callback time (busy-probe census, 2026-10-16). A size change elsewhere
  // reaches the ResizeObserver above.
  const mutated = (records: readonly MutationRecord[]): void => {
    retarget();
    const kind = kindOf(scroll);
    const clamp = kind?.clamp(scroll) ?? null;
    if (kind === undefined || clamp === null || !records.some((record) => clamp.contains(record.target))) return;
    // TEXT PAST THE LINE LEAVES THE LINE ALONE (line-stands.ts): a thinking
    // bubble whose one line is full takes every later push without measuring.
    if (kind.isOpen(scroll) || !lineStands(clamp)) changed();
  };
  const children = pageMutationObserver(scroll.ownerDocument, asWork("observer", "bubble-more-text", mutated));
  children.observe(scroll, { childList: true, subtree: true, characterData: true });
  onDiscard(scroll, () => {
    unwatch(follower, scroll, followed);
    if (body !== null) unwatch(follower, body, followed);
    children.disconnect();
  });
}
