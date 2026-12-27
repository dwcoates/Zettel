// @vitest-environment jsdom
/**
 * Whether a collapsed box still shows the line it was last measured with, told
 * from its text (src/feed/line-stands.ts). The line's own layout is a test's
 * word here ("the first N characters are on it"); that a line left standing is
 * the one WebKit would draw is line-stands.webkit.test.ts's.
 */
import { afterEach, describe, expect, it } from "vitest";
import { forgetLine, lineStands, rememberLine, takeLineTally } from "../../src/feed/line-stands.js";

afterEach(() => {
  document.body.replaceChildren();
  takeLineTally(document);
});

/** A thinking bubble's body holding HTML, in the document. */
function clampOf(html: string): HTMLElement {
  const bubble = document.createElement("div");
  bubble.className = "bubble md";
  bubble.setAttribute("data-variant", "thinking");
  const clamp = document.createElement("div");
  clamp.innerHTML = html;
  bubble.append(clamp);
  document.body.append(bubble);
  return clamp;
}

/** CLAMP with its line remembered as running to the end of LINE, its box as wide as WIDTHSETTLED says. */
function remembering(html: string, line: string, widthSettled = true): HTMLElement {
  const clamp = clampOf(html);
  rememberLine(clamp, (clamp.textContent ?? "").indexOf(line) + line.length, widthSettled);
  return clamp;
}

describe("a remembered line", () => {
  it("stands while only the text past the next word grows", () => {
    // Arrange
    const clamp = remembering("<p>one two three four</p>", "one two");

    // Act
    clamp.innerHTML = "<p>one two three four and more</p>\n<p>another</p>";

    // Assert
    expect(lineStands(clamp)).toBe(true);
  });

  it.each([
    ["a word on it changed", "<p>one TWO three four</p>"],
    ["the word past it changed", "<p>one two thin four</p>"],
    ["the word past it became markup", "<p>one two <em>three</em> four</p>"],
    ["a word on it became markup", "<p>one <b>two</b> three four</p>"],
    ["an attribute of an element on it changed", '<p class="said">one two three four</p>'],
    ["something was put before it", "<h2>Zero</h2><p>one two three four</p>"],
    ["the text was cut short", "<p>one two</p>"],
  ])("is to be measured once %s", (_label, html) => {
    // Arrange
    const clamp = remembering("<p>one two three four</p>", "one two");

    // Act
    clamp.innerHTML = html;

    // Assert
    expect(lineStands(clamp)).toBe(false);
  });

  it("is to be measured once its bubble becomes another kind", () => {
    // Arrange
    const clamp = remembering("<p>one two three four</p>", "one two");

    // Act
    clamp.parentElement?.setAttribute("data-variant", "response");

    // Assert
    expect(lineStands(clamp)).toBe(false);
  });

  it("is to be measured once it is forgotten", () => {
    // Arrange
    const clamp = remembering("<p>one two three four</p>", "one two");

    // Act
    forgetLine(clamp);

    // Assert
    expect(lineStands(clamp)).toBe(false);
  });

  it("replaces the one remembered before it, even when it cannot be remembered itself", () => {
    // Arrange
    const clamp = remembering("<p>one two three four</p>", "one two");

    // Act
    rememberLine(clamp, 0, true);

    // Assert
    expect(lineStands(clamp)).toBe(false);
  });
});

describe("a line that text past it could still move", () => {
  it.each([
    ["the word past it is still arriving", "<p>one two thr</p>"],
    ["nothing is past it yet", "<p>one two</p>"],
    ["it is a table's row, whose columns follow the rows below", "<table><tbody><tr><td>one two </td></tr><tr><td>three four</td></tr></tbody></table>"],
  ])("is measured every time: %s", (_label, html) => {
    expect(lineStands(remembering(html, "one two"))).toBe(false);
  });
});

/**
 * A box not fitted to its line is as wide as its longest one, up to its cap:
 * only a line that wrapped proves the box is at the cap already.
 */
describe("a line in a box not fitted to it", () => {
  it("stands when it wrapped", () => {
    expect(lineStands(remembering("<p>one <em>two</em> three four</p>", "one two", false))).toBe(true);
  });

  it.each([
    ["a paragraph's end", "<p>one two</p>\n<p>three four</p>"],
    ["a hard break", "<p>one two<br>three four</p>"],
    ["a line of preformatted text's end", '<div style="white-space: pre-wrap">one two\nthree four</div>'],
  ])("is measured every time when it ended at %s", (_label, html) => {
    expect(lineStands(remembering(html, "one two", false))).toBe(false);
  });

  it("stands all the same at a paragraph's end once the box is fitted to it", () => {
    expect(lineStands(remembering("<p>one two</p>\n<p>three four</p>", "one two", true))).toBe(true);
  });
});

describe("the page's tally of changed lines", () => {
  it("counts the lines that stood and those to be measured, from one taking to the next", () => {
    // Arrange
    const clamp = remembering("<p>one two three four</p>", "one two");
    lineStands(clamp);
    lineStands(clamp);
    forgetLine(clamp);
    lineStands(clamp);

    // Act
    const first = takeLineTally(document);
    const next = takeLineTally(document);

    // Assert
    expect([first, next]).toEqual([
      { measured: 1, stood: 2 },
      { measured: 0, stood: 0 },
    ]);
  });
});
