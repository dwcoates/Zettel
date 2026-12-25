/**
 * reconcile — PATCH LIVE NODES TO MATCH A FRESH RENDER, keeping the identity
 * of every node that did not change.
 *
 * This is the whole anti-flicker mechanism of a bubble's prose
 * (slot-draw.ts). A push renders its prose into DETACHED nodes; rather than
 * swap the live ones for them (which destroys and recreates every settled node
 * under the reader), this walks the two lists in order and, position by
 * position:
 *
 *   - a node that `isEqualNode` the fresh one is left exactly as it is: a
 *     stable paragraph or a final tree line keeps its identity and never
 *     repaints;
 *   - a node that only changed inside (same tag and attributes, or a text
 *     node) is PATCHED in place recursively: a growing paragraph's text node
 *     gets its data updated, so the node stays put and only its altered
 *     interior moves;
 *   - anything else is replaced, extra fresh nodes are inserted, and trailing
 *     nodes the render no longer has are removed.
 *
 * Because every position ends structurally equal to the fresh render, the
 * result is the DOM a fresh render writes.
 */

/** Reconcile every child of PARENT to match TARGET's children. */
export function reconcileChildren(parent: Node, target: Node): void {
  reconcileRange(parent, Array.from(parent.childNodes), Array.from(target.childNodes), null);
}

/**
 * Reconcile HAVE, a run of PARENT's children side by side, to match WANT; a
 * node WANT has past HAVE's end goes in before BEFORE (null: at the end).
 * Answers the live nodes now standing for WANT, position for position.
 */
export function reconcileRange(
  parent: Node,
  have: readonly ChildNode[],
  want: readonly ChildNode[],
  before: ChildNode | null,
): ChildNode[] {
  const live = want.map((fresh, i): ChildNode => {
    if (i >= have.length) return parent.insertBefore(fresh, before);
    const existing = have[i];
    if (existing.isEqualNode(fresh)) return existing;
    if (patchable(existing, fresh)) {
      patchNode(existing, fresh);
      return existing;
    }
    parent.replaceChild(fresh, existing);
    return fresh;
  });
  for (const extra of have.slice(want.length)) parent.removeChild(extra);
  return live;
}

/**
 * Whether EXISTING can be patched into WANT in place (keeping EXISTING's node
 * identity) rather than replaced wholesale: two text nodes, or two elements of
 * the same tag carrying the same attributes. A tag or attribute difference means
 * the node genuinely changed shape and is replaced instead.
 */
function patchable(existing: Node, want: Node): boolean {
  if (existing.nodeType !== want.nodeType) return false;
  if (existing.nodeType === Node.TEXT_NODE) return true;
  if (existing.nodeType !== Node.ELEMENT_NODE) return false;
  const a = existing as Element;
  const b = want as Element;
  return a.tagName === b.tagName && sameAttributes(a, b);
}

/** Whether two elements carry the same attribute set, name for name and value. */
function sameAttributes(a: Element, b: Element): boolean {
  if (a.attributes.length !== b.attributes.length) return false;
  for (const attr of Array.from(a.attributes)) {
    if (b.getAttribute(attr.name) !== attr.value) return false;
  }
  return true;
}

/** Patch EXISTING to match WANT in place: text data for a text node, otherwise
 * its own children, reconciled the same way. */
function patchNode(existing: Node, want: Node): void {
  if (existing.nodeType === Node.TEXT_NODE) {
    const from = existing as Text;
    const to = want as Text;
    if (from.data !== to.data) from.data = to.data;
    return;
  }
  reconcileChildren(existing, want);
}
