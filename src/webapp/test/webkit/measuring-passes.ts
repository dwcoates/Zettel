/**
 * HOW OFTEN THE FEED'S BOXES ARE MEASURED, counted in the page.
 *
 * A layout read after a write lays the page out, so how often the boxes'
 * writes and reads take turns is what drawing a page of bubbles costs, and
 * nothing drawn says it. Every measurement of a box reads its `clientHeight`
 * and then sets or drops its `has-more` (src/feed/bubble-more.ts,
 * `refreshAllHasMore`). A pass reads every box before it writes to any, so its
 * writes are one unbroken run; boxes measured one after another, in one
 * observer callback or in many, are a run each.
 */
import { HAS_MORE_CLASS, MORE_BUBBLE_SELECTOR, TITLE_FOLD_CLASS } from "../../src/feed/bubble-more.js";

/** What was measured since the count began. */
export interface MeasuringPasses {
  /** How many passes each frame that measured anything held, in order. */
  passes: number[];
  /** How often each box measured was. */
  perBox: number[];
  /** How many boxes the document holds that are to be measured. */
  boxes: number;
}

/** Count from now on; answers the count so far. */
export function countMeasuringPasses(): () => MeasuringPasses {
  const passes = new Map<number, number>();
  const perBox = new Map<DOMTokenList, number>();
  let frame = 0;
  const nextFrame = (): void => {
    frame += 1;
    requestAnimationFrame(nextFrame);
  };
  requestAnimationFrame(nextFrame);

  /** Whether a box was read since the last write, so the next write begins a pass. */
  let read = true;
  const height = Object.getOwnPropertyDescriptor(Element.prototype, "clientHeight");
  if (height?.get === undefined) throw new Error("measuring-passes: the engine has no clientHeight to watch");
  // Called with its own element below, never bare.
  // eslint-disable-next-line @typescript-eslint/unbound-method
  const clientHeight = height.get;
  Object.defineProperty(Element.prototype, "clientHeight", {
    ...height,
    get(this: Element): number {
      read = true;
      return clientHeight.call(this) as number;
    },
  });
  // Called with its own list below, never bare.
  // eslint-disable-next-line @typescript-eslint/unbound-method
  const toggle = DOMTokenList.prototype.toggle;
  DOMTokenList.prototype.toggle = function (this: DOMTokenList, token: string, force?: boolean): boolean {
    if (token === HAS_MORE_CLASS) {
      if (read) passes.set(frame, (passes.get(frame) ?? 0) + 1);
      read = false;
      perBox.set(this, (perBox.get(this) ?? 0) + 1);
    }
    return toggle.call(this, token, force);
  };
  return () => ({
    passes: [...passes.values()],
    perBox: [...perBox.values()],
    boxes: document.querySelectorAll(`${MORE_BUBBLE_SELECTOR}, .${TITLE_FOLD_CLASS}`).length,
  });
}
