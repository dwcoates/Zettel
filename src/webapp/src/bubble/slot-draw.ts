/**
 * slot-draw — A MARKDOWN SLOT'S DRAWN PROSE, brought in line with each draw by
 * touching only the lines that changed (bubble/body.ts hands the blocks over).
 *
 * An arriving response is pushed whole on every fragment. Parsing, marking,
 * comparing and revealing all of it each time made a push cost the response's
 * length, so a long tree typed out slower the longer it grew. Here a push
 * costs what it changed.
 *
 * A LINE IS LEFT ALONE only when it was drawn from the very HTML the draw asks
 * for and nothing else has touched it since. Others do write on a slot's lines
 * (a hover's box its class and style, a refused click a sentence, a mention
 * push its links), so the slot is WATCHED while it draws by line: whatever
 * anyone but this module changes under a line has that line drawn again
 * (`touched`). Every line not left alone is parsed, marked and reconciled
 * (reconcile.ts).
 *
 * A DRAW IS WHOLE, every line parsed and reconciled, whenever the lines cannot
 * be judged one by one: a slot whose marks do not draw by line, the first draw,
 * one a whole-slot mark runs on or that follows such a draw, one whose marks
 * read other inputs than the last draw's did, one whose blocks are not the last
 * draw's blocks grown, and one that finds the slot's nodes moved from under it.
 * Both kinds end in the same DOM, the one a fresh whole draw writes.
 *
 * THE REVEAL IS KEPT PER LINE TOO: a frame of the type-out walks only the lines
 * its cut is in or has passed since the last frame (text-reveal.ts).
 */
import { createLogger } from "../log.js";
import { pageMutationObserver, type PageMutationObserver } from "../dom.js";
import { onDiscard } from "../feed/ticking.js";
import type { DrawnRow } from "../metaprompt-tree.js";
import { asWork } from "../work-ledger.js";
import { reconcileChildren, reconcileRange } from "./reconcile.js";
import {
  UNREVEALED_ATTRIBUTE,
  applyTextReveal,
  clearNodeReveal,
  clearTextReveal,
  elementRevealed,
  fullTextOf,
  nodeText,
  revealNode,
  type RevealWindow,
} from "./text-reveal.js";

const log = createLogger("webapp.bubble.slot-draw");

/** One block of a slot's prose as HTML: markdown drawn straight into the slot, or a tree's rows in an element of their own. */
export type DrawnBlock =
  | { readonly container: null; readonly html: string }
  | { readonly container: string; readonly rows: readonly DrawnRow[] };

/** BLOCKS as one string of HTML. */
export function blocksHtml(blocks: readonly DrawnBlock[]): string {
  return blocks
    .map((block) =>
      block.container === null ? block.html : `<div class="${block.container}">${block.rows.map((row) => row.html).join("")}</div>`,
    )
    .join("");
}

/** The marks of one draw. */
export interface SlotDrawMarks {
  /** Runs over the changed lines alone; a slot without one draws whole every time. */
  readonly byLine?: (rendered: HTMLElement) => void;
  /** Each runs over the whole slot. */
  readonly whole: readonly ((rendered: HTMLElement) => void)[];
  /** What BYLINE reads beyond the lines it is handed: lines drawn under another basis are not kept. */
  readonly basis: string;
}

/** How much of a line a reveal shows now: all of it, none of it, or a cut inside it. */
type Shown = "whole" | "hidden" | "cut";

/** One live node a row is drawn as: a tree line, a code block, or a top-level node of markdown. */
interface Part {
  readonly node: ChildNode;
  /** How many characters its text holds, whole. */
  readonly length: number;
  shown: Shown;
}

/** One row as it stands in the slot. */
interface LiveRow {
  readonly html: string;
  readonly parts: readonly Part[];
}

/** One block as it stands: its rows, in the element CONTAINER names or straight in the slot (HOST). */
interface LiveBlock {
  readonly container: string | null;
  readonly host: Element;
  readonly rows: readonly LiveRow[];
}

/** One row rendered and marked, not yet placed. */
interface FreshRow {
  readonly html: string;
  readonly nodes: readonly ChildNode[];
}

/** One block rendered, not yet placed: ROOT holds its rows' nodes and nothing else. */
interface FreshBlock {
  readonly container: string | null;
  readonly root: HTMLElement;
  readonly rows: readonly FreshRow[];
}

/** A run of rows that changed: the live ones from HAVE to HAVEEND give way to the new ones from WANT to WANTEND. */
interface ChangedRun {
  readonly have: number;
  readonly haveEnd: number;
  readonly want: number;
  readonly wantEnd: number;
}

/** BLOCK's rows as this module compares them: a markdown block is one row, of as many nodes as it draws. */
function rowsOf(block: DrawnBlock): readonly { readonly html: string; readonly nodes: number | null }[] {
  return block.container === null ? [{ html: block.html, nodes: null }] : block.rows;
}

/** ROWS of a block of CONTAINER, parsed into an element of its own. */
function renderRows(doc: Document, container: string | null, rows: ReturnType<typeof rowsOf>): FreshBlock {
  const root = doc.createElement("div");
  if (container !== null) root.className = container;
  root.innerHTML = rows.map((row) => row.html).join("");
  const nodes = Array.from(root.childNodes);
  let at = 0;
  const fresh = rows.map((row): FreshRow => {
    const from = at;
    at = row.nodes === null ? nodes.length : at + row.nodes;
    return { html: row.html, nodes: nodes.slice(from, at) };
  });
  if (at !== nodes.length) {
    log.error("a tree's rows drew another number of elements than they said", {
      operation: "bubble.slot-draw.row-nodes",
      context: { said: at, drew: nodes.length, rows: rows.length },
    });
    throw new Error(`slot draw: a tree's rows said ${at} elements and drew ${nodes.length}`);
  }
  return { container, root, rows: fresh };
}

/** Whether PARENT's children are exactly NODES, in order. */
function holdsExactly(parent: Node, nodes: Iterable<ChildNode>): boolean {
  let at = parent.firstChild;
  for (const node of nodes) {
    if (at !== node) return false;
    at = node.nextSibling;
  }
  return at === null;
}

/** The drawn prose of one markdown slot. */
export class SlotDraw {
  /** The blocks as they stand, or null while their rows cannot be told apart in the slot. */
  private blocks: readonly LiveBlock[] | null = null;
  /** The basis of the marks the lines that stand were drawn under, or null when the next draw must be a whole one. */
  private basis: string | null = null;
  /** Watches the slot while its lines are kept, or null while they are not. */
  private watch: PageMutationObserver | null = null;
  /** Every node of the slot someone else changed, or changed something under, since the last draw. */
  private readonly touched = new Set<Node>();
  /** How many characters the drawn text holds, or undefined before the first draw. */
  private length: number | undefined;

  constructor(private readonly slot: HTMLElement) {}

  /** The slot's whole rendered text, whatever a reveal shows of it, or undefined before the first draw. */
  text(): string | undefined {
    return this.length === undefined ? undefined : fullTextOf(this.slot);
  }

  /** How many characters `text` holds. */
  textLength(): number | undefined {
    return this.length;
  }

  /** Bring the slot in line with BLOCKS under MARKS, showing what WINDOW reveals (undefined: all of it). */
  draw(blocks: readonly DrawnBlock[], marks: SlotDrawMarks, window: RevealWindow | undefined): void {
    this.writing(() => {
      this.blocks = this.drawChanged(blocks, marks) ?? this.drawWhole(blocks, marks);
    });
    this.touched.clear();
    // What a whole-slot mark wrote is in no row's HTML, so the draw after it cannot go by them.
    this.basis = marks.byLine === undefined || marks.whole.length > 0 ? null : marks.basis;
    if (this.basis === null) this.unwatch();
    else this.watchSlot();
    this.length =
      this.blocks === null
        ? fullTextOf(this.slot).length
        : this.blocks.reduce((total, block) => total + block.rows.reduce((sum, row) => sum + textLengthOf(row), 0), 0);
    this.reveal(window);
  }

  /** Show what WINDOW reveals of the drawn text (undefined: all of it); nothing before the first draw. */
  reveal(window: RevealWindow | undefined): void {
    this.writing(() => this.showOnly(window));
  }

  /** `reveal`, unwatched. */
  private showOnly(window: RevealWindow | undefined): void {
    if (this.length === undefined) return;
    if (this.blocks === null) {
      if (window === undefined) clearTextReveal(this.slot);
      else applyTextReveal(this.slot, window.shown, window.tailFrom);
      return;
    }
    let at = 0;
    for (const block of this.blocks) {
      const start = at;
      for (const row of block.rows) {
        for (const part of row.parts) {
          revealPart(part, at, window);
          at += part.length;
        }
      }
      if (block.container !== null) {
        block.host.toggleAttribute(UNREVEALED_ATTRIBUTE, window !== undefined && !elementRevealed(start, at, window));
      }
    }
  }

  /** Run WRITE, this module's own change to the slot, which `touched` never holds. */
  private writing(write: () => void): void {
    this.touch(this.watch?.takeRecords() ?? []);
    write();
    this.watch?.takeRecords();
  }

  /** Note every line RECORDS changed. A tree's own element is no line: one written on is put right by a whole draw. */
  private touch(records: readonly MutationRecord[]): void {
    for (const { target, type } of records) {
      if (type === "attributes" && this.blocks?.some(({ container, host }) => container !== null && host === target)) this.basis = null;
      for (let node: Node | null = target; node !== null && node !== this.slot; node = node.parentNode) this.touched.add(node);
    }
  }

  /** Watch the slot, until it is discarded or draws whole. */
  private watchSlot(): void {
    if (this.watch !== null) return;
    this.watch = pageMutationObserver(
      this.slot.ownerDocument,
      asWork("observer", "slot-lines", (records: MutationRecord[]) => this.touch(records)),
    );
    this.watch.observe(this.slot, { subtree: true, childList: true, characterData: true, attributes: true });
    onDiscard(this.slot, this.unwatch);
  }

  /** Stop watching the slot, whose next draw is then a whole one. */
  private readonly unwatch = (): void => {
    this.watch?.disconnect();
    this.watch = null;
    this.basis = null;
  };

  /** Draw BLOCKS whole. Answers what stands, or null when its rows cannot be told apart from here on. */
  private drawWhole(blocks: readonly DrawnBlock[], marks: SlotDrawMarks): readonly LiveBlock[] | null {
    const doc = this.slot.ownerDocument;
    const target = doc.createElement("div");
    const fresh = blocks.map((block) => renderRows(doc, block.container, rowsOf(block)));
    for (const { container, root } of fresh) target.append(...(container === null ? Array.from(root.childNodes) : [root]));
    const top = Array.from(target.childNodes);
    marks.byLine?.(target);
    for (const mark of marks.whole) mark(target);
    // A mark that moved a row's own nodes left rows nothing can find again.
    const told =
      holdsExactly(target, top) &&
      fresh.every(({ container, root, rows }) => container === null || holdsExactly(root, rows.flatMap((row) => row.nodes)));
    // The reconcile compares whole text with whole text, so a revealing slot
    // is restored first and cut again after.
    clearTextReveal(this.slot);
    reconcileChildren(this.slot, target);
    if (!told) return null;
    const live = Array.from(this.slot.childNodes);
    let at = 0;
    return fresh.map(({ container, rows }): LiveBlock => {
      const host = container === null ? this.slot : live[at++];
      if (!(host instanceof Element)) {
        log.error("a tree's element was reconciled to a node that is none", {
          operation: "bubble.slot-draw.tree-element",
          context: { node: host.nodeName },
        });
        throw new Error("slot draw: a tree's element was reconciled to a node that is none");
      }
      const nodes = container === null ? live : Array.from(host.childNodes);
      let from = container === null ? at : 0;
      const standing = rows.map((row): LiveRow => {
        const parts = nodes.slice(from, from + row.nodes.length).map(partOf);
        from += row.nodes.length;
        return { html: row.html, parts };
      });
      if (container === null) at = from;
      return { container, host, rows: standing };
    });
  }

  /**
   * Draw only what BLOCKS changed since the last draw. Answers what stands now,
   * or null, nothing touched, when the draw must be a whole one.
   */
  private drawChanged(blocks: readonly DrawnBlock[], marks: SlotDrawMarks): readonly LiveBlock[] | null {
    const last = this.blocks;
    if (last === null || marks.byLine === undefined || marks.whole.length > 0 || last.length !== blocks.length) return null;
    if (this.basis !== marks.basis) return null;
    if (!blocks.every((block, i) => block.container === last[i].container) || !this.stands(last)) return null;

    // Everything is rendered before anything is touched.
    const doc = this.slot.ownerDocument;
    const plans = blocks.map((block, i) => {
      const rows = rowsOf(block);
      const runs = changedRuns(last[i].rows, rows, this.touched).map((run) => ({
        run,
        fresh: renderRows(doc, block.container, rows.slice(run.want, run.wantEnd)),
      }));
      return { live: last[i], runs };
    });
    for (const { fresh } of plans.flatMap((plan) => plan.runs)) {
      const target = doc.createElement("div");
      if (fresh.container === null) {
        // Markdown stands in no element of its own: its nodes are marked where they are.
        marks.byLine(fresh.root);
      } else {
        target.append(fresh.root);
        marks.byLine(target);
      }
      if (!holdsExactly(fresh.root, fresh.rows.flatMap((row) => row.nodes))) return null;
    }

    return plans.map(({ live, runs }): LiveBlock => {
      if (runs.length === 0) return live;
      const rows: LiveRow[] = [];
      let kept = 0;
      for (const { run, fresh } of runs) {
        rows.push(...live.rows.slice(kept, run.have));
        kept = run.haveEnd;
        const have = live.rows.slice(run.have, run.haveEnd).flatMap((row) => row.parts.map((part) => part.node));
        const want = fresh.rows.flatMap((row) => row.nodes);
        for (const node of have) clearNodeReveal(node);
        const previous = rows.at(-1)?.parts.at(-1)?.node;
        const before = have.length > 0 ? have[have.length - 1].nextSibling : previous === undefined ? live.host.firstChild : previous.nextSibling;
        const nodes = reconcileRange(live.host, have, want, before);
        let at = 0;
        for (const row of fresh.rows) {
          rows.push({ html: row.html, parts: nodes.slice(at, at + row.nodes.length).map(partOf) });
          at += row.nodes.length;
        }
      }
      rows.push(...live.rows.slice(kept));
      return { ...live, rows };
    });
  }

  /**
   * Whether every node of LAST is still where it was drawn, and none stands
   * beside them. A markdown block that drew no node has no place to grow from,
   * so it does not stand either.
   */
  private stands(last: readonly LiveBlock[]): boolean {
    const nodesOf = (block: LiveBlock): ChildNode[] => block.rows.flatMap((row) => row.parts.map((part) => part.node));
    const top = last.flatMap((block): ChildNode[] => (block.container === null ? nodesOf(block) : [block.host]));
    return (
      holdsExactly(this.slot, top) &&
      last.every((block) => (block.container === null ? nodesOf(block).length > 0 : holdsExactly(block.host, nodesOf(block))))
    );
  }
}

/** How many characters ROW's text holds. */
function textLengthOf(row: LiveRow): number {
  return row.parts.reduce((total, part) => total + part.length, 0);
}

/** NODE, just drawn and showing all its text, as a part. */
function partOf(node: ChildNode): Part {
  return { node, length: nodeText(node).length, shown: "whole" };
}

/**
 * Show what WINDOW reveals of PART, whose text starts at position START. A part
 * that shows all of its text, or none of it, already does is not walked.
 */
function revealPart(part: Part, start: number, window: RevealWindow | undefined): void {
  const end = start + part.length;
  if (window === undefined || window.shown >= end || start >= window.tailFrom) {
    if (part.shown !== "whole") clearNodeReveal(part.node);
    part.shown = "whole";
    return;
  }
  // Strictly outside both cuts: a textless element shows when a cut reaches it.
  const hidden = window.shown < start && end < window.tailFrom;
  if (hidden && part.shown === "hidden") return;
  revealNode(part.node, start, window);
  part.shown = hidden ? "hidden" : "cut";
}

/**
 * The runs of rows in which WANT differs from HAVE, in order, a row of HAVE
 * standing on a node TOUCHED holds counted as different: the rows the two
 * share at the start and at the end are left out, and so is every row between
 * them that stands at its own place counted from the start.
 */
function changedRuns(
  have: readonly LiveRow[],
  want: readonly { readonly html: string }[],
  touched: ReadonlySet<Node>,
): ChangedRun[] {
  const same = (live: LiveRow, row: { readonly html: string }): boolean =>
    live.html === row.html && !live.parts.some((part) => touched.has(part.node));
  const most = Math.min(have.length, want.length);
  let tail = 0;
  let head = 0;
  while (head < most && same(have[head], want[head])) head++;
  while (tail < most - head && same(have[have.length - 1 - tail], want[want.length - 1 - tail])) tail++;
  const [haveEnd, wantEnd] = [have.length - tail, want.length - tail];
  const runs: ChangedRun[] = [];
  let from = head;
  for (let at = head; at < Math.min(haveEnd, wantEnd); at++) {
    if (!same(have[at], want[at])) continue;
    if (at > from) runs.push({ have: from, haveEnd: at, want: from, wantEnd: at });
    from = at + 1;
  }
  if (from < haveEnd || from < wantEnd) runs.push({ have: from, haveEnd, want: from, wantEnd });
  return runs;
}
