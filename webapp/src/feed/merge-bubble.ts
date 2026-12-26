/**
 * merge-bubble — the one mark a MERGE bubble wears, and the feed's reading of it.
 *
 * A merge bubble is always open and never folded (owner ruling, 2026-12-26),
 * so the return to the tail and a jump's watch pass it over. Each reads this
 * one mark rather than the row's arm, so the bubble element is the single place
 * the kind is stated.
 */

/** The attribute a merge bubble's element wears (BubbleOptions.merge). */
export const MERGE_BUBBLE_ATTRIBUTE = "data-merge-bubble";

/** Whether EL is a merge bubble's element. */
export function isMergeBubble(el: Element): boolean {
  return el.hasAttribute(MERGE_BUBBLE_ATTRIBUTE);
}
