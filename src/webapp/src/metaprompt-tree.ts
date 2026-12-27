/**
 * Metaprompt TLDR-tree wrapping.
 *
 * The metaprompt renders final responses as a numbered Unicode tree
 * (├──/└──/│ connectors plus dotted labels like `2.1`, root nodes
 * emoji-prefixed). The tree arrives UNWRAPPED — one physical line per branch —
 * and this module wraps every branch too wide for the live column limit onto
 * continuation lines, so no line exceeds the width the bubble can show and the
 * tree fills its bubble and re-flows on resize.
 *
 * THIS MODULE WRAPS; IT DOES NOT PARSE. Every tree reaches it already parsed
 * by the daemon, as a frontend.v1.ProseTree: a flat list of nodes, each naming
 * its parent, with its label, its text and any code under it. This module lays
 * that graph out as rows (layoutTree), synthesizing each row's rails from the
 * node's ancestors, and what is left here is the width model and the wrapper.
 *
 * THE WRAP ENGINE IS A ONE-TO-ONE PORT of the daemon's former wrapper
 * (`treefmt`, since deleted): the same packer, the same width model, the same
 * idempotence, the same error surface (its parser is now the daemon's). The
 * wrapping used to run in the daemon at a fixed 105 columns; it runs HERE now,
 * at the live width the bubble measures, because the daemon cannot know how
 * many characters fit a given pixel width and so cannot re-flow on resize.
 * This is the only implementation. Each ported function carries the name it
 * had there.
 *
 * A wrapped branch's continuation lines
 *
 *   - start at the column where the branch text starts, so the wrapped
 *     remainder reads as a hanging indent under its own branch, and
 *   - carry the vertical connectors of every sibling branch the wrap now
 *     bisects (`├── ` becomes `│   `, `└── ` becomes four spaces), and hold
 *     open the connector column of the branch's own children when any are
 *     rendered beneath the wrap, so the tree's vertical rules stay unbroken.
 *
 * The rails are therefore REAL characters the wrapper emits, not rails a
 * renderer repaints: the continuation prefix is `│   ` / spaces text.
 *
 * ONLY THE RAILS ARE MONOSPACE (owner ruling, 2026-10-26). A drawn line's
 * connectors (`TREE_RAILS_CLASS`) are set in the monospace rail face, so every
 * rail segment is the same width and the vertical rules line up; its label
 * and text are set in the bubble's own proportional face. A continuation
 * line's label columns are one pad (`TREE_LABEL_PAD_CLASS`) exactly as wide as
 * the head line's drawn label, so the remainder hangs under its own text.
 *
 * A LINE IS WRAPPED BY THE WIDTH IT DRAWS. The wrapper is handed a
 * `TreeMeasure`: a budget and a measurer, in one unit. The daemon's own width
 * model is `columnMeasure` (rendered columns: HTML tags contribute nothing,
 * HTML entities count as the single character they denote, and emoji count as
 * two). The bubble hands a measure that reads each piece's drawn width off the
 * page in px (bubble/body.ts `treeMeasure`), because a proportional face has
 * no columns. Inline elements are atomic, so a wrap never lands between a tag
 * and its text; an element too long to fit alone is split with its tags
 * closed at the end of one line and reopened at the start of the next.
 *
 * A double-width character (an emoji above all) is drawn inside a
 * `WIDE_CHAR_CLASS` box the stylesheet sizes to exactly `2ch`, and measured
 * as drawn, box included.
 *
 * THERE IS NO DEFAULT WIDTH. The caller measures the budget; a budget that is
 * not a positive whole number is refused loudly, never replaced by a guess.
 */

import { codeBlockHtml, type CodeBlockOptions } from "./code-block.js";
import { escapeHtml } from "./highlight.js";
import { createLogger, type LogMessage } from "./log.js";
import type { ProseTree, ProseTreeCode } from "../../../proto/gen/ts/frontend/v1/prose_pb";

const log = createLogger("webapp.metaprompt-tree");

/**
 * The class of the inline box every double-width character of a tree line is
 * drawn in. The stylesheet makes it exactly `2ch` wide in the tree's own font,
 * which is the two columns `charWidth` counts it as.
 */
export const WIDE_CHAR_CLASS = "mp-wide";

// The two characters the inline-code scanner (scanCode) reads.
const CH_BACKTICK = 0x60;
const CH_BACKSLASH = 0x5c;

// ---------------------------------------------------------------------------
// Rendered width (treefmt: StripTags / charWidth / textWidth / VisibleWidth)
// ---------------------------------------------------------------------------

const TAG_RE = /<[^>]*>/;
const TAG_NAME_RE = /^<\/?\s*([A-Za-z][A-Za-z0-9]*)/;

const VARIATION_SELECTOR_16 = "️";
const ZERO_WIDTH_JOINER = "‍";

const voidTags = new Set([
  "br",
  "hr",
  "img",
  "wbr",
  "input",
  "meta",
  "link",
]);

// A code point that occupies no column of its own: a combining mark or a
// format character (charWidth's Mn/Me/Cf test). The zero-width joiner is Cf and
// so is covered here too.
const ZERO_WIDTH_RE = /^(?:\p{Mn}|\p{Me}|\p{Cf})$/u;

// East Asian Wide (W) and Fullwidth (F) ranges, the code points x/text/width
// reports as two columns. Ambiguous (box drawing 2500–257F included) and
// Narrow stay single-width, so the tree's own connectors count as one column
// each. Emoji live in the astral pictographic ranges and count as two.
const WIDE_RANGES: ReadonlyArray<readonly [number, number]> = [
  [0x1100, 0x115f],
  [0x231a, 0x231b],
  [0x2329, 0x232a],
  [0x23e9, 0x23ec],
  [0x23f0, 0x23f0],
  [0x23f3, 0x23f3],
  [0x25fd, 0x25fe],
  [0x2614, 0x2615],
  [0x2648, 0x2653],
  [0x267f, 0x267f],
  [0x2693, 0x2693],
  [0x26a1, 0x26a1],
  [0x26aa, 0x26ab],
  [0x26bd, 0x26be],
  [0x26c4, 0x26c5],
  [0x26ce, 0x26ce],
  [0x26d4, 0x26d4],
  [0x26ea, 0x26ea],
  [0x26f2, 0x26f3],
  [0x26f5, 0x26f5],
  [0x26fa, 0x26fa],
  [0x26fd, 0x26fd],
  [0x2705, 0x2705],
  [0x270a, 0x270b],
  [0x2728, 0x2728],
  [0x274c, 0x274c],
  [0x274e, 0x274e],
  [0x2753, 0x2755],
  [0x2757, 0x2757],
  [0x2795, 0x2797],
  [0x27b0, 0x27b0],
  [0x27bf, 0x27bf],
  [0x2b1b, 0x2b1c],
  [0x2b50, 0x2b50],
  [0x2b55, 0x2b55],
  [0x2e80, 0x303e],
  [0x3041, 0x33ff],
  [0x3400, 0x4dbf],
  [0x4e00, 0x9fff],
  [0xa000, 0xa4cf],
  [0xa960, 0xa97f],
  [0xac00, 0xd7a3],
  [0xf900, 0xfaff],
  [0xfe10, 0xfe19],
  [0xfe30, 0xfe6f],
  [0xff00, 0xff60],
  [0xffe0, 0xffe6],
  [0x1b000, 0x1b001],
  [0x1f004, 0x1f004],
  [0x1f0cf, 0x1f0cf],
  [0x1f18e, 0x1f18e],
  [0x1f191, 0x1f19a],
  [0x1f200, 0x1f251],
  [0x1f300, 0x1f64f],
  [0x1f680, 0x1f6ff],
  [0x1f900, 0x1f9ff],
  [0x1fa70, 0x1faff],
  [0x20000, 0x3fffd],
];

function isWideCodePoint(cp: number): boolean {
  for (const [lo, hi] of WIDE_RANGES) {
    if (cp < lo) return false;
    if (cp <= hi) return true;
  }
  return false;
}

/** decode_entities: the HTML entities the width model must count as one char. */
const NAMED_ENTITIES: Readonly<Record<string, string>> = {
  amp: "&",
  lt: "<",
  gt: ">",
  quot: '"',
  apos: "'",
  nbsp: " ",
};

function decodeEntities(text: string): string {
  return text.replace(/&(#x?[0-9a-fA-F]+|[a-zA-Z][a-zA-Z0-9]*);/g, (whole, body: string) => {
    if (body[0] === "#") {
      const cp =
        body[1] === "x" || body[1] === "X"
          ? Number.parseInt(body.slice(2), 16)
          : Number.parseInt(body.slice(1), 10);
      if (!Number.isFinite(cp) || cp < 0 || cp > 0x10ffff) return whole;
      try {
        return String.fromCodePoint(cp);
      } catch {
        return whole;
      }
    }
    const named = NAMED_ENTITIES[body];
    return named ?? whole;
  });
}

/** strip_tags: raw with HTML tags removed and entities decoded. */
export function stripTags(raw: string): string {
  return decodeEntities(raw.replace(new RegExp(TAG_RE.source, "g"), ""));
}

/**
 * char_width: the columns CHAR occupies. A character carrying the emoji
 * variation selector renders as an emoji and takes two columns; the selector
 * itself, combining marks and format characters take none.
 */
function charWidth(char: string, followedByVS16: boolean): number {
  if (char === ZERO_WIDTH_JOINER || ZERO_WIDTH_RE.test(char)) return 0;
  if (followedByVS16) return 2;
  return isWideCodePoint(char.codePointAt(0) ?? 0) ? 2 : 1;
}

/**
 * The characters that may not be one column wide: everything from U+0300, the
 * first combining mark (wide characters start at U+1100, and an emoji beyond
 * the plane is two surrogates, both in the range), and the soft hyphen. Nearly
 * every piece of a tree holds none, and its width is then its length.
 */
const UNEVEN_WIDTH_RE = /[\u0300-\uffff\u00ad]/;

/** text_width: the rendered column width of already-decoded text, as a tree draws it. */
export function textWidth(text: string): number {
  if (!UNEVEN_WIDTH_RE.test(text)) return text.length;
  const chars = [...text];
  let total = 0;
  for (let i = 0; i < chars.length; i++) {
    const next = i + 1 < chars.length ? chars[i + 1] : "";
    total += charWidth(chars[i], next === VARIATION_SELECTOR_16);
  }
  return total;
}

/** visible_width: the rendered column width of RAW, which may contain markup. */
export function visibleWidth(raw: string): number {
  return textWidth(stripTags(raw));
}

// ---------------------------------------------------------------------------
// The measure a tree is wrapped by
// ---------------------------------------------------------------------------

/** What one measured piece of a drawn line is: its rails, or its text (a label, a body piece). */
export type TreeMeasureKind = "rails" | "text";

/** One piece of a drawn line to measure: its kind and its HTML, as drawn. */
export interface TreeMeasureItem {
  readonly kind: TreeMeasureKind;
  readonly html: string;
}

/**
 * The width model a tree is wrapped by: the room a line has, and the drawn
 * width of any piece of a line, both in UNIT.
 *
 * `widths` IS ASKED FOR AS FEW PIECES, IN AS FEW CALLS, AS THE WRAP NEEDS,
 * since a measure that reads a layout pays one a call: every word and element
 * of a drawn tree in one call, and in a second or third only the words of an
 * element, and the characters of a word, too wide for a line of their own.
 */
export interface TreeMeasure {
  /** The CSS unit every width is in: columns (`ch`) or a drawn layout's `px`. */
  readonly unit: "ch" | "px";
  /** The room a line has, in UNIT: a positive whole number. */
  readonly budget: number;
  /**
   * The room the tree's FIRST drawn line has, in UNIT: a positive whole number
   * no larger than `budget`. It is smaller when the tree opens a bubble whose
   * copy control sits at the end of that line (src/bubble/copy-room.ts), and
   * `budget` everywhere else.
   */
  readonly firstLineBudget: number;
  /**
   * EVERYTHING A WIDTH DEPENDS ON BEYOND ITS PIECE, spelled out: two measures
   * with one basis answer every piece the same width. A kept layout is found by
   * it (`TreeLayouts`), so a width that could move without its basis moving is
   * a stale line on the page.
   */
  readonly basis: string;
  /**
   * How many times wider than now a piece may come to draw without being asked
   * for again (a pinch scales the widths it holds), at least 1: a piece that
   * would then be too wide for its line has its parts measured now.
   */
  readonly reach: number;
  /** Each of ITEMS' drawn width, in UNIT, in order. */
  widths(items: readonly TreeMeasureItem[]): number[];
}

/**
 * The daemon's width model: COLS columns of room (FIRSTCOLS on the first
 * line), every piece its rendered columns.
 */
export function columnMeasure(cols: number, firstCols: number = cols): TreeMeasure {
  return {
    unit: "ch",
    budget: cols,
    firstLineBudget: firstCols,
    basis: "columns",
    reach: 1,
    widths: (items) => items.map((item) => visibleWidth(item.html)),
  };
}

/** A piece's measured width, by its kind and its HTML. */
type WidthOf = (kind: TreeMeasureKind, html: string) => number;

/** ITEM's key among measured pieces. */
export function pieceKey(item: TreeMeasureItem): string {
  return `${item.kind}\u0000${item.html}`;
}

/** The pieces one draw has measured through its MEASURE, each asked for once. */
class MeasuredPieces {
  private readonly table = new Map<string, number>();
  constructor(private readonly measure: TreeMeasure) {}

  /** Measure, in one call, every one of ITEMS this draw has not measured yet; none asks nothing. */
  ensure(items: readonly TreeMeasureItem[]): void {
    const unique = new Map<string, TreeMeasureItem>();
    for (const item of items) {
      const key = pieceKey(item);
      if (!this.table.has(key)) unique.set(key, item);
    }
    if (unique.size === 0) return;
    const widths = this.measure.widths([...unique.values()]);
    if (widths.length !== unique.size) {
      measureBroke("the measure answered a different number of widths than it was asked for", {
        asked: unique.size,
        answered: widths.length,
      });
    }
    [...unique.keys()].forEach((key, i) => this.table.set(key, widths[i]));
  }

  /** A measured piece's width. */
  readonly widthOf: WidthOf = (kind, html) => {
    const width = this.table.get(pieceKey({ kind, html }));
    if (width === undefined) measureBroke("a piece was placed that was never measured", { kind, html });
    return width;
  };
}

/** The tree's measure broke its contract: record it once, and fail. */
function measureBroke(message: string, context: Record<string, unknown>): never {
  log.error("a metaprompt tree's measure broke its contract: {message}", {
    operation: "metaprompt-tree.measure",
    context,
  }, { message });
  throw new Error(`metaprompt tree measure: ${message}`);
}

// ---------------------------------------------------------------------------
// Markup-aware tokenization (treefmt: Run / Subword / Atom / Tokenize)
// ---------------------------------------------------------------------------

interface Run {
  raw: string;
  isTag: boolean;
}

function runWidth(r: Run): number {
  return r.isTag ? 0 : textWidth(decodeEntities(r.raw));
}

interface Subword {
  raw: string;
  width: number;
  openAfter: string[];
}

interface Atom {
  runs: Run[];
}

function atomRaw(a: Atom): string {
  return a.runs.map((r) => r.raw).join("");
}

function atomWidth(a: Atom): number {
  let total = 0;
  for (const r of a.runs) total += runWidth(r);
  return total;
}

/** tag_name: the lower-cased element name of TAG, or "". */
function tagName(tag: string): string {
  const m = TAG_NAME_RE.exec(tag);
  return m ? m[1].toLowerCase() : "";
}

/** apply_tag: update STACK for the HTML tag, ignoring void and self-closing. */
function applyTag(stack: string[], tag: string): void {
  const m = TAG_NAME_RE.exec(tag);
  if (!m) return;
  const name = m[1].toLowerCase();
  if (voidTags.has(name) || tag.endsWith("/>")) return;
  if (tag.startsWith("</")) {
    for (let i = stack.length - 1; i >= 0; i--) {
      if (tagName(stack[i]) === name) {
        stack.splice(i, 1);
        return;
      }
    }
    return;
  }
  stack.push(tag);
}

/** close_sequence: close every open element, innermost first. */
function closeSequence(stack: string[]): string {
  let out = "";
  for (let i = stack.length - 1; i >= 0; i--) out += `</${tagName(stack[i])}>`;
  return out;
}

/** open_sequence: reopen every open element in order. */
function openSequence(stack: string[]): string {
  return stack.join("");
}

/** str.isspace: every code point of S is white space, and S is not empty. */
function isSpace(s: string): boolean {
  return s !== "" && /^\s+$/u.test(s);
}

/**
 * split_whitespace: alternating whitespace and non-whitespace segments, empties
 * dropped (Python's re.split(r"(\s+)")).
 */
function splitWhitespace(text: string): string[] {
  return text.match(/\s+|\S+/gu) ?? [];
}

/** parse_runs: split RAW into its markup and content runs. */
function parseRuns(raw: string): Run[] {
  const runs: Run[] = [];
  const re = new RegExp(TAG_RE.source, "g");
  let position = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(raw)) !== null) {
    if (m.index > position) runs.push({ raw: raw.slice(position, m.index), isTag: false });
    runs.push({ raw: m[0], isTag: true });
    position = m.index + m[0].length;
  }
  if (position < raw.length) runs.push({ raw: raw.slice(position), isTag: false });
  return runs;
}

/**
 * Whether TAG, met while splitting marked-up text into units (words, or a
 * word's characters), joins the last of the UNITS placed so far rather than
 * riding on the next: a close tag with no text PENDING since that unit closes
 * the element the unit's text is in, even when whitespace stands between them.
 */
export function closesLastUnit(tag: string, pending: string, units: number): boolean {
  return tag.startsWith("</") && pending === "" && units > 0;
}

/**
 * Atom.subwords: split the atom into whitespace-delimited words, tracking the
 * open tag stack. Used only as the fallback for an atom too wide to fit a line
 * on its own; the tag stack lets each resulting line close and reopen whatever
 * element the split lands inside.
 *
 * A word's text is decoded to count its columns; when ESCAPE (an HTML body),
 * it is escaped back, so a decoded `<` is drawn as the character it is.
 */
function atomSubwords(a: Atom, escape: boolean): Subword[] {
  const result: Subword[] = [];
  const stack: string[] = [];
  let pending = "";
  let pendingWidth = 0;
  const flush = (): void => {
    if (pending !== "") {
      result.push({ raw: pending, width: pendingWidth, openAfter: [...stack] });
      pending = "";
      pendingWidth = 0;
    }
  };
  for (const r of a.runs) {
    if (r.isTag) {
      applyTag(stack, r.raw);
      if (closesLastUnit(r.raw, pending, result.length)) {
        const last = result[result.length - 1];
        result[result.length - 1] = { raw: last.raw + r.raw, width: last.width, openAfter: [...stack] };
      } else {
        pending += r.raw;
      }
      continue;
    }
    for (const segment of splitWhitespace(decodeEntities(r.raw))) {
      if (isSpace(segment)) {
        flush();
      } else {
        pending += escape ? escapeHtml(segment) : segment;
        pendingWidth += textWidth(segment);
      }
    }
  }
  flush();
  return result;
}

/**
 * tokenize: split branch text into the atoms a wrap may be placed between.
 * Whitespace inside an inline element, or inside a CLOSED inline-code span,
 * does not separate atoms, so the element stays whole; whitespace outside any
 * element does.
 *
 * A BACKTICK THAT OPENS NO SPAN IS PROSE. An unmatched backtick is a literal
 * character in markdown, so a body whose last span never closes is tokenized
 * with no span at all: kept open, it would swallow every space after it into
 * one atom no line could wrap.
 */
function tokenize(raw: string, markdown: boolean): Atom[] {
  if (!markdown) return tokenizeWith(raw, false).atoms;
  const spans = tokenizeWith(raw, true);
  return spans.balanced ? spans.atoms : tokenizeWith(raw, false).atoms;
}

/** tokenizeWith is tokenize, honoring inline-code spans or not. */
function tokenizeWith(raw: string, honorCode: boolean): { atoms: Atom[]; balanced: boolean } {
  const atoms: Atom[] = [];
  const stack: string[] = [];
  // INLINE CODE KEEPS ITS SPACES. A whitespace run inside an open backtick
  // span is the span's own content, so it stays in the atom rather than
  // splitting it: split, the packer rejoined the pieces with ONE space and
  // `a    b` drew as `a b`. A span wider than the whole field is still broken
  // into subwords (atomSubwords), where its breaks fall.
  let code: CodeState = CODE_CLOSED;
  let current: Atom = { runs: [] };
  const flush = (): void => {
    if (current.runs.length > 0) {
      atoms.push(current);
      current = { runs: [] };
    }
  };
  for (const r of parseRuns(raw)) {
    if (r.isTag) {
      current.runs.push(r);
      applyTag(stack, r.raw);
      continue;
    }
    if (stack.length > 0) {
      current.runs.push(r);
      continue;
    }
    for (const segment of splitWhitespace(r.raw)) {
      if (isSpace(segment) && !(honorCode && code.open)) {
        flush();
        continue;
      }
      current.runs.push({ raw: segment, isTag: false });
      code = scanCode(segment, code);
    }
  }
  flush();
  return { atoms, balanced: !code.open };
}

// ---------------------------------------------------------------------------
// Branch shape (treefmt: Branch / continuation_prefix / text_column)
// ---------------------------------------------------------------------------

const SEGMENT_WIDTH = 4;

// segment_continuations: what must appear beneath each prefix segment on a
// continuation line. A `├── ` connector means the branch has following
// siblings, so the vertical rule continues past the wrap; a `└── ` connector
// means it does not, so the column goes blank.
const SEGMENT_CONTINUATIONS: Readonly<Record<string, string>> = {
  "│   ": "│   ",
  "    ": "    ",
  "├── ": "│   ",
  "└── ": "    ",
};

/** One drawn branch head: the rails and connector drawn from the graph, the
 * node's label with its trailing space, and its text. */
interface Branch {
  prefix: string;
  label: string;
  body: string;
}

/** segments: cut PREFIX into its 4-code-point pieces. */
function segments(prefix: string): string[] {
  const cps = [...prefix];
  const out: string[] = [];
  for (let i = 0; i < cps.length; i += SEGMENT_WIDTH) {
    out.push(cps.slice(i, i + SEGMENT_WIDTH).join(""));
  }
  return out;
}

/** Branch.continuation_prefix: the prefix a wrapped remainder carries. */
function continuationPrefix(b: Branch): string {
  let out = "";
  for (const segment of segments(b.prefix)) out += SEGMENT_CONTINUATIONS[segment] ?? "";
  return out;
}

/** Branch.text_column: the column at which the branch text starts. */
function textColumn(b: Branch): number {
  return visibleWidth(b.prefix) + visibleWidth(b.label);
}

/**
 * The label columns a wrapped remainder carries after its rails: the head
 * line's label drawn as padding, except that its first column holds a vertical
 * rule when the branch has children rendered beneath the wrap.
 */
export interface LabelPad {
  /** The head line's label, with the space after it ("1.1 "). */
  readonly label: string;
  /** Whether the pad's first column holds a vertical rule. */
  readonly rail: boolean;
}

/** Branch.continuation_indent's label part: the pad a wrapped remainder of B carries. */
function labelPad(b: Branch, hasChildren: boolean): LabelPad {
  return { label: b.label, rail: hasChildren && visibleWidth(b.label) > 0 };
}

/** PAD as the daemon formatter's text: the label's columns as spaces, the first a rule when railed. */
function padText(pad: LabelPad): string {
  const labelWidth = visibleWidth(pad.label);
  return pad.rail ? "│" + " ".repeat(labelWidth - 1) : " ".repeat(labelWidth);
}

// ---------------------------------------------------------------------------
// Wrapping (treefmt: Overflow / Piece / to_pieces / pack / wrap_branch)
// ---------------------------------------------------------------------------

/** Overflow: a single branch whose prefix alone cannot fit the column limit. */
export class TreeOverflowError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "TreeOverflowError";
  }
}

interface Piece {
  raw: string;
  width: number;
  breakSuffix: string;
  breakPrefix: string;
  /** Joined to the piece before it with no space: a later character of a word broken between its characters. */
  glued: boolean;
  /** Starts a line of its own unless it is the line's first piece: the first character of a word broken between its characters. */
  opensLine: boolean;
}

/** A whole word or atom as one packer piece, its open elements at the break before it as STACK says. */
function wordPiece(raw: string, width: number, stack: readonly string[]): Piece {
  return { raw, width, breakSuffix: closeSequence([...stack]), breakPrefix: openSequence([...stack]), glued: false, opensLine: false };
}

/**
 * to_pieces: turn atoms into packer pieces, expanding any atom too wide. An
 * HTML body's pieces are measured by WIDTHOF; a markdown body's are counted in
 * the daemon's columns, as the port always counted them.
 *
 * A WORD OF AN HTML BODY TOO WIDE FOR A WHOLE LINE BREAKS BETWEEN ITS
 * CHARACTERS (`wordCharacters`), so a long link or path wraps onto
 * continuation lines that hang under the branch's text rather than overflowing
 * the line for the browser to wrap back to the line's start. A markdown body's
 * word stays whole, as the daemon formatter kept it.
 */
function toPieces(atoms: Atom[], width: number, widthOf?: WidthOf): Piece[] {
  const pieces: Piece[] = [];
  for (const atom of atoms) {
    const atomW = widthOf === undefined ? atomWidth(atom) : widthOf("text", pieceHtml(atomRaw(atom)));
    if (atomW <= width) {
      pieces.push(wordPiece(atomRaw(atom), atomW, []));
      continue;
    }
    let stack: string[] = [];
    for (const sw of atomSubwords(atom, widthOf !== undefined)) {
      const swW = widthOf === undefined ? sw.width : widthOf("text", pieceHtml(sw.raw));
      if (widthOf === undefined || swW <= width) {
        pieces.push(wordPiece(sw.raw, swW, stack));
      } else {
        wordCharacters(sw.raw, stack).forEach((c, i) => {
          pieces.push({ ...wordPiece(c.raw, widthOf("text", c.html), c.stack), glued: i > 0, opensLine: i === 0 });
        });
      }
      stack = sw.openAfter;
    }
  }
  return pieces;
}

/** One character of a word broken between its characters (`wordCharacters`). */
interface WordCharacter {
  /** The character as it is placed: escaped, with the element tags around it in the word. */
  raw: string;
  /** The character as it is measured: drawn inside the elements open around it. */
  html: string;
  /** The elements open at the break before the character. */
  stack: string[];
}

/**
 * The characters (grapheme clusters, so an emoji and its selector stay one)
 * of WORD, an HTML word whose elements open before it are STACK. An open tag
 * rides on the character after it and a close tag on the character before it,
 * so the characters' raws join back to WORD; each is measured inside the
 * elements open around it, which set its face. A word with no text is one
 * character.
 */
function wordCharacters(word: string, stack: readonly string[]): WordCharacter[] {
  const chars: WordCharacter[] = [];
  const open = [...stack];
  let pending = "";
  let before: string[] = [...open];
  for (const r of parseRuns(word)) {
    if (r.isTag) {
      if (closesLastUnit(r.raw, pending, chars.length)) {
        chars[chars.length - 1].raw += r.raw;
      } else {
        if (pending === "") before = [...open];
        pending += r.raw;
      }
      applyTag(open, r.raw);
      continue;
    }
    for (const { segment } of GRAPHEMES.segment(decodeEntities(r.raw))) {
      const text = escapeHtml(segment);
      chars.push({
        raw: pending + text,
        html: pieceHtml(openSequence(open) + text + closeSequence(open)),
        stack: pending === "" ? [...open] : before,
      });
      pending = "";
    }
  }
  // A word of markup alone (an image) has no characters to break between, and is one.
  if (chars.length === 0) return [{ raw: word, html: pieceHtml(word), stack: [...stack] }];
  if (pending !== "") chars[chars.length - 1].raw += pending;
  return chars;
}

/** Splits text into the characters a reader sees, the units a tree breaks a word between. */
export const GRAPHEMES = new Intl.Segmenter(undefined, { granularity: "grapheme" });

/** A piece of body text as it is drawn, and so as it is measured: its wide characters boxed. */
function pieceHtml(raw: string): string {
  return boxWideChars(raw);
}

/** RAW, a piece of body text, as the measure is asked for it. */
function textItem(raw: string): TreeMeasureItem {
  return { kind: "text", html: pieceHtml(raw) };
}

/** The words of each of ATOMS wider than LIMIT, as the measure is asked for them: what `toPieces` breaks such an atom into. */
function wordItems(atoms: readonly Atom[], limit: number, widthOf: WidthOf): TreeMeasureItem[] {
  return wideAtoms(atoms, limit, widthOf).flatMap((atom) => atomSubwords(atom, true).map((word) => textItem(word.raw)));
}

/** The characters of each word of ATOMS wider than LIMIT, its words measured (`wordItems`): what `toPieces` breaks such a word into. */
function characterItems(atoms: readonly Atom[], limit: number, widthOf: WidthOf): TreeMeasureItem[] {
  const items: TreeMeasureItem[] = [];
  for (const atom of wideAtoms(atoms, limit, widthOf)) {
    let stack: string[] = [];
    for (const word of atomSubwords(atom, true)) {
      if (widthOf("text", pieceHtml(word.raw)) > limit) {
        for (const c of wordCharacters(word.raw, stack)) items.push({ kind: "text", html: c.html });
      }
      stack = word.openAfter;
    }
  }
  return items;
}

/** The ATOMS wider than LIMIT. */
function wideAtoms(atoms: readonly Atom[], limit: number, widthOf: WidthOf): Atom[] {
  return atoms.filter((atom) => widthOf("text", pieceHtml(atomRaw(atom))) > limit);
}

/**
 * The markdown inline-code state carried across a branch's pieces: whether a
 * backtick code span is currently open and, if so, the length of its opening
 * backtick run (a span closes only on a run of exactly that length, per
 * CommonMark). The wrapper text is RAW MARKDOWN — the branch body is later run
 * through the `inline()` markdown pass (see renderTreeHtml) — so backtick spans
 * are plain characters to the tag-aware machinery and must be balanced here.
 */
interface CodeState {
  open: boolean;
  delim: number;
}

const CODE_CLOSED: CodeState = { open: false, delim: 0 };

/**
 * scan_code: advance the inline-code state across RAW. Outside a span, a
 * backslash-escaped backtick (`\``) is a literal, not a delimiter; any other
 * backtick run opens a span of that run's length. Inside a span, a backtick run
 * of the SAME length closes it (a different-length run is literal content, and
 * backslash is not special inside code per CommonMark). Whitespace never joins
 * two backtick runs, so scanning a piece's raw in isolation and carrying the
 * result to the next piece matches scanning the whole body.
 */
function scanCode(raw: string, state: CodeState): CodeState {
  let { open, delim } = state;
  let i = 0;
  const n = raw.length;
  while (i < n) {
    const c = raw.charCodeAt(i);
    if (!open && c === CH_BACKSLASH && raw.charCodeAt(i + 1) === CH_BACKTICK) {
      i += 2;
      continue;
    }
    if (c === CH_BACKTICK) {
      let k = 1;
      while (raw.charCodeAt(i + k) === CH_BACKTICK) k++;
      if (!open) {
        open = true;
        delim = k;
      } else if (k === delim) {
        open = false;
        delim = 0;
      }
      i += k;
      continue;
    }
    i++;
  }
  return { open, delim };
}

/**
 * pack: greedily pack PIECES into lines of at most WIDTH rendered columns. It
 * returns the packed lines plus every word that could not be made to fit, which
 * the caller surfaces rather than silently truncating.
 *
 * REGRESSION WATCH (a wrap break inside an inline-code span must stay BALANCED):
 * the branch body is RAW MARKDOWN and is rendered through the `inline()` pass, so
 * a backtick-delimited code span split across two wrapped lines would otherwise
 * leave the first line with an unclosed span and the continuation with a dangling
 * backtick — `inline()` then renders broken markdown (styling bleeds, a literal
 * backtick shows). So when a break falls while a code span is open, this closes
 * the span at the end of the wrapped line (append the delimiter run) and reopens
 * it at the start of the continuation (prepend the same run), making every
 * emitted line a self-contained, balanced inline-code span. The delimiter
 * backticks count toward a line's rendered width (`visibleWidth`/`textWidth`
 * measure the RAW body, backticks included — consistent with how the branch's
 * own backticks are already measured), so a line reserves room for its closing
 * backticks (`closeW`) and its leading reopen backticks (`reopenW`) and never
 * itself overflows. Triple-backtick FENCED blocks are handled opaquely elsewhere
 * (the daemon serves each as a node's code, drawn by renderFenceBlock) and never reach here.
 */
function pack(
  pieces: Piece[],
  width: number,
  firstWidth: number,
  markdown: boolean,
  space: number,
): { lines: string[]; widths: number[]; overflows: string[] } {
  const lines: string[] = [];
  const widths: number[] = [];
  const overflows: string[] = [];
  // The inline-code state entering and leaving each piece. `before[i]` is the
  // state at the end of the current line when a break falls before piece i;
  // `after[i]` says whether the line ending with piece i is left open (needs a
  // closing run).
  const before: CodeState[] = [];
  const after: CodeState[] = [];
  let state = CODE_CLOSED;
  for (const piece of pieces) {
    before.push(state);
    // An HTML body has no backtick spans left to balance: inline() drew them.
    if (markdown) state = scanCode(piece.raw, state);
    after.push(state);
  }
  let current = "";
  let currentWidth = 0;
  let placed = false;
  // The room the line being filled has: the first line's own, then WIDTH.
  const room = (): number => (lines.length === 0 ? firstWidth : width);
  for (let i = 0; i < pieces.length; i++) {
    const piece = pieces[i];
    // Room a line must keep for balancing backticks: `reopenW` if this piece
    // begins a continuation line inside an open span, `closeW` if the line
    // ending with this piece is left open and must be closed.
    const reopenW = before[i].open ? before[i].delim : 0;
    const closeW = after[i].open ? after[i].delim : 0;
    // A first piece too wide for a narrowed first line, but not for a whole
    // one, starts on the second line, leaving the first line empty, rather
    // than overflowing the room the first line keeps free.
    if (!placed && lines.length === 0 && piece.width + closeW > firstWidth && piece.width + closeW <= width) {
      lines.push("");
      widths.push(0);
    }
    const gap = piece.glued ? 0 : space;
    if (placed && (piece.opensLine || currentWidth + gap + piece.width + closeW > room())) {
      // Break: close the current line's open span, then reopen it on the next.
      const closing = before[i].open ? "`".repeat(before[i].delim) : "";
      lines.push(current + piece.breakSuffix + closing);
      widths.push(currentWidth + closing.length);
      const reopen = before[i].open ? "`".repeat(before[i].delim) : "";
      current = piece.breakPrefix + reopen;
      currentWidth = reopen.length;
      placed = false;
    }
    if (placed) {
      if (!piece.glued) current += " ";
      currentWidth += gap;
    } else if (piece.width + reopenW + closeW > room()) {
      overflows.push(stripTags(piece.raw));
    }
    current += piece.raw;
    currentWidth += piece.width;
    placed = true;
  }
  if (placed) {
    lines.push(current);
    widths.push(currentWidth);
  }
  if (lines.length === 0) {
    lines.push("");
    widths.push(0);
  }
  return { lines, widths, overflows };
}

/** One output line of a wrapped tree, split so inline markup applies to the
 * body alone and the structural prefix is emitted verbatim. */
export interface RenderLine {
  /** Connectors (a node's head line) or continuation rails (wrap lines);
   * empty for a passed-through non-branch line. */
  prefix: string;
  /** A wrap line's label columns, after its rails; unset on a head line and a
   * passed-through line. */
  pad?: LabelPad;
  /** A node's head line's label, with the space after it ("1.1 "); unset on
   * a wrap line and a passed-through line. Drawn as its own element
   * (`TREE_LABEL_CLASS`) so a label a later prompt answers can be a link. */
  label?: string;
  /** The branch text on this line, or the whole line for a raw passthrough:
   * raw markdown, or the inline HTML when `formatTree` was handed INLINE. */
  body: string;
  /** True for a non-branch line the wrapper passed through untouched. */
  raw: boolean;
}

/** The exact text of one output line, matching the daemon formatter's output. */
export function lineText(l: RenderLine): string {
  return l.raw ? l.body : (l.prefix + (l.pad === undefined ? "" : padText(l.pad)) + (l.label ?? "") + l.body).replace(/\s+$/u, "");
}

/** A branch's rails, as the measure is asked for them. */
function railsItem(branch: Branch): TreeMeasureItem {
  return { kind: "rails", html: escapeHtml(branch.prefix) };
}

/** A branch's label (and the space after it), as the measure is asked for it. */
function labelItem(branch: Branch): TreeMeasureItem {
  return { kind: "text", html: escapeHtml(branch.label) };
}

/** BRANCH's prefix alone leaves a line of LIMIT no room, being PREFIXWIDTH wide. */
function prefixOverflow(branch: Branch, prefixWidth: number, limit: number): TreeOverflowError {
  return new TreeOverflowError(
    `branch prefix occupies ${prefixWidth} of ${limit}, leaving no room: ${branch.prefix}${branch.label}`,
  );
}

/** What `wrapBranch` packs a branch's text by. */
interface BranchField {
  /** The width of the branch's rails and label. */
  readonly prefixWidth: number;
  /** The room a line has, and the room the branch's head line has. */
  readonly width: number;
  readonly firstWidth: number;
  /** A space between two pieces. */
  readonly space: number;
  /** The measure of an HTML body's pieces; none for raw markdown, counted in the daemon's columns. */
  readonly widthOf?: WidthOf;
}

/**
 * wrap_branch: render BRANCH, its text cut into ATOMS, as one or more lines,
 * none wider than FIELD's width, its head line no wider than FIELD's first
 * width. Answers each line's width past the prefix (`bodyWidths`).
 */
function wrapBranch(
  branch: Branch,
  atoms: Atom[],
  hasChildren: boolean,
  { prefixWidth, width, firstWidth, space, widthOf }: BranchField,
): { lines: RenderLine[]; overflows: string[]; bodyWidths: number[] } {
  const field = width - prefixWidth;
  const firstField = firstWidth - prefixWidth;
  if (field <= 0 || firstField <= 0) throw prefixOverflow(branch, prefixWidth, Math.min(width, firstWidth));
  const packed = pack(toPieces(atoms, field, widthOf), field, firstField, widthOf === undefined, space);
  const rails = continuationPrefix(branch);
  const pad = labelPad(branch, hasChildren);
  const lines: RenderLine[] = [
    { prefix: branch.prefix, label: branch.label, body: packed.lines[0], raw: false },
  ];
  for (let i = 1; i < packed.lines.length; i++) {
    lines.push({ prefix: rails, pad, body: packed.lines[i], raw: false });
  }
  return { lines, overflows: packed.overflows, bodyWidths: packed.widths };
}

// ---------------------------------------------------------------------------
// Layout: the graph as drawn rows (the rails are drawn here, never served)
// ---------------------------------------------------------------------------

/** One drawn row of a tree: a node's head, a passthrough line, or a code block. */
export type TreeRow =
  | { kind: "branch"; branch: Branch; hasChildren: boolean; node: number }
  | { kind: "raw"; text: string }
  | { kind: "code"; code: ProseTreeCode };

/** A tree the daemon served that breaks the guarantees ProseTree documents, by WHAT it breaks. */
class MalformedTree extends Error {
  constructor(
    readonly what: string,
    readonly context: Record<string, unknown>,
  ) {
    super(`metaprompt tree: ${what}`);
  }
}

/** How a tree's nodes hang together, each named by its index in the tree's nodes. */
interface TreeShape {
  /** Each node's parent, or null for a root. */
  readonly parent: readonly (number | null)[];
  /** Each node's children, in order. */
  readonly children: readonly (readonly number[])[];
}

/**
 * TREE's shape, or the refusal of a tree that breaks what ProseTree documents,
 * thrown and not recorded: `layoutTree`, which draws from this, records it,
 * and the proof that a push draws (bubble/body.ts `proveProse`) only asks.
 */
export function readTree(tree: ProseTree): TreeShape {
  const nodes = tree.nodes;
  const parent: (number | null)[] = [];
  const children: number[][] = nodes.map(() => []);
  nodes.forEach((n, i) => {
    if (n.id?.index !== i) throw new MalformedTree("a node's id is not its index", { index: i, id: n.id?.index });
    if (n.label === undefined || n.text === undefined) throw new MalformedTree("a node lacks its label or text", { index: i });
    switch (n.place.case) {
      case "root":
        parent.push(null);
        return;
      case "branch": {
        const of = n.place.value.parent?.index;
        if (of === undefined || of >= i) throw new MalformedTree("a branch names no earlier parent", { index: i, parent: of });
        parent.push(of);
        children[of].push(i);
        return;
      }
      default:
        throw new MalformedTree("a node has no place", { index: i });
    }
  });
  return { parent, children };
}

/**
 * Text a piece of which a page may draw with no width: a character that has
 * none (a zero-width space, a control), or a mark or joiner with no character
 * before it to draw on, which it lacks after a space, at the text's start and
 * after a character markdown may take as markup.
 */
const MAY_DRAW_NO_WIDTH_RE =
  /(?:^|[\s\p{Cc}\p{Cf}*_~`()<>[\]])[\p{M}\u200c\u200d]|(?![\s\p{M}\u200c\u200d])[\p{Cc}\p{Cf}\p{Default_Ignorable_Code_Point}]/u;

/**
 * Whether every piece of TREE's text is sure to draw some width. A page
 * refuses a piece that has text and measures none (bubble/body.ts
 * `probeWidths`), which only the page can say of a given piece, so this errs
 * toward no.
 */
export function drawsWidth(tree: ProseTree): boolean {
  return tree.nodes.every(({ place, text }) => {
    const marker = place.case === "root" ? (place.value.marker?.text ?? "") : "";
    return !MAY_DRAW_NO_WIDTH_RE.test(marker) && !MAY_DRAW_NO_WIDTH_RE.test(text?.markdown ?? "");
  });
}

/** TREE's shape (`readTree`), a malformed tree recorded before it is refused. */
function shapeOf(tree: ProseTree): TreeShape {
  try {
    return readTree(tree);
  } catch (err) {
    if (err instanceof MalformedTree) {
      log.error("a served tree is malformed: {message}", { operation: "metaprompt-tree.malformed", context: err.context }, { message: err.what });
    }
    throw err;
  }
}

/**
 * layout: TREE as the rows it draws, in reading order. A node's rails are drawn
 * from the graph — each ancestor below the root contributes `│   ` while it
 * still has a sibling below and four spaces once it is the last, and the node's
 * own connector is `├── `, or `└── ` for a last child — so a malformed rail the
 * model wrote is never drawn. Roots are drawn with their marker before their
 * text, a blank line between roots (unless ROOTGAP is false), and the header
 * above the first. Each branch row names its node's index in `nodes`.
 */
export function layoutTree(tree: ProseTree, { rootGap = true }: { rootGap?: boolean } = {}): TreeRow[] {
  const nodes = tree.nodes;
  const { parent, children } = shapeOf(tree);
  const isLast = (i: number): boolean => {
    const of = parent[i];
    if (of === null) return true;
    const siblings = children[of];
    return siblings[siblings.length - 1] === i;
  };

  const rows: TreeRow[] = [];
  if (tree.header !== undefined) rows.push({ kind: "raw", text: tree.header.text }, { kind: "raw", text: "" });
  let roots = 0;
  nodes.forEach((n, i) => {
    let prefix = "";
    let body = n.text?.markdown ?? "";
    if (n.place.case === "root") {
      if (roots > 0 && rootGap) rows.push({ kind: "raw", text: "" });
      roots++;
      const marker = n.place.value.marker?.text;
      if (marker !== undefined) body = body === "" ? marker : `${marker} ${body}`;
    } else {
      const chain: number[] = [];
      for (let a = parent[i]; a !== null; a = parent[a]) chain.unshift(a);
      for (const a of chain.slice(1)) prefix += isLast(a) ? "    " : "│   ";
      prefix += isLast(i) ? "└── " : "├── ";
    }
    rows.push({
      kind: "branch",
      branch: { prefix, label: `${n.label?.text ?? ""} `, body },
      hasChildren: children[i].length > 0,
      node: i,
    });
    for (const code of n.code) rows.push({ kind: "code", code });
  });
  return rows;
}

/**
 * format_block: wrap every branch row of TREE. Throws TreeOverflowError when a
 * branch's prefix alone exceeds WIDTH — the one condition the formatter
 * refuses. Returns the drawn lines (code blocks are not lines, and are left
 * out) plus every word that could not be made to fit (served wider, never
 * truncated).
 *
 * WITHOUT INLINE, every body is the RAW MARKDOWN it arrived as, wrapped with its
 * backtick spans balanced, which is the daemon formatter's own output. WITH
 * INLINE, every body is drawn to HTML first and wrapped as HTML, so a line is
 * measured by the text it DRAWS: a file link counts as its file name
 * (`fileLinkLabel`), never its path or its `[text](href)` markup, and a link
 * or a bold phrase is an element no wrap can cut into broken markdown.
 */
export function formatTree(
  tree: ProseTree,
  width: number,
  inline?: InlineMarkup,
): { lines: RenderLine[]; overflows: string[] } {
  const out: RenderLine[] = [];
  const overflows: string[] = [];
  for (const row of layoutTree(tree)) {
    if (row.kind === "code") continue;
    if (row.kind === "raw") {
      out.push({ prefix: "", body: inline === undefined ? row.text : inline(escapeHtml(row.text)), raw: true });
      continue;
    }
    const body = inline === undefined ? row.branch.body : inline(escapeHtml(row.branch.body));
    const wrapped = wrapBranch(row.branch, tokenize(body, inline === undefined), row.hasChildren, {
      prefixWidth: textColumn(row.branch),
      width,
      firstWidth: width,
      space: 1,
    });
    out.push(...wrapped.lines);
    overflows.push(...wrapped.overflows);
  }
  return { lines: out, overflows };
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

/** markdown.ts's inline pass: already-escaped text in, inline HTML out. */
export type InlineMarkup = (escaped: string) => string;

/** A callback the renderer surfaces a wrap issue through (the caller logs it). */
export type TreeIssue = (message: LogMessage, context: Record<string, unknown>) => void;

/**
 * The measure a tree wraps by, asked for only when a tree is actually drawn
 * (bubble/body.ts `treeMeasure`). There is no default. OPENSFIRSTLINE says
 * the tree is the first thing its slot draws, so its first line is the line a
 * reservation at the start of the slot narrows (`TreeMeasure.firstLineBudget`).
 */
export type TreeMeasureOf = (opensFirstLine: boolean) => TreeMeasure;

/** The one space a wrap places between two pieces, as it is measured. */
const SPACE_ITEM: TreeMeasureItem = { kind: "text", html: " " };

/** One row of a drawn tree (`TreeRow`) as HTML: a node's lines, a passed-through line or a code block. */
export interface DrawnRow {
  readonly html: string;
  /** How many elements its HTML is, side by side: a node's lines, and one of anything else. */
  readonly nodes: number;
}

/** A row laid out: what it draws, and what laying it out found. */
interface RowLayout {
  readonly drawn: DrawnRow;
  /** How many of its words no line could hold. */
  readonly overflows: number;
  /** Every piece measured for it, by `pieceKey`. */
  readonly pieces: readonly string[];
}

/** A row's markdown drawn inline, no citation marked, with every label it cites. */
interface InlineText {
  readonly html: string;
  readonly cited: readonly string[];
}

/**
 * THE LAYOUTS OF ONE TREE KEPT FROM DRAW TO DRAW, so a tree that grows by a
 * push lays out only the rows the push changed.
 *
 * A KEPT LAYOUT IS FOUND BY EVERYTHING IT DEPENDS ON, NEVER CLEARED WHEN
 * SOMETHING CHANGES, so a stale one cannot be drawn. Every row is looked up
 * under what the whole tree shares (the inline pass, the measure's unit, its
 * two budgets and its basis: `kept`), and by what is its own:
 *
 *   - its rails, which a sibling added after it changes;
 *   - its label, its text, and whether it has children;
 *   - whether it opens the tree, whose first line has a budget of its own;
 *   - which of the labels it cites the tree has now, since a later node turns
 *     an earlier citation into a mark;
 *   - whether an earlier branch left the tree unwrapped, and its decoration;
 *   - a code block's body, language and options.
 *
 * IT HOLDS WHAT THE LAST DRAW DREW and nothing else: each draw keeps only the
 * rows it asked for, so it is bounded by the tree and dies with its slot.
 */
export class TreeLayouts {
  private under = "";
  private inline: InlineMarkup | null = null;
  private rows: ReadonlyMap<string, RowLayout> = new Map();
  private texts: ReadonlyMap<string, InlineText> = new Map();

  /** What the last draw kept for a draw by INLINE under UNDER: nothing when either differs. */
  kept(inline: InlineMarkup, under: string): { rows: ReadonlyMap<string, RowLayout>; texts: ReadonlyMap<string, InlineText> } {
    const same = this.inline === inline;
    return { rows: same && this.under === under ? this.rows : new Map(), texts: same ? this.texts : new Map() };
  }

  /** Keep what this draw, by INLINE under UNDER, laid out, in place of all the last one did. */
  keep(inline: InlineMarkup, under: string, rows: ReadonlyMap<string, RowLayout>, texts: ReadonlyMap<string, InlineText>): void {
    this.inline = inline;
    this.under = under;
    this.rows = rows;
    this.texts = texts;
  }

  /** Every piece the last draw's rows were laid out from, by `pieceKey`. */
  pieces(): string[] {
    return [pieceKey(SPACE_ITEM), ...[...this.rows.values()].flatMap((row) => row.pieces)];
  }
}

/** PARTS as one lookup key: two lists of parts spell one key only when they are the same list. */
function layoutKey(...parts: readonly unknown[]): string {
  return JSON.stringify(parts);
}

/** MEASURE's budget must be a positive whole number, and its first line's one from 1 to it. */
function requireBudgets(measure: TreeMeasure): void {
  const width = measure.budget;
  const firstWidth = measure.firstLineBudget;
  if (!Number.isInteger(width) || width < 1) {
    log.error("a metaprompt tree was handed a budget that is not a positive whole number", {
      operation: "metaprompt-tree.invalid-width",
      context: { width, unit: measure.unit },
    });
    throw new RangeError(`metaprompt tree: budget must be a positive integer, got ${String(width)}`);
  }
  if (!Number.isInteger(firstWidth) || firstWidth < 1 || firstWidth > width) {
    log.error("a metaprompt tree was handed a first-line budget that is not a whole number from 1 to its budget", {
      operation: "metaprompt-tree.invalid-first-line-width",
      context: { width, first_width: firstWidth, unit: measure.unit },
    });
    throw new RangeError(
      `metaprompt tree: first-line budget must be an integer from 1 to ${String(width)}, got ${String(firstWidth)}`,
    );
  }
}

/** One branch row of a draw. */
interface BranchDraw {
  readonly branch: Branch;
  readonly hasChildren: boolean;
  readonly decor: TreeLineDecor | undefined;
  /** The room its head line has: the first-line budget when it opens the tree. */
  readonly firstWidth: number;
  /** Its text as HTML, its citations of the tree's nodes marked. */
  readonly body: () => string;
  /** Its layout's key once wrapped, and once the tree is unwrappable. */
  readonly wrappedKey: string;
  readonly unwrappedKey: string;
}

/**
 * Render TREE (served as a graph, frontend.v1.ProseTree) as wrapped tree lines
 * within MEASURE's budget, row by row. Each output line is an `.mp-line` div
 * carrying its structural prefix verbatim and its branch body with INLINE
 * markdown applied (markdown.ts's inline pass, injected rather than imported so
 * this module never depends back on markdown.ts). INLINE runs BEFORE the wrap,
 * so the width a line is wrapped to is the width it draws. A node's code
 * blocks are drawn beneath its head, opaque.
 *
 * Only the rows LAYOUTS does not hold are laid out, their pieces measured
 * together; a row it holds costs a lookup and is answered as the very object
 * the earlier draw answered.
 *
 * When a branch's prefix alone exceeds the budget the wrapper refuses (the tree
 * is too deep for the width); the issue is surfaced through ONISSUE and the
 * tree is rendered unwrapped from there on rather than not at all, so the
 * reader still sees it.
 */
export function drawTreeRows(
  tree: ProseTree,
  inline: InlineMarkup,
  measure: TreeMeasure,
  onIssue?: TreeIssue,
  options: TreeRenderOptions = {},
  layouts: TreeLayouts = new TreeLayouts(),
): DrawnRow[] {
  requireBudgets(measure);
  const { budget: width, unit } = measure;
  const under = layoutKey(unit, width, measure.firstLineBudget, measure.basis);
  const kept = layouts.kept(inline, under);
  const rowsNow = new Map<string, RowLayout>();
  const textsNow = new Map<string, InlineText>();

  const rows = layoutTree(tree, { rootGap: options.rootGap });
  const labels = new Set(rows.flatMap((row) => (row.kind === "branch" ? [row.branch.label.trimEnd()] : [])));
  const textOf = (markdown: string): { cited: string; html: () => string } => {
    let text = textsNow.get(markdown) ?? kept.texts.get(markdown);
    if (text === undefined) {
      const html = inline(escapeHtml(markdown));
      text = { html, cited: citedLabels(html) };
    }
    textsNow.set(markdown, text);
    const { html, cited } = text;
    const here = cited.filter((label) => labels.has(label));
    return { cited: here.join(" "), html: () => (here.length === 0 ? html : markReferences(html, labels)) };
  };
  // The layout KEY names: kept, laid out already by this draw, or made now.
  const layoutOf = (key: string, make: () => RowLayout): RowLayout => {
    const layout = rowsNow.get(key) ?? kept.rows.get(key) ?? make();
    rowsNow.set(key, layout);
    return layout;
  };
  const opaque = (html: string): RowLayout => ({ drawn: { html, nodes: 1 }, overflows: 0, pieces: [] });

  // A passed-through line (a header) or a code block is drawn as it arrived,
  // and takes the tree's first line all the same.
  const planned: (RowLayout | BranchDraw)[] = rows.map((row, i) => {
    if (row.kind === "code") {
      const { body, language = "" } = row.code;
      return layoutOf(layoutKey("code", options.code?.runControl === true, language, body), () => opaque(renderFenceBlock(row.code, options.code)));
    }
    if (row.kind === "raw") {
      const text = textOf(row.text);
      return layoutOf(layoutKey("raw", text.cited, row.text), () => opaque(renderRawLine({ prefix: "", body: text.html(), raw: true })));
    }
    const { branch, hasChildren } = row;
    const text = textOf(branch.body);
    const decor = options.decorate?.(row.node);
    const own = [branch.prefix, branch.label, hasChildren, decor ?? null, text.cited, branch.body];
    return {
      branch,
      hasChildren,
      decor,
      firstWidth: i === 0 ? measure.firstLineBudget : width,
      body: text.html,
      wrappedKey: layoutKey("branch", i === 0, ...own),
      unwrappedKey: layoutKey("unwrapped", ...own),
    };
  });

  const branches = planned.filter((row): row is BranchDraw => "branch" in row);
  const pieces = new MeasuredPieces(measure);
  const { widthOf } = pieces;
  const fresh = branches
    .filter((row) => !kept.rows.has(row.wrappedKey) && !kept.rows.has(row.unwrappedKey))
    .map((row) => ({ row, atoms: tokenize(row.body(), false) }));
  const atomsOf = new Map(fresh.map(({ row, atoms }) => [row, atoms]));
  pieces.ensure([
    SPACE_ITEM,
    ...branches.flatMap(({ branch }) => [railsItem(branch), labelItem(branch)]),
    ...fresh.flatMap(({ atoms }) => atoms.map((atom) => textItem(atomRaw(atom)))),
  ]);
  const space = widthOf(SPACE_ITEM.kind, SPACE_ITEM.html);
  const geometryOf = (branch: Branch): BranchGeometry => {
    const [rails, label] = [railsItem(branch), labelItem(branch)];
    return { labelAt: widthOf(rails.kind, rails.html), labelWidth: widthOf(label.kind, label.html), unit };
  };
  const prefixWidthOf = (branch: Branch): number => {
    const { labelAt, labelWidth } = geometryOf(branch);
    return labelAt + labelWidth;
  };

  // THE FIRST BRANCH WHOSE PREFIX LEAVES A LINE NO ROOM ends the wrapping:
  // that branch and every one after it is drawn unwrapped.
  const refused = branches.findIndex(({ branch, firstWidth }) => Math.min(width, firstWidth) - prefixWidthOf(branch) <= 0);
  const wrapped = refused < 0 ? branches : branches.slice(0, refused);
  const unwrapped = refused < 0 ? [] : branches.slice(refused);
  if (refused >= 0 && onIssue) {
    const { branch, firstWidth } = branches[refused];
    onIssue(log.message("a metaprompt tree could not be wrapped to the column limit and is rendered as it arrived"), {
      operation: "feed.cards.response.tree-unwrappable",
      width,
      error: prefixOverflow(branch, prefixWidthOf(branch), Math.min(width, firstWidth)).message,
    });
  }

  // THE ROWS LAID OUT NOW, each with the pieces the wrap may break it into:
  // its atoms, then the words of an atom, then the characters of a word, that
  // is too wide for a whole line or would be at the measure's reach.
  const wrapping = wrapped
    .filter((row) => !kept.rows.has(row.wrappedKey))
    .map((row) => {
      const atoms = atomsOf.get(row) ?? tokenize(row.body(), false);
      const items = [railsItem(row.branch), labelItem(row.branch), ...atoms.map((atom) => textItem(atomRaw(atom)))];
      const prefixWidth = prefixWidthOf(row.branch);
      return { row, atoms, items, prefixWidth, limit: Math.min(width - prefixWidth, width / measure.reach - prefixWidth) };
    });
  pieces.ensure(wrapping.flatMap(({ items }) => items));
  for (const partsOf of [wordItems, characterItems]) {
    for (const each of wrapping) each.items.push(...partsOf(each.atoms, each.limit, widthOf));
    pieces.ensure(wrapping.flatMap(({ items }) => items));
  }
  for (const { row, atoms, items, prefixWidth } of wrapping) {
    layoutOf(row.wrappedKey, () => {
      const { lines, overflows, bodyWidths } = wrapBranch(row.branch, atoms, row.hasChildren, {
        prefixWidth,
        width,
        firstWidth: row.firstWidth,
        space,
        widthOf,
      });
      return { drawn: drawLines(row, lines, bodyWidths, geometryOf(row.branch)), overflows: overflows.length, pieces: items.map(pieceKey) };
    });
  }
  const whole = unwrapped.filter((row) => !kept.rows.has(row.unwrappedKey)).map((row) => ({ row, item: textItem(row.body()) }));
  pieces.ensure(whole.map(({ item }) => item));
  for (const { row, item } of whole) {
    const { branch } = row;
    const line: RenderLine = { prefix: branch.prefix, label: branch.label, body: row.body(), raw: false };
    layoutOf(row.unwrappedKey, () => ({
      drawn: drawLines(row, [line], [widthOf(item.kind, item.html)], geometryOf(branch)),
      overflows: 0,
      pieces: [railsItem(branch), labelItem(branch), item].map(pieceKey),
    }));
  }

  const isWrapped = new Set(wrapped);
  const drawn = planned.map((row) => {
    if (!("branch" in row)) return row;
    const key = isWrapped.has(row) ? row.wrappedKey : row.unwrappedKey;
    return layoutOf(key, () => measureBroke("a branch was drawn that was never laid out", { key }));
  });
  layouts.keep(inline, under, rowsNow, textsNow);
  const overflows = drawn.reduce((total, row) => total + row.overflows, 0);
  if (onIssue && overflows > 0) {
    onIssue(log.message("a metaprompt tree holds words wider than the column limit; served wider, never truncated"), {
      operation: "feed.cards.response.tree-overflow",
      width,
      overflows,
    });
  }
  return drawn.map((row) => row.drawn);
}

/** `drawTreeRows`' rows as one string of HTML. */
export function rowsHtml(rows: readonly DrawnRow[]): string {
  return rows.map((row) => row.html).join("");
}

/** TREE as one string of HTML, laid out afresh (`drawTreeRows`). */
export function renderTreeHtml(
  tree: ProseTree,
  inline: InlineMarkup,
  measure: TreeMeasure,
  onIssue?: TreeIssue,
  options: TreeRenderOptions = {},
): string {
  return rowsHtml(drawTreeRows(tree, inline, measure, onIssue, options));
}

/** ROW's LINES drawn, each BODYWIDTHS wide past its prefix. */
function drawLines(row: BranchDraw, lines: readonly RenderLine[], bodyWidths: readonly number[], geometry: BranchGeometry): DrawnRow {
  const node: NodeLines = { label: row.branch.label.trimEnd(), decor: row.decor };
  return { html: lines.map((line, i) => renderLine(line, node, geometry, bodyWidths[i])).join(""), nodes: lines.length };
}

/**
 * Render a code block drawn beneath a node as an opaque code block: the body
 * escaped (or syntax-highlighted for a known language, which also escapes),
 * never run through the markdown/inline pass, so tokens like `__name__` and
 * `->` stay literal. It is the one code block (code-block.ts) a markdown fence
 * renders as, drawn as OPTIONS say.
 */
function renderFenceBlock(code: ProseTreeCode, options: CodeBlockOptions | undefined): string {
  return codeBlockHtml(code.body, code.language ?? "", options);
}

/** How a caller decorates one node's drawn lines (`TreeRenderOptions.decorate`). */
export interface TreeLineDecor {
  /** Classes every line of the node wears, beside `mp-line`. */
  readonly lineClass?: string;
  /** Attributes every line of the node carries. */
  readonly attributes?: Readonly<Record<string, string>>;
  /** Classes the node's label wears, beside `TREE_LABEL_CLASS`. */
  readonly labelClass?: string;
}

/** What renderTreeHtml is told beyond the tree and its width. */
export interface TreeRenderOptions {
  /** Each node's decoration, by its index in the tree's nodes. */
  readonly decorate?: (node: number) => TreeLineDecor | undefined;
  /** Whether a blank line stands between two roots; true unless told. */
  readonly rootGap?: boolean;
  /** How a node's code blocks are drawn (code-block.ts). */
  readonly code?: CodeBlockOptions;
}

/** The node a run of drawn lines belongs to: its label and decoration. */
interface NodeLines {
  label: string;
  decor: TreeLineDecor | undefined;
}

/**
 * Where a branch's lines draw their label and text, in the measure's UNIT.
 * Every line of a branch shares it: a wrap line's rails are as many monospace
 * segments as its head line's, so they draw as wide, and its pad is as wide as
 * the head line's label.
 */
interface BranchGeometry {
  /** Where the label starts: past the rails. */
  readonly labelAt: number;
  /** The label's width, with the space after it: the width a wrap line's pad takes. */
  readonly labelWidth: number;
  readonly unit: TreeMeasure["unit"];
}

/** The attribute a branch's head line carries: where its label starts, as a CSS length. */
export const TREE_LABEL_AT_ATTRIBUTE = "data-label-at";

/** The attribute every branch line carries: where its text ends, as a CSS length. */
export const TREE_TEXT_END_ATTRIBUTE = "data-text-end";

/** The class a drawn line's rails wear: the one part of a tree set in the monospace rail face. */
export const TREE_RAILS_CLASS = "mp-connectors";

/** The class a wrap line's label pad wears (`LabelPad`). */
export const TREE_LABEL_PAD_CLASS = "mp-label-pad";

/** N in UNIT, as a CSS length: the one spelling of every edge and pad width a tree line carries. */
export function cssLength(n: number, unit: TreeMeasure["unit"]): string {
  return `${String(n)}${unit}`;
}

/** PAD drawn WIDTH wide: its rule in the rail face, and its daemon-formatter text for a copy. */
function padHtml(pad: LabelPad, width: string): string {
  const classes = pad.rail ? `${TREE_LABEL_PAD_CLASS} mp-label-pad-ruled` : TREE_LABEL_PAD_CLASS;
  return `<span class="${classes}" style="width: ${width}">${escapeHtml(padText(pad))}</span>`;
}

/** The class every drawn tree line wears. */
export const TREE_LINE_CLASS = "mp-line";

/** The class the container a whole tree is drawn in wears (bubble/body.ts). */
export const TREE_CLASS = "mp-tree";

/**
 * The attribute every line of a node carries (its head line and its wrap
 * lines alike): the node's label, so a stylesheet can address one node's
 * lines without its children's (composer-entry.ts).
 */
export const TREE_NODE_ATTRIBUTE = "data-node";

/** A passed-through line (a header, a blank between roots), which draws no rails and no label. */
function renderRawLine(l: RenderLine): string {
  if (l.body.trim() === "") return `<div class="${TREE_LINE_CLASS} mp-blank"></div>`;
  return `<div class="${TREE_LINE_CLASS} mp-raw"><span class="mp-content">${boxWideChars(l.body)}</span></div>`;
}

/**
 * A branch line L of NODE: its rails, its label (a head line) or its label pad
 * (a wrap line), and its text, BODYWIDTH wide. It carries where its text ends,
 * and a head line where its label starts, for the highlight over its subtree
 * (feed/subtree-box.ts).
 */
function renderLine(l: RenderLine, node: NodeLines, geometry: BranchGeometry, bodyWidth: number): string {
  const decor = node.decor;
  const classes = decor?.lineClass === undefined ? TREE_LINE_CLASS : `${TREE_LINE_CLASS} ${decor.lineClass}`;
  let attributes = ` ${TREE_NODE_ATTRIBUTE}="${escapeHtml(node.label)}"`;
  if (l.label !== undefined) attributes += ` ${TREE_LABEL_AT_ATTRIBUTE}="${cssLength(geometry.labelAt, geometry.unit)}"`;
  const textEnd = geometry.labelAt + geometry.labelWidth + bodyWidth;
  attributes += ` ${TREE_TEXT_END_ATTRIBUTE}="${cssLength(textEnd, geometry.unit)}"`;
  for (const [name, value] of Object.entries(decor?.attributes ?? {})) attributes += ` ${name}="${escapeHtml(value)}"`;
  const pad = l.pad === undefined ? "" : padHtml(l.pad, cssLength(geometry.labelWidth, geometry.unit));
  return `<div class="${classes}"${attributes}><span class="mp-prefix"><span class="${TREE_RAILS_CLASS}">${escapeHtml(
    l.prefix,
  )}</span>${pad}${labelHtml(l.label, decor?.labelClass)}</span><span class="mp-content">${boxWideChars(l.body)}</span></div>`;
}

/** The class a tree node's label wears, its label text in `TREE_LABEL_ATTRIBUTE`. */
export const TREE_LABEL_CLASS = "mp-label";

/** The attribute naming the label a `TREE_LABEL_CLASS` element draws. */
export const TREE_LABEL_ATTRIBUTE = "data-label";

/** LABEL ("1.1 ") as its own element, wearing EXTRACLASS too when given, and the space after it, or "" when unset. */
function labelHtml(label: string | undefined, extraClass?: string): string {
  if (label === undefined) return "";
  const text = label.trimEnd();
  const classes = extraClass === undefined ? TREE_LABEL_CLASS : `${TREE_LABEL_CLASS} ${extraClass}`;
  return `<span class="${classes}" ${TREE_LABEL_ATTRIBUTE}="${escapeHtml(text)}">${escapeHtml(text)}</span>${escapeHtml(label.slice(text.length))}`;
}

/** The class a citation of another node of the same tree wears, the cited label in `TREE_REFERENCE_ATTRIBUTE`. */
export const TREE_REFERENCE_CLASS = "mp-ref";

/** The attribute naming the label a `TREE_REFERENCE_CLASS` element cites. */
export const TREE_REFERENCE_ATTRIBUTE = "data-ref";

/** A node label as a citation writes it: dotted whole numbers. */
const CITED_LABEL = String.raw`\d+(?:\.\d+)*`;

/** A citation: parentheses holding one or more labels, joined by commas or "and". */
const CITATION_RE = new RegExp(String.raw`\(${CITED_LABEL}(?:\s*(?:,|and|&amp;)\s*${CITED_LABEL})*\)`, "gu");

/**
 * A dotted label written WITHOUT parentheses. It must hold a dot (a lone
 * whole number in prose is a count, not an entry) and stand alone: not glued
 * to a word, a longer dotted number, or an entity. A label closing a
 * parenthesis is already inside one, so it is left alone.
 */
const BARE_LABEL_RE = new RegExp(String.raw`(?<![\w.#&/-])\d+(?:\.\d+)+(?![\w)]|\.\d|-)`, "gu");

/** Either a parenthesized citation or a bare dotted label, the citation matched first. */
const CITATION_OR_BARE_RE = new RegExp(`${CITATION_RE.source}|${BARE_LABEL_RE.source}`, "gu");

/** Elements whose text is never read as a citation: code is literal, a link is already a link. */
const UNCITED_TAG_RE = /^<(\/?)(code|a)\b/iu;

/**
 * Mark every citation in HTML of a node of the tree, each cited label in
 * LABELS wrapped in a `TREE_REFERENCE_CLASS` element naming it, so a hover
 * on the citation can box the node it cites (feed/branch-hover.ts). A tree
 * cites a node by its dotted label in parentheses (the metaprompt's
 * cross-reference rule), so only a parenthesized label that names a node of
 * this tree is marked. A bare dotted label naming a node of this tree is
 * rewritten into the parenthesized form, so "check 2.1.3 here" reads
 * "check (2.1.3) here". The mark is a tag, so it adds no width, but the
 * added parentheses do, which is why this runs inside the width
 * measurement.
 */
export function markReferences(html: string, labels: Pick<ReadonlySet<string>, "has">): string {
  let uncited = 0;
  return html
    .split(/(<[^>]*>)/u)
    .map((part, i) => {
      if (i % 2 === 1) {
        const tag = UNCITED_TAG_RE.exec(part);
        if (tag !== null) uncited += tag[1] === "" ? 1 : -1;
        return part;
      }
      if (uncited > 0) return part;
      const mark = (label: string): string =>
        labels.has(label)
          ? `<span class="${TREE_REFERENCE_CLASS}" ${TREE_REFERENCE_ATTRIBUTE}="${label}">${label}</span>`
          : label;
      return part.replace(CITATION_OR_BARE_RE, (found) =>
        found.startsWith("(")
          ? found.replace(new RegExp(CITED_LABEL, "gu"), mark)
          : labels.has(found)
            ? `(${mark(found)})`
            : found,
      );
    })
    .join("");
}

/** Every label HTML cites or writes bare, whether or not a node bears it: each label `markReferences` looks up. */
export function citedLabels(html: string): string[] {
  const cited = new Set<string>();
  markReferences(html, {
    has: (label) => {
      cited.add(label);
      return false;
    },
  });
  return [...cited];
}

/**
 * Draw every character the width model counts as two columns inside a
 * `WIDE_CHAR_CLASS` box, so the drawn width equals the counted width.
 *
 * HTML is the INPUT: only the text between tags is touched, so an attribute or
 * a tag name is never split. A box holds its character plus the zero-width
 * marks that follow it (the emoji variation selector above all), which is the
 * cluster `charWidth` counts as two; a zero-width joiner stays OUTSIDE, so a
 * joined sequence draws as the separate two-column glyphs the model counted.
 */
export function boxWideChars(html: string): string {
  return html
    .split(/(<[^>]*>)/)
    .map((part, i) => (i % 2 === 1 ? part : boxWideText(part)))
    .join("");
}

/** boxWideChars over one run of text that carries no tag. */
function boxWideText(text: string): string {
  if (!UNEVEN_WIDTH_RE.test(text)) return text;
  const chars = [...text];
  let out = "";
  let i = 0;
  while (i < chars.length) {
    const next = i + 1 < chars.length ? chars[i + 1] : "";
    if (charWidth(chars[i], next === VARIATION_SELECTOR_16) !== 2) {
      out += chars[i];
      i++;
      continue;
    }
    let cluster = chars[i];
    i++;
    while (i < chars.length && chars[i] !== ZERO_WIDTH_JOINER && charWidth(chars[i], false) === 0) {
      cluster += chars[i];
      i++;
    }
    out += `<span class="${WIDE_CHAR_CLASS}">${cluster}</span>`;
  }
  return out;
}
