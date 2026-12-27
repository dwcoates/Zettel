// @vitest-environment jsdom
/** Which of a page's rows are placed before its first frame. See src/feed/tail-first.ts. */
import { describe, expect, it } from "vitest";

import type { FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { OPENING_ROWS, OPENING_VIEWS, WaitingRows, piecesOf, rowsMissing, type PageRow } from "../../src/feed/tail-first.js";
import { finalResponseRow, responseRow, toolCallRow, turnEndedRow, userPromptRow } from "./harness.js";

/** ROWS as a page places them. */
const placed = (rows: readonly FeedRow[]): PageRow[] =>
  rows.map((row) => ({ row, id: row.id?.value ?? "", key: row.order?.key ?? "" }));

/** The ids of each piece ROWS are cut into. */
const cut = (rows: readonly FeedRow[]): string[][] => piecesOf(placed(rows)).map((piece) => piece.map(({ id }) => id));

/** N plain rows, each a piece of its own. */
const plain = (n: number): FeedRow[] => Array.from({ length: n }, (_, i) => responseRow(`r${i}`));

const ids = (rows: readonly PageRow[]): string[] => rows.map(({ id }) => id);

describe("rowsMissing", () => {
  it("answers none once the rows are as tall as the opening's views", () => {
    expect(rowsMissing(100, 100 * OPENING_VIEWS, 5)).toBe(0);
  });

  it("answers as many as the height of the rows so far says", () => {
    // Four rows of 10px leave 260 of 300px.
    expect(rowsMissing(200, 40, 4)).toBe(26);
  });

  it("counts a row that would only partly be missing", () => {
    // Ten rows of 13px leave 170 of 300px: thirteen rows, and a part of one.
    expect(rowsMissing(200, 130, 10)).toBe(14);
  });

  it("answers no fewer than the least a pass adds", () => {
    expect(rowsMissing(200, 299, 5)).toBe(OPENING_ROWS);
  });

  it("answers every row when the rows have no height to judge by", () => {
    expect(rowsMissing(200, 0, 4)).toBe(Number.POSITIVE_INFINITY);
  });
});

describe("piecesOf", () => {
  it("answers no piece for a page of no rows", () => {
    expect(cut([])).toEqual([]);
  });

  it("cuts between rows that stand alone", () => {
    expect(cut([userPromptRow("p", "hi"), responseRow("a"), responseRow("b")])).toEqual([["p"], ["a"], ["b"]]);
  });

  it("keeps a run of final responses whole", () => {
    expect(cut([responseRow("a"), finalResponseRow("b"), finalResponseRow("c")])).toEqual([["a"], ["b", "c"]]);
  });

  it("keeps a group of tool cards whole", () => {
    const rows = [toolCallRow("a", "returned"), toolCallRow("b", "returned"), responseRow("c")];
    expect(cut(rows)).toEqual([["a", "b"], ["c"]]);
  });

  it("keeps a row with the container it nests in, and what lies between them", () => {
    const rows = [responseRow("a"), responseRow("box"), responseRow("b"), responseRow("nested", "x", "box"), responseRow("c")];
    expect(cut(rows)).toEqual([["a"], ["box", "b", "nested"], ["c"]]);
  });

  it("keeps an ended turn with the answer it ended on", () => {
    const rows = [responseRow("answer"), userPromptRow("p", "hi"), turnEndedRow("end", "t", "concluded", "answer"), responseRow("c")];
    expect(cut(rows)).toEqual([["answer", "p", "end"], ["c"]]);
  });

  it("cuts beside an ended turn that names no answer", () => {
    expect(cut([responseRow("a"), turnEndedRow("end", "t")])).toEqual([["a"], ["end"]]);
  });

  it("cuts beside a turn that ended in an error", () => {
    expect(cut([responseRow("a"), turnEndedRow("end", "t", "errored")])).toEqual([["a"], ["end"]]);
  });

  it("ignores a container the page does not hold", () => {
    expect(cut([responseRow("a"), responseRow("nested", "x", "older")])).toEqual([["a"], ["nested"]]);
  });
});

describe("WaitingRows", () => {
  it("holds every row of the page at first", () => {
    const waiting = new WaitingRows(placed(plain(3)));
    expect([waiting.size, waiting.holds("r0"), waiting.holds("r2"), waiting.holds("other")]).toEqual([3, true, true, false]);
  });

  it("gives the newest rows, oldest first", () => {
    expect(ids(new WaitingRows(placed(plain(5))).takeNewest(2))).toEqual(["r3", "r4"]);
  });

  it("holds no row it has given", () => {
    // Arrange
    const waiting = new WaitingRows(placed(plain(5)));
    // Act
    waiting.takeNewest(2);
    // Assert
    expect([waiting.size, waiting.holds("r4"), waiting.holds("r2")]).toEqual([3, false, true]);
  });

  it("gives the rows above those it gave before", () => {
    // Arrange
    const waiting = new WaitingRows(placed(plain(5)));
    waiting.takeNewest(2);
    // Act
    const next = waiting.takeNewest(2);
    // Assert
    expect(ids(next)).toEqual(["r1", "r2"]);
  });

  it("gives more than it was asked for rather than cut a group in two", () => {
    const rows = [responseRow("a"), toolCallRow("b", "returned"), toolCallRow("c", "returned")];
    expect(ids(new WaitingRows(placed(rows)).takeNewest(1))).toEqual(["b", "c"]);
  });

  it("gives all it holds when asked for more", () => {
    const waiting = new WaitingRows(placed(plain(3)));
    expect([ids(waiting.takeNewest(Number.POSITIVE_INFINITY)), waiting.size]).toEqual([["r0", "r1", "r2"], 0]);
  });

  it("gives nothing once it is empty", () => {
    expect(new WaitingRows([]).takeNewest(4)).toEqual([]);
  });

  it("lets every waiting row go, and says how many", () => {
    // Arrange
    const waiting = new WaitingRows(placed(plain(5)));
    waiting.takeNewest(2);
    // Act
    const dropped = waiting.drop();
    // Assert
    expect([dropped, waiting.size, waiting.holds("r0"), waiting.takeNewest(1)]).toEqual([3, 0, false, []]);
  });
});
