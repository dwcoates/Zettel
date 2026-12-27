/**
 * first-paint — WHEN THIS PAGE, DRAWN AND ON SCREEN, WAS PAINTED.
 *
 * The startup of the app ends for the person when the page it lands on is
 * painted in the window. Emacs asks that one page (`paintAwaited`) once the
 * page has drawn its conversation and Emacs shows it, and the page answers with
 * the instant, so a busy Emacs that reads the answer late does not lengthen
 * the startup it measures.
 *
 * PAINTED is the second animation frame after the ask, as for a switch
 * (switch-latency.ts): the first runs before the frame that shows the page, the
 * second once that frame is painted. A page nobody can see paints nothing, so
 * a page hidden before then, or not seen at all, answers nothing. Nor does one
 * whose frames came late: a window covered by another app's is still "seen",
 * and WebKit holds its frames back until it is uncovered, so its paint is when
 * the person came back to it and not how long the start took.
 */
import { createLogger } from "../log.js";
import type { Presence } from "../presence.js";

const log = createLogger("webapp.host.first-paint");

/**
 * The longest from the ask to the second frame that is still a page being
 * painted, in milliseconds. A switch to a drawn page took 760ms from the
 * keystroke to its second frame at the 99th percentile over 14 days
 * (`switch_repeat`, 48 switches, read 2026-12-24); this is 2.6 times that.
 */
export const PAINT_BOUND_MS = 2_000;

/** The frames and the clocks a paint is timed with. */
export interface FirstPaintEnv {
  /** Run FN on the next animation frame. */
  readonly frame: (fn: () => void) => void;
  /** Wall-clock Unix milliseconds. */
  readonly wallNow: () => number;
  /** Monotonic milliseconds. */
  readonly monoNow: () => number;
}

/** Tell REPORT when the page PRESENCE describes was painted, if it stays seen until then and its frames come in time. */
export function reportFirstPaint(presence: Presence, env: FirstPaintEnv, report: (atMs: number) => void): void {
  const askedAt = env.monoNow();
  let seen = presence.seen();
  const stop = presence.onChange((now) => {
    if (!now) seen = false;
  });
  env.frame(() => {
    env.frame(() => {
      stop();
      const waitedMs = Math.round(env.monoNow() - askedAt);
      if (!seen) {
        log.info("the page Emacs awaits was not on screen until its paint; the startup has no first page", {
          operation: "page.first-paint-unseen",
          context: { waitedMs },
        });
        return;
      }
      if (waitedMs > PAINT_BOUND_MS) {
        log.info("the frames of the page Emacs awaits were held back; the startup has no first page", {
          operation: "page.first-paint-held-back",
          context: { waitedMs, boundMs: PAINT_BOUND_MS },
        });
        return;
      }
      report(env.wallNow());
    });
  });
}
