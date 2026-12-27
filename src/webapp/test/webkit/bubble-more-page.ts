/**
 * The page module the bubble measurer's WebKit suites bundle: the REAL
 * `refreshHasMore` and `installHasMore` (src/feed/bubble-more.ts, which places a clamp's `…`
 * through src/feed/ellipsis-trim.ts and fits a collapsed bubble's width
 * through src/feed/collapsed-width.ts), under the webapp's own logger,
 * exposed on `window.BubbleMore`, the one name its suites bundle it under,
 * beside a walk of a clamp's whole first line (`firstLine`), which the suites
 * read what a clamp shows through. The app measures only the characters near
 * the cut.
 */
import { installPageLogger } from "./page-log";
import { bubbleBodyOf, installHasMore, refreshHasMore } from "../../src/feed/bubble-more.js";
import { domClampGeometry } from "../../src/feed/ellipsis-trim.js";

installPageLogger("bubble-more");

/** Every character of CLAMP's first line, in order, with its right edge in px. */
function firstLine(clamp: HTMLElement): { ch: string; right: number }[] {
  const chars = domClampGeometry.chars(clamp, 1);
  const line: { ch: string; right: number }[] = [];
  for (let index = 0, ch = chars.ch(0); ch !== undefined; ch = chars.ch(++index)) {
    const place = chars.placeOf(index);
    if (place.on === "later") break;
    if (place.on === "first") line.push({ ch, right: place.right });
  }
  return line;
}

export { bubbleBodyOf, firstLine, installHasMore, refreshHasMore };
