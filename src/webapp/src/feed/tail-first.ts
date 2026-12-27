/**
 * tail-first — WHICH OF A PAGE'S ROWS ARE PLACED BEFORE ITS FIRST FRAME, and
 * which wait for the frames after it.
 *
 * A feed opens at its tail, so of a daemon page of 30 to 60 rows only the
 * newest few are in view, yet the first frame waited for every one of them to
 * be drawn: 199 ms for a page of 40 rows holding five long trees (headless
 * WebKit, 2026-12-24). So the newest rows are placed first, enough to fill the
 * view and a little more, and the rest of the same page is placed above them
 * over the frames that follow (feed-view.ts, `placeOpening`).
 *
 * This module holds the arithmetic, and the rows while they wait. It draws
 * nothing, and it never decides when: the feed controller does.
 *
 * A PAGE IS CUT ONLY WHERE NOTHING CROSSES THE CUT (`WaitingRows`). Rows the
 * arranger draws as one (a run of final responses, a group of tool cards) are
 * keyed by their first member, so a cut inside one would draw it twice, under
 * two keys, and lose the reader's tab. A row that names another row of the page
 * (the container it nests in, the answer its turn ended on) finds it only when
 * it is drawn already.
 */
import type { FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { arrangedFrom } from "./renderers.js";

/** One row of a daemon page, with the two facts it is placed by. */
export interface PageRow {
  readonly row: FeedRow;
  readonly id: string;
  readonly key: string;
}

/**
 * The fewest rows placed before the height is read, and the fewest each later
 * pass adds. A tree is drawn in about 20 ms and a plain row in about 1, so a
 * larger first pass costs a page of trees more than the layout it saves.
 */
export const OPENING_ROWS = 4;

/**
 * How many views of rows stand in the first frame: the one in view, and half of
 * another, so a row that settles shorter than it was first laid out (a thinking
 * bubble closing to its one line) uncovers no blank.
 */
export const OPENING_VIEWS = 1.5;

/**
 * How many more rows fill a VIEW px tall view, when ROWS rows stand HEIGHT px
 * tall: as many as the rows placed so far say are missing, at least
 * `OPENING_ROWS`, so a page is laid out as few times as possible. None once
 * `OPENING_VIEWS` views stand. Rows with no height say nothing about how many
 * are missing, so all of them are.
 */
export function rowsMissing(view: number, height: number, rows: number): number {
  const missing = view * OPENING_VIEWS - height;
  if (missing <= 0) return 0;
  if (height <= 0) return Number.POSITIVE_INFINITY;
  return Math.max(OPENING_ROWS, Math.ceil(missing / (height / rows)));
}

/** The rows ROW names that must be drawn before it: its container, and the answer its turn ended on. */
export function namedBy(row: FeedRow): string[] {
  const named: string[] = [];
  if (row.parent?.row !== undefined) named.push(row.parent.row.value);
  if (row.row.case === "turnEnded") {
    const outcome = row.row.value.outcome;
    if (outcome.case === "concluded" && outcome.value.answer !== undefined) named.push(outcome.value.answer.value);
  }
  return named;
}

/**
 * PAGE cut into the fewest rows that can be placed on their own, oldest first:
 * no run, no group and no row naming another crosses from one to the next.
 */
export function piecesOf(page: readonly PageRow[]): PageRow[][] {
  const rows = page.map((placed) => placed.row);
  const at = new Map(page.map((placed, i) => [placed.id, i]));
  const starts: number[] = [];
  for (let i = 0; i < rows.length; i = arrangedFrom(rows, i).end) starts.push(i);
  // THE OLDEST ROW NAMED BY ROW I OR ANY NEWER ONE: a cut at I stands only when
  // that is no older than I.
  const oldestNamed: number[] = [];
  let oldest = rows.length;
  for (let i = rows.length - 1; i >= 0; i -= 1) {
    for (const id of namedBy(rows[i])) oldest = Math.min(oldest, at.get(id) ?? oldest);
    oldestNamed[i] = oldest;
  }
  const cuts = starts.filter((start) => start === 0 || oldestNamed[start] >= start);
  return cuts.map((start, i) => page.slice(start, cuts[i + 1] ?? page.length));
}

/** A page's rows that are not placed yet, taken newest first in whole pieces (`piecesOf`). */
export class WaitingRows {
  private readonly pieces: PageRow[][];
  private readonly ids: Set<string>;

  constructor(page: readonly PageRow[]) {
    this.pieces = piecesOf(page);
    this.ids = new Set(page.map((placed) => placed.id));
  }

  /** How many rows wait. */
  get size(): number {
    return this.ids.size;
  }

  /** Whether the row ID waits. */
  holds(id: string): boolean {
    return this.ids.has(id);
  }

  /** Take the newest ATLEAST rows that wait, and what no cut parts from them, oldest first. */
  takeNewest(atLeast: number): PageRow[] {
    const taken: PageRow[][] = [];
    let count = 0;
    for (let piece = this.pieces.pop(); piece !== undefined; piece = this.pieces.pop()) {
      taken.unshift(piece);
      count += piece.length;
      if (count >= atLeast) break;
    }
    const rows = taken.flat();
    for (const placed of rows) this.ids.delete(placed.id);
    return rows;
  }

  /** Let every row that still waits go; answers how many there were. */
  drop(): number {
    const dropped = this.ids.size;
    this.pieces.length = 0;
    this.ids.clear();
    return dropped;
  }
}
