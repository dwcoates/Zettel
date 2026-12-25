// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { reconcileChildren, reconcileRange } from "../../src/bubble/reconcile.js";

/** A detached element holding HTML. */
function el(html: string): HTMLElement {
  const root = document.createElement("div");
  root.innerHTML = html;
  return root;
}

describe("reconcileChildren", () => {
  it.each([
    { name: "patches changed text", have: "<p>a</p>", want: "<p>b</p>" },
    { name: "replaces an element of another tag", have: "<p>a</p>", want: "<h1>a</h1>" },
    { name: "replaces an element of other attributes", have: '<p class="x">a</p>', want: '<p class="y">a</p>' },
    { name: "replaces an element with an attribute more", have: "<p>a</p>", want: '<p title="t">a</p>' },
    { name: "appends what is new", have: "<p>a</p>", want: "<p>a</p><p>b</p>" },
    { name: "removes what is gone", have: "<p>a</p><p>b</p>", want: "<p>a</p>" },
    { name: "patches deep inside", have: "<ul><li>a</li></ul>", want: "<ul><li>a<b>c</b></li><li>d</li></ul>" },
    { name: "replaces text with an element", have: "a", want: "<i>a</i>" },
    { name: "empties", have: "<p>a</p>", want: "" },
  ])("$name", ({ have, want }) => {
    // Arrange
    const live = el(have);
    // Act
    reconcileChildren(live, el(want));
    // Assert
    expect(live.innerHTML).toBe(want);
  });

  it("keeps the node of an element that did not change", () => {
    // Arrange
    const live = el("<p>a</p><p>b</p>");
    const first = live.firstChild;
    // Act
    reconcileChildren(live, el("<p>a</p><p>c</p>"));
    // Assert
    expect(live.firstChild).toBe(first);
  });

  it("keeps the node of an element whose text grew", () => {
    // Arrange
    const live = el("<p>a</p>");
    const first = live.firstChild;
    // Act
    reconcileChildren(live, el("<p>ab</p>"));
    // Assert
    expect(live.firstChild).toBe(first);
  });
});

describe("reconcileRange", () => {
  it.each([
    { name: "grows a run before the node it is given", have: [1, 2], want: "<i>B</i><i>x</i>", all: "<i>a</i><i>B</i><i>x</i><i>c</i>" },
    { name: "shrinks a run", have: [0, 2], want: "<i>z</i>", all: "<i>z</i><i>c</i>" },
    { name: "fills an empty run", have: [2, 2], want: "<i>n</i>", all: "<i>a</i><i>b</i><i>n</i><i>c</i>" },
  ])("$name, touching nothing beside it", ({ have: [from, to], want, all }) => {
    // Arrange
    const live = el("<i>a</i><i>b</i><i>c</i>");
    const nodes = Array.from(live.childNodes);
    // Act
    const standing = reconcileRange(live, nodes.slice(from, to), Array.from(el(want).childNodes), nodes[to] ?? null);
    // Assert
    expect([live.innerHTML, standing.map((node) => (node as Element).outerHTML).join("")]).toEqual([all, want]);
  });
});
