// @vitest-environment jsdom
// Every child the page empties out of a node is freed. See src/removed-children.ts.
//
// The unit suites' DOM frees them either way, so these pin what makes the
// installed WebKit free them (each child is removed on its own) and that
// nothing else about the four writes changes. Whether that WebKit frees them is
// test/retention/removed-children.mjs's to say.
import { afterEach, describe, expect, it } from "vitest";
import { releaseRemovedChildren } from "../src/removed-children";

/** A window with constructors, and so prototypes, of its own. */
type FrameWindow = Window & typeof globalThis;

/** A frame's window, so the shared one's prototypes stay as the environment made them. */
function makeWindow(released = true): FrameWindow {
  const frame = document.createElement("iframe");
  document.body.append(frame);
  const window = frame.contentWindow as FrameWindow | null;
  if (window === null) throw new Error("the frame has no window");
  window.document.body.innerHTML = `<div id="box"><p>a</p>b<p>c</p></div>`;
  if (released) releaseRemovedChildren(window);
  return window;
}

afterEach(() => {
  document.body.replaceChildren();
});

/** WINDOW's box: an element in the document that holds three children. */
function boxOf(window: FrameWindow): HTMLElement {
  const box = window.document.getElementById("box");
  if (box === null) throw new Error("the page has no box");
  return box;
}

/** How many nodes each mutation of NODE dropped and put in, while ACT ran. */
function mutationsOf(window: FrameWindow, node: Node, act: () => void): [removed: number, added: number][] {
  const observer = new window.MutationObserver(() => undefined);
  observer.observe(node, { childList: true });
  act();
  const records = observer.takeRecords();
  observer.disconnect();
  return records.map((record) => [record.removedNodes.length, record.addedNodes.length]);
}

/** Each of WINDOW's writes as its elements have it: the function, or the property's setter. */
function writesOf(window: FrameWindow): unknown[] {
  const own = (proto: Node, name: string, part: "value" | "set"): unknown =>
    Reflect.get(Object.getOwnPropertyDescriptor(proto, name) ?? {}, part);
  return [
    own(window.Element.prototype, "replaceChildren", "value"),
    own(window.Element.prototype, "innerHTML", "set"),
    own(window.Node.prototype, "textContent", "set"),
  ];
}

/** Each write that replaces an element's children, and the markup it leaves. */
const writes: { name: string; write: (box: Element, window: FrameWindow) => void; leaves: string }[] = [
  { name: "replaceChildren", write: (box, window) => box.replaceChildren(window.document.createElement("i"), "t"), leaves: "<i></i>t" },
  { name: "textContent", write: (box) => (box.textContent = "<t>"), leaves: "&lt;t&gt;" },
  { name: "innerHTML", write: (box) => (box.innerHTML = "<i></i>t"), leaves: "<i></i>t" },
];

describe("releaseRemovedChildren", () => {
  it.each(writes)("$name removes each child on its own before it puts the new ones in", ({ write }) => {
    // Arrange
    const window = makeWindow();
    const box = boxOf(window);
    // Act
    const mutations = mutationsOf(window, box, () => write(box, window));
    // Assert
    expect(mutations.slice(0, 3)).toEqual([[1, 0], [1, 0], [1, 0]]);
    expect(mutations.slice(3).map(([removed]) => removed)).toEqual(mutations.slice(3).map(() => 0));
  });

  it.each(writes)("$name leaves what it leaves without the module", ({ write, leaves }) => {
    // Arrange
    const [released, native] = [makeWindow(), makeWindow(false)];
    // Act
    for (const window of [released, native]) write(boxOf(window), window);
    // Assert
    expect([boxOf(released).innerHTML, boxOf(native).innerHTML]).toEqual([leaves, leaves]);
  });

  it("innerText, where the engine has it, removes each child on its own too", () => {
    // Arrange: jsdom has no innerText, so the window is given one that writes the text.
    const window = makeWindow(false);
    const text = Object.getOwnPropertyDescriptor(window.Node.prototype, "textContent");
    Object.defineProperty(window.HTMLElement.prototype, "innerText", { ...text });
    releaseRemovedChildren(window);
    const box = boxOf(window);
    // Act
    const mutations = mutationsOf(window, box, () => (box.innerText = "t"));
    // Assert
    expect([mutations, box.innerHTML]).toEqual([[[1, 0], [1, 0], [1, 0], [0, 1]], "t"]);
  });

  it("puts back a child it was handed that the node already held", () => {
    // Arrange
    const window = makeWindow();
    const box = boxOf(window);
    const kept = box.lastElementChild;
    if (kept === null) throw new Error("the box holds no element");
    // Act
    box.replaceChildren(kept);
    // Assert
    expect([box.childNodes.length, box.firstChild === kept]).toEqual([1, true]);
  });

  it("reads each property as the engine answers it", () => {
    // Arrange
    const box = boxOf(makeWindow());
    // Act / Assert
    expect([box.textContent, box.innerHTML]).toEqual(["abc", "<p>a</p>b<p>c</p>"]);
  });

  it("writes a text node's own text", () => {
    // Arrange
    const box = boxOf(makeWindow());
    const text = box.childNodes[1];
    if (text === undefined) throw new Error("the box holds no text");
    // Act
    text.textContent = "z";
    // Assert
    expect(box.innerHTML).toBe("<p>a</p>z<p>c</p>");
  });

  it("leaves a document's children where a write to its text is ignored", () => {
    // Arrange
    const { document } = makeWindow();
    // Act
    (document as Node).textContent = "t";
    // Assert
    expect(document.getElementById("box")).not.toBeNull();
  });

  it.each(writes)("$name removes each child on its own from an element outside the document too", ({ write }) => {
    // Arrange
    const window = makeWindow();
    const box = boxOf(window);
    box.remove();
    // Act
    const mutations = mutationsOf(window, box, () => write(box, window));
    // Assert
    expect(mutations.slice(0, 3)).toEqual([[1, 0], [1, 0], [1, 0]]);
  });

  it("changes nothing when it is called again on one window", () => {
    // Arrange
    const window = makeWindow();
    const installed = writesOf(window);
    // Act
    releaseRemovedChildren(window);
    // Assert
    expect(writesOf(window).map((write, i) => write === installed[i])).toEqual([true, true, true]);
  });

  it("throws where the engine's property cannot be written", () => {
    // Arrange
    const window = makeWindow(false);
    const native = Object.getOwnPropertyDescriptor(window.Element.prototype, "innerHTML");
    if (native === undefined) throw new Error("the engine has no innerHTML");
    // The setter is named: one left out keeps the engine's.
    Object.defineProperty(window.Element.prototype, "innerHTML", { ...native, set: undefined });
    try {
      // Act / Assert
      expect(() => releaseRemovedChildren(window)).toThrow("innerHTML cannot be written");
    } finally {
      // jsdom empties a frame it closes by writing its innerHTML.
      Object.defineProperty(window.Element.prototype, "innerHTML", native);
    }
  });

  it("throws where the engine's property is not where the DOM puts it", () => {
    // Arrange
    const window = makeWindow(false);
    Reflect.deleteProperty(window.Element.prototype, "replaceChildren");
    // Act / Assert
    expect(() => releaseRemovedChildren(window)).toThrow("replaceChildren is not where the DOM puts it");
  });
});
