/**
 * removed-children — every child the page empties out of a node is freed.
 *
 * WHY (WebKit 21623.1.14, macOS 26.2, measured 2026-12-24). An element that is
 * emptied in bulk (`replaceChildren`, and the setters of `textContent`,
 * `innerHTML` and `innerText`) hands the children it dropped to a queue of up
 * to 100,000 nodes, whether or not it is in the document. WebKit empties that
 * queue in the idle end of a frame, and only while the page's window is the
 * active one (or when memory runs short). With another app in front, 2,000 of
 * 2,000 replaced children stood after three full collections, with their
 * listeners and whatever those close over, and 100,000 of 300,000. A child
 * removed on its own (`remove`, `replaceWith`, `outerHTML`) is freed at once,
 * and so is one dropped by a document fragment or by a template's content.
 *
 * Zettel's pages are redrawn by agents for hours while the owner is in another
 * app or away: 1,200 pushes to a 50-row feed in an inactive window left 75,498
 * listeners where 522 were in use, and 61 MB more. In the active window the
 * module saves nothing, for WebKit frees them itself.
 *
 * So those four remove the children one at a time first, which leaves the
 * engine's bulk removal nothing to drop. It is done to the DOM itself, once
 * per document, rather than at each call: the libraries the page draws with
 * (React, the terminal) empty nodes too, and a new call cannot forget it.
 *
 * WHAT IT CHANGES. A mutation observer gets one record per child removed and
 * then one for what was put in, where it got a single record. A write the
 * engine refuses (`replaceChildren` handed the node itself or one that holds
 * it) throws as before, but with the node already empty. A template's own
 * children go with a write to its `innerHTML`, which the engine leaves alone.
 * A custom element's `disconnectedCallback` would run with its later siblings
 * already gone. No code of the page meets the last three.
 *
 * WHEN IT CAN GO: `node test/retention/removed-children.mjs` says whether the
 * installed WebKit still keeps them.
 */

/** The window whose DOM is patched: its own prototypes, never this module's globals. */
export type DomWindow = Pick<typeof globalThis, "Element" | "HTMLElement" | "Node">;

/** Marks a `replaceChildren` this module installed. */
const RELEASES = Symbol.for("zettel.releases-removed-children");

/**
 * Have every element of WIN free the children it is emptied of. Called once
 * per document, before anything draws. A second call on one window changes
 * nothing.
 */
export function releaseRemovedChildren(win: DomWindow): void {
  const element = win.Element.prototype;
  const native = ownProperty(element, "replaceChildren");
  const replace = native.value as (this: Element, ...nodes: (Node | string)[]) => void;
  if (RELEASES in replace) return;
  const releasing = function (this: Element, ...nodes: (Node | string)[]): void {
    removeEachChild(this);
    replace.apply(this, nodes);
  };
  Object.defineProperty(element, "replaceChildren", { ...native, value: Object.assign(releasing, { [RELEASES]: true }) });
  releaseOnSet(element, "innerHTML");
  releaseOnSet(win.Node.prototype, "textContent");
  // The unit suites' DOM (jsdom) lays nothing out, and so has no innerText.
  if ("innerText" in win.HTMLElement.prototype) releaseOnSet(win.HTMLElement.prototype, "innerText");
}

/** PROTO's own NAME, as the engine defined it. */
function ownProperty(proto: Node, name: string): PropertyDescriptor {
  const native = Object.getOwnPropertyDescriptor(proto, name);
  if (native === undefined) throw new Error(`releaseRemovedChildren: the engine's ${name} is not where the DOM puts it`);
  return native;
}

/**
 * Remove every child of NODE, each on its own. A document ignores a write to
 * its text, so its children stay.
 */
function removeEachChild(node: Node): void {
  if (node.nodeType === node.DOCUMENT_NODE) return;
  for (let child = node.lastChild; child !== null; child = node.lastChild) node.removeChild(child);
}

/** Have PROTO's NAME setter remove each child of its node first. */
function releaseOnSet(proto: Node, name: "innerHTML" | "innerText" | "textContent"): void {
  const native = ownProperty(proto, name);
  if (native.set === undefined) throw new Error(`releaseRemovedChildren: the engine's ${name} cannot be written`);
  Object.defineProperty(proto, name, {
    ...native,
    set(this: Node, value: unknown) {
      removeEachChild(this);
      native.set?.call(this, value);
    },
  });
}
