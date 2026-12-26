/**
 * The page removed-children.mjs loads into the system's own WebKit: it empties
 * two elements, one in the document and one outside it, COUNT times between
 * them by one of the DOM's bulk ways, so the program can count which of the
 * dropped children the engine kept.
 */
import { releaseRemovedChildren } from "../../src/removed-children";

/** A child like the feed's: an element with a text of its own. */
function child(): HTMLElement {
  const made = document.createElement("p");
  made.append("x");
  return made;
}

/**
 * Each way of emptying a node, given the node, which holds a child. The text
 * ways write a text, as a page does: writing the empty one frees the children.
 */
const WAYS: Readonly<Record<string, (box: HTMLElement) => void>> = {
  replaceChildren: (box) => box.replaceChildren(),
  textContent: (box) => (box.textContent = "t"),
  innerHTML: (box) => (box.innerHTML = "t"),
  innerText: (box) => (box.innerText = "t"),
  remove: (box) => box.firstElementChild?.remove(),
};

/** The ways the program measures. */
export const wayNames = Object.keys(WAYS);

/** The page's next task, by a message: the program's window is behind the rest, where WebKit slows timers down. */
function nextTask(): Promise<void> {
  return new Promise((resolve) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => {
      port1.close();
      resolve();
    };
    port2.postMessage(null);
  });
}

/**
 * How many children the page still holds when `run` is done. The program must
 * count these in every process, so a count it cannot read is never taken for
 * none kept.
 */
export const HELD = 7;

/** Empty the two elements by turns, COUNT times in all, by WAY, with src/removed-children.ts installed when RELEASED, and hold HELD more. */
export async function run(way: string, released: boolean, count: number): Promise<void> {
  const empty = WAYS[way];
  if (empty === undefined) throw new Error(`no way of emptying a node is called ${way}`);
  if (released) releaseRemovedChildren(window);
  const [inDocument, outside] = [document.createElement("div"), document.createElement("div")];
  document.body.append(inDocument);
  for (let i = 0; i < count; i++) {
    const box = i % 2 === 0 ? inDocument : outside;
    box.append(child());
    empty(box);
    if (i % 50 === 0) await nextTask();
  }
  document.body.append(...Array.from({ length: HELD }, child));
}
