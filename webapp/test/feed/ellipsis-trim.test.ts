// @vitest-environment jsdom
/**
 * ellipsis-trim — a one-line clamp's `…` follows a word character (owner
 * request, 2026-10-15). The arithmetic is pinned here over hand-laid
 * characters, and the DOM geometry over stubbed rects; where the real engine
 * puts the `…` is test/webkit/ellipsis-trim.webkit.test.ts's.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ELLIPSIS_TRIMMED_ATTRIBUTE,
  ELLIPSIS_TRIM_PROPERTY,
  ELLIPSIS_TRIM_SLACK,
  ELLIPSIS_TRIM_UNMEASURABLE,
  RECT_SNAP,
  clearEllipsisTrim,
  domClampGeometry,
  ellipsisTrim,
  isTrimmable,
  type CharPlace,
  type ClampChars,
  type ClampGeometry,
  measureEllipsisTrim,
  wearEllipsisTrim,
} from "../../src/feed/ellipsis-trim.js";
import { captureLogRecords, forwardedRecord } from "../log-capture.js";

/** A clamp's characters that count what was asked of them. */
interface CountedChars extends ClampChars {
  /** How many boxes were asked for. */
  measured(): number;
  /** How many characters of the text were read, from its start. */
  reached(): number;
}

/** TEXT's characters, each laid out where PLACES says. */
function placed(text: string, places: readonly CharPlace[]): CountedChars {
  const chars = [...text];
  let measured = 0;
  let reached = 0;
  return {
    ch: (index) => {
      reached = Math.max(reached, Math.min(index + 1, chars.length));
      return chars[index];
    },
    end: (index) => chars.slice(0, index + 1).join("").length,
    placeOf: (index) => {
      measured++;
      return places[index];
    },
    measured: () => measured,
    reached: () => reached,
  };
}

/** Each character of TEXT 10px wide from x = 0, so its right edge is 10 per character. */
function laid(text: string): CountedChars {
  return placed(
    text,
    [...text].map((_, i) => ({ on: "first", right: (i + 1) * 10 })),
  );
}

/** The `…`'s width in these fixtures. */
const ELLIPSIS_PX = 10;

afterEach(() => {
  vi.restoreAllMocks();
});

describe("isTrimmable: what may never stand right before the `…`", () => {
  it.each([
    ["a space", " ", true],
    ["a tab", "\t", true],
    ["a no-break space", " ", true],
    ["a period", ".", true],
    ["a comma", ",", true],
    ["a hyphen", "-", true],
    ["a letter", "a", false],
    ["a digit", "7", false],
    ["a slash", "/", false],
    ["a closing paren", ")", false],
  ] as const)("%s is trimmable: %s", (_label, ch, trimmable) => {
    // Arrange / Act / Assert
    expect(isTrimmable(ch)).toBe(trimmable);
  });
});

describe("ellipsisTrim: how far a line narrows", () => {
  it.each([
    ["a space", "hello world and", 130, 120 - 110],
    ["a period", "hello world. and", 130, 120 - 110],
    ["a comma", "hello world, and", 130, 120 - 110],
    ["a hyphen", "hello world-and", 130, 120 - 110],
    ["a run of all four", "hello world., - and", 160, 150 - 110],
  ] as const)("moves a cut after %s back to the word before it", (_label, text, right, room) => {
    // Arrange -- RIGHT fits the run but not the word after it beside the `…`.
    const chars = laid(text);

    // Act
    const trim = ellipsisTrim(chars, right, ELLIPSIS_PX);

    // Assert -- the line now ends just past "world…" and its slack.
    expect(trim).toBe(room - ELLIPSIS_TRIM_SLACK);
  });

  it("leaves a cut after a word character alone", () => {
    // Arrange -- "hello wo" fits beside the `…`, the next "r" does not.
    const chars = laid("hello world");

    // Act
    const trim = ellipsisTrim(chars, 95, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("leaves a line of nothing but trimmable characters alone", () => {
    // Arrange
    const chars = laid(". . . . . .");

    // Act
    const trim = ellipsisTrim(chars, 60, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("leaves a line alone when not even its first character fits beside the `…`", () => {
    // Arrange
    const chars = laid(" hello");

    // Act
    const trim = ellipsisTrim(chars, 15, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("reads a character measured up to a snap past the room as fitting", () => {
    // Arrange -- "hello " ends at 60, and 60 + 10 overruns 69.5 by less than a snap.
    const chars = laid("hello world");
    const right = 70 - RECT_SNAP + 0.5;

    // Act
    const trim = ellipsisTrim(chars, right, ELLIPSIS_PX);

    // Assert -- the space counted as kept, so the line narrows back to "hello".
    expect(trim).toBe(right - (50 + ELLIPSIS_PX + ELLIPSIS_TRIM_SLACK));
  });

  it("never answers a negative trim", () => {
    // Arrange -- a narrow space fits within its snap, and the kept "a"'s slack overruns the edge.
    const chars = placed("a ", [
      { on: "first", right: 10 },
      { on: "first", right: 10.4 },
    ]);

    // Act
    const trim = ellipsisTrim(chars, 19.6, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("never reads a character on a later line as fitting", () => {
    // Arrange -- "hello " is the first line; "and" is laid out under it, further left.
    const first = [10, 20, 30, 40, 50, 60].map((right) => ({ on: "first" as const, right }));
    const chars = placed("hello and", [...first, { on: "later" }, { on: "later" }, { on: "later" }]);

    // Act
    const trim = ellipsisTrim(chars, 80, ELLIPSIS_PX);

    // Assert -- the cut is the space, so the line narrows back to "hello".
    expect(trim).toBe(80 - (50 + ELLIPSIS_PX + ELLIPSIS_TRIM_SLACK));
  });

  it("reads past characters with no box, at the cut and before the word it keeps", () => {
    // Arrange -- "ab" then hidden "xx", a space, collapsed whitespace, then "cd".
    const none = { on: "none" as const };
    const chars = placed("abxx  cd", [
      { on: "first", right: 10 },
      { on: "first", right: 20 },
      none,
      none,
      { on: "first", right: 30 },
      none,
      { on: "first", right: 40 },
      { on: "first", right: 50 },
    ]);

    // Act
    const trim = ellipsisTrim(chars, 42, ELLIPSIS_PX);

    // Assert -- the cut is the space at 30, and the word kept before it is "b" at 20.
    expect(trim).toBe(42 - (20 + ELLIPSIS_PX + ELLIPSIS_TRIM_SLACK));
  });

  it("leaves a right-to-left line, whose first character ends at its right edge, alone", () => {
    // Arrange
    const chars = placed(
      "ab cd",
      [50, 40, 30, 20, 10].map((right) => ({ on: "first", right })),
    );

    // Act
    const trim = ellipsisTrim(chars, 50, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("answers 0 for text with no laid-out character", () => {
    // Arrange
    const chars = placed("ab", [{ on: "none" }, { on: "none" }]);

    // Act
    const trim = ellipsisTrim(chars, 50, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("leaves the engine's cut alone where a right-to-left run straddles it", () => {
    // Arrange -- "a " then a run drawn right to left, whose first letter ends at 50 and last at 30.
    const chars = placed(
      "a xyz b",
      [10, 20, 50, 40, 30, 60, 70].map((right) => ({ on: "first", right })),
    );

    // Act -- the run's "x" does not fit beside the `…`, its "y" and "z" do.
    const trim = ellipsisTrim(chars, 50, ELLIPSIS_PX);

    // Assert -- the cut found is the run's own end, a word character.
    expect(trim).toBe(0);
  });

  it("leaves the engine's cut alone where a table's second cell follows the first one's second line", () => {
    // Arrange -- "a." over "c" in one cell, "e" beside "a." in the next.
    const chars = placed("a.ce", [
      { on: "first", right: 10 },
      { on: "first", right: 20 },
      { on: "later" },
      { on: "first", right: 40 },
    ]);

    // Act
    const trim = ellipsisTrim(chars, 60, ELLIPSIS_PX);

    // Assert
    expect(trim).toBe(0);
  });

  it("measures about twice the logarithm of the cut's place, not the line", () => {
    // Arrange -- each measurement shapes the character's whole line again.
    const chars = laid("word ".repeat(200));

    // Act -- the cut is the 500th character.
    ellipsisTrim(chars, 5_000, ELLIPSIS_PX);

    // Assert
    expect(chars.measured()).toBeLessThanOrEqual(20);
  });

  it("reads the text no further than twice the cut's place", () => {
    // Arrange -- a long message, of which 40 characters fit.
    const chars = laid("word ".repeat(2_000));

    // Act
    ellipsisTrim(chars, 410, ELLIPSIS_PX);

    // Assert
    expect(chars.reached()).toBeLessThanOrEqual(80);
  });
});

/** A geometry over CHARS, a content edge at RIGHT and the fixtures' `…`. */
function geometry(chars: ClampChars, right: number): ClampGeometry {
  return { chars: () => chars, contentRight: () => right, ellipsisWidth: () => ELLIPSIS_PX };
}

/** Trim CLAMP as a pass over it alone does, measured, then worn; answers how much of its text its line shows. */
function applyEllipsisTrim(clamp: HTMLElement, laidOut: ClampGeometry): number {
  const { trim, shown } = measureEllipsisTrim(clamp, 1, laidOut);
  wearEllipsisTrim(clamp, trim);
  return shown;
}

describe("a clamp's trim, measured, worn and cleared", () => {
  it("wears nothing while it is only measured", () => {
    // Arrange
    const clamp = document.createElement("div");

    // Act
    const { trim } = measureEllipsisTrim(clamp, 1, geometry(laid("hello world and"), 130));

    // Assert
    expect([trim, clamp.hasAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE)]).toEqual([10 - ELLIPSIS_TRIM_SLACK, false]);
  });

  it("sets the trim on a clamp whose cut follows a space", () => {
    // Arrange
    const clamp = document.createElement("div");

    // Act
    applyEllipsisTrim(clamp, geometry(laid("hello world and"), 130));

    // Assert
    expect(clamp.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe(`${10 - ELLIPSIS_TRIM_SLACK}px`);
  });

  it.each([
    ["trims", "hello world and", 130, 15],
    ["leaves as the engine cut it", "hello world", 95, 11],
    ["shows none of", "", 95, 0],
  ] as const)("answers how many characters run to the end of a line it %s", (_label, text, right, end) => {
    // Arrange
    const clamp = document.createElement("div");

    // Act / Assert
    expect(applyEllipsisTrim(clamp, geometry(laid(text), right))).toBe(end);
  });

  it("marks a clamp it trims, so its line may break anywhere", () => {
    // Arrange
    const clamp = document.createElement("div");

    // Act
    applyEllipsisTrim(clamp, geometry(laid("hello world and"), 130));

    // Assert
    expect(clamp.hasAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE)).toBe(true);
  });

  it("sets nothing on a clamp whose cut follows a word character", () => {
    // Arrange
    const clamp = document.createElement("div");

    // Act
    applyEllipsisTrim(clamp, geometry(laid("hello world"), 95));

    // Assert
    expect([clamp.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY), clamp.hasAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE)]).toEqual(["", false]);
  });

  it("measures nothing on a clamp with no text", () => {
    // Arrange
    const clamp = document.createElement("div");
    const contentRight = vi.fn(() => 100);
    const ellipsisWidth = vi.fn(() => ELLIPSIS_PX);

    // Act
    applyEllipsisTrim(clamp, { chars: () => laid(""), contentRight, ellipsisWidth });

    // Assert
    expect([contentRight.mock.calls.length, ellipsisWidth.mock.calls.length]).toEqual([0, 0]);
  });

  it("measures nothing else of a clamp whose text has no laid-out character", () => {
    // Arrange
    const clamp = document.createElement("div");
    const contentRight = vi.fn(() => 100);
    const ellipsisWidth = vi.fn(() => ELLIPSIS_PX);
    const chars = placed("ab", [{ on: "none" }, { on: "none" }]);

    // Act
    applyEllipsisTrim(clamp, { chars: () => chars, contentRight, ellipsisWidth });

    // Assert
    expect([contentRight.mock.calls.length, ellipsisWidth.mock.calls.length]).toEqual([0, 0]);
  });

  it("takes the mark off with the trim", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.setAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE, "");

    // Act
    clearEllipsisTrim(clamp);

    // Assert
    expect(clamp.hasAttribute(ELLIPSIS_TRIMMED_ATTRIBUTE)).toBe(false);
  });

  it("clears a trim", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.style.setProperty(ELLIPSIS_TRIM_PROPERTY, "4px");

    // Act
    clearEllipsisTrim(clamp);

    // Assert
    expect(clamp.style.getPropertyValue(ELLIPSIS_TRIM_PROPERTY)).toBe("");
  });
});

/** A rect at X..RIGHT on line LINE (16px tall), as a range answers it. */
function rect(left: number, right: number, line: number): DOMRect {
  return { left, right, width: right - left, top: line * 16, bottom: line * 16 + 16 } as DOMRect;
}

/** Every character of CLAMP's text and where it is laid out. */
function places(clamp: HTMLElement): [string, CharPlace][] {
  const chars = domClampGeometry.chars(clamp, 1);
  const read: [string, CharPlace][] = [];
  for (let i = 0, ch = chars.ch(0); ch !== undefined; ch = chars.ch(++i)) read.push([ch, chars.placeOf(i)]);
  return read;
}

describe("domClampGeometry.chars: where each character is laid out", () => {
  it("reads every text node in order and tells the second line from the first", () => {
    // Arrange -- "ab" then "c" on line 0, "d" on line 1, across two text nodes.
    const clamp = document.createElement("div");
    clamp.append("ab", Object.assign(document.createElement("b"), { textContent: "cd" }));
    const at: Record<string, DOMRect[]> = {
      a: [rect(0, 8, 0)],
      b: [rect(8, 16, 0)],
      c: [rect(16, 24, 0)],
      d: [rect(0, 8, 1)],
    };
    vi.spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
      return at[this.toString()] as unknown as DOMRectList;
    });

    // Act
    const line = places(clamp);

    // Assert
    expect(line).toEqual([
      ["a", { on: "first", right: 8 }],
      ["b", { on: "first", right: 16 }],
      ["c", { on: "first", right: 24 }],
      ["d", { on: "later" }],
    ]);
    const chars = domClampGeometry.chars(clamp, 1);
    expect([0, 1, 2].map((i) => chars.end(i))).toEqual([1, 2, 3]);
  });

  it("places a character by its inked rect, never by WebKit's zero-width one at the previous line's end", () => {
    // Arrange -- the "b" opening line 1 also answers an empty rect at line 0's end.
    const clamp = document.createElement("div");
    clamp.append("ab");
    const at: Record<string, DOMRect[]> = {
      a: [rect(0, 8, 0)],
      b: [rect(8, 8, 0), rect(0, 8, 1)],
    };
    vi.spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
      return at[this.toString()] as unknown as DOMRectList;
    });

    // Act
    const line = places(clamp);

    // Assert
    expect(line).toEqual([
      ["a", { on: "first", right: 8 }],
      ["b", { on: "later" }],
    ]);
  });

  it("places a character with no box, such as collapsed whitespace, nowhere", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("a  b");
    const at: Record<string, DOMRect[]> = {
      a: [rect(0, 8, 0)],
      " ": [],
      b: [rect(12, 20, 0)],
    };
    vi.spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
      return at[this.toString()] as unknown as DOMRectList;
    });

    // Act
    const line = places(clamp);

    // Assert
    expect(line.map(([ch, place]) => [ch, place.on])).toEqual([
      ["a", "first"],
      [" ", "none"],
      [" ", "none"],
      ["b", "first"],
    ]);
    expect(domClampGeometry.chars(clamp, 1).end(3)).toBe(4);
  });

  it("keeps a surrogate pair whole as one character", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("😀");
    vi.spyOn(Range.prototype, "getClientRects").mockReturnValue([rect(0, 14, 0)] as unknown as DOMRectList);

    // Act
    const line = places(clamp);

    // Assert
    expect(line).toEqual([["😀", { on: "first", right: 14 }]]);
    expect(domClampGeometry.chars(clamp, 1).end(0)).toBe(2);
  });
});

describe("domClampGeometry.chars: a clamp of several lines", () => {
  /** A clamp of five one-word lines, the text of line N being its digit N. */
  function fiveLines(): HTMLElement {
    const clamp = document.createElement("div");
    clamp.textContent = "01234";
    vi.spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
      return [rect(0, 8, Number(this.toString()))] as unknown as DOMRectList;
    });
    return clamp;
  }

  it.each([
    [1, ["first", "later", "later", "later", "later"]],
    [3, ["first", "first", "first", "later", "later"]],
    [7, ["first", "first", "first", "first", "first"]],
  ])("counts the characters of the %i shown lines as on them", (lines, want) => {
    // Arrange
    const chars = domClampGeometry.chars(fiveLines(), lines);
    // Act
    const on = [0, 1, 2, 3, 4].map((i) => chars.placeOf(i).on);
    // Assert
    expect(on).toEqual(want);
  });

  it("finds the third line past lines many characters long", () => {
    // Arrange -- ten characters a line, five lines.
    const clamp = document.createElement("div");
    clamp.textContent = "0000000000111111111122222222223333333333";
    vi.spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
      return [rect(0, 8, Number(this.toString()))] as unknown as DOMRectList;
    });
    const chars = domClampGeometry.chars(clamp, 3);
    // Act, Assert
    expect([chars.placeOf(29).on, chars.placeOf(30).on]).toEqual(["first", "later"]);
  });

  it("measures the shown length to the end of the last shown line, trimming nothing", () => {
    // Arrange
    const clamp = fiveLines();
    // Act
    const measured = measureEllipsisTrim(clamp, 3);
    // Assert
    expect(measured).toEqual({ trim: 0, shown: 3 });
  });
});

describe("domClampGeometry.chars: what is read, and when", () => {
  it("measures one character once, however often it is asked for", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("ab");
    const rects = vi.spyOn(Range.prototype, "getClientRects").mockReturnValue([rect(0, 8, 0)] as unknown as DOMRectList);
    const chars = domClampGeometry.chars(clamp, 1);

    // Act
    chars.placeOf(1);
    chars.placeOf(1);

    // Assert -- the "b" asked for, and the "a" that says which line is the first.
    expect(rects).toHaveBeenCalledTimes(2);
  });

  it("counts the units of every node up to a character's end, past nodes with no text", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("ab", document.createTextNode(""), "😀c");

    // Act
    const chars = domClampGeometry.chars(clamp, 1);

    // Assert
    expect([chars.end(2), chars.end(3)]).toEqual([4, 5]);
  });

  it("refuses to count to a character past the text", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("ab");

    // Act
    const end = (): number => domClampGeometry.chars(clamp, 1).end(2);

    // Assert
    expect(end).toThrow(/no character 2/);
  });

  it("answers no character past the text", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("ab", document.createElement("img"));

    // Act
    const past = domClampGeometry.chars(clamp, 1).ch(2);

    // Assert
    expect(past).toBeUndefined();
  });

  it("refuses to place a character past the text", () => {
    // Arrange
    const clamp = document.createElement("div");
    clamp.append("ab");

    // Act
    const place = (): CharPlace => domClampGeometry.chars(clamp, 1).placeOf(2);

    // Assert
    expect(place).toThrow(/no character 2/);
  });
});

/** Stub CLAMP's computed right border and padding. */
function computed(style: Partial<CSSStyleDeclaration>): void {
  vi.spyOn(window, "getComputedStyle").mockReturnValue(style as CSSStyleDeclaration);
}

describe("domClampGeometry.contentRight: the right edge of the content box", () => {
  it("is the box's right edge less its right border and padding", () => {
    // Arrange
    const clamp = document.createElement("div");
    vi.spyOn(clamp, "getBoundingClientRect").mockReturnValue({ right: 200 } as DOMRect);
    computed({ borderRightWidth: "2px", paddingRight: "10px" });

    // Act
    const right = domClampGeometry.contentRight(clamp);

    // Assert
    expect(right).toBe(188);
  });

  it("refuses a box whose padding is not a px length, and records it at error", async () => {
    // Arrange
    const capture = captureLogRecords();
    const clamp = document.createElement("div");
    clamp.className = "title-fold";
    computed({ borderRightWidth: "0px", paddingRight: "auto" });

    // Act
    const measure = (): number => domClampGeometry.contentRight(clamp);

    // Assert
    expect(measure).toThrow(/ellipsis trim unmeasurable/);
    const record = await forwardedRecord(capture, ELLIPSIS_TRIM_UNMEASURABLE);
    expect([record.level.case, record.context?.clamp, record.context?.padding]).toEqual([
      "error",
      "title-fold",
      "auto",
    ]);
  });
});

describe("domClampGeometry.ellipsisWidth: the `…` in the clamp's font", () => {
  it("measures the `…` in the clamp's computed font", () => {
    // Arrange
    // A document the geometry has not measured in yet, so no context is cached.
    const doc = document.implementation.createHTMLDocument("fresh");
    vi.spyOn(doc, "defaultView", "get").mockReturnValue(window);
    const clamp = doc.createElement("div");
    computed({ fontStyle: "italic", fontWeight: "400", fontSize: "13px", fontFamily: "Menlo" });
    const ctx = { font: "", measureText: vi.fn(() => ({ width: 9.5 })) };
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(ctx as unknown as CanvasRenderingContext2D);

    // Act
    const width = domClampGeometry.ellipsisWidth(clamp);

    // Assert
    expect([width, ctx.font, ctx.measureText.mock.calls[0]]).toEqual([9.5, "italic 400 13px Menlo", ["…"]]);
  });

  it("refuses a page with no 2D canvas, and records it at error", async () => {
    // Arrange -- a document the geometry has not measured in yet, so no context is cached.
    const capture = captureLogRecords();
    const doc = document.implementation.createHTMLDocument("canvasless");
    const clamp = doc.createElement("div");
    clamp.className = "bubble-body";
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);

    // Act
    const measure = (): number => domClampGeometry.ellipsisWidth(clamp);

    // Assert
    expect(measure).toThrow(/ellipsis trim unmeasurable/);
    const record = await forwardedRecord(capture, ELLIPSIS_TRIM_UNMEASURABLE);
    expect([record.level.case, record.context?.clamp]).toEqual(["error", "bubble-body"]);
  });

  it("refuses a clamp with no computed style, and records it at error", async () => {
    // Arrange -- a windowless document has a canvas but computes no style.
    const capture = captureLogRecords();
    const doc = document.implementation.createHTMLDocument("windowless");
    const clamp = doc.createElement("div");
    clamp.className = "title-fold";
    const ctx = { font: "", measureText: () => ({ width: 9.5 }) };
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(ctx as unknown as CanvasRenderingContext2D);

    // Act
    const measure = (): number => domClampGeometry.ellipsisWidth(clamp);

    // Assert
    expect(measure).toThrow(/ellipsis trim unmeasurable/);
    const record = await forwardedRecord(capture, ELLIPSIS_TRIM_UNMEASURABLE);
    expect([record.level.case, record.context?.cause]).toEqual(["error", "the clamp has no computed style"]);
  });
});
