/**
 * newest-while-unshown — A VALUE A PAGE NOBODY SEES TAKES LATER, AND ONCE.
 *
 * Every open page hears the same push, and most of them the host is not
 * showing (presence.ts). A page on screen takes each value the moment it
 * arrives. A page the host does not show holds the newest alone, each value
 * being whole, and takes it:
 *
 *   - WHEN IT IS SHOWN, in the same task, so its first frame already draws it;
 *   - or HOLDMS after it began to hold, so a burst of pushes is taken once and
 *     nothing has piled up for the show.
 *
 * THE FIRST VALUE IS TAKEN AT ONCE, shown or not: until a page has one, it
 * draws everything without it and would have to draw it all again.
 *
 * A TAKE THAT THROWS is its caller's to report when the caller is `offer`. A
 * held value is taken by a timer or a show, which have nobody to throw to, so
 * its error goes to `failed`. Either way the page has no value it took, so the
 * next one offered is taken at once, as a first one is, and whoever offers it
 * hears of every failure and paces the tries.
 */
import type { Presence } from "./presence.js";
import type { Timers } from "./timers.js";

/** What a page's value waits on, and who takes it. */
export interface NewestWhileUnshownSpec<T> {
  readonly presence: Pick<Presence, "shown" | "onChange">;
  readonly timers: Timers;
  /** How long an unshown page holds a value before it takes the newest. */
  readonly holdMs: number;
  readonly take: (value: T) => void;
  /** A held value's take threw ERROR. */
  readonly failed: (error: unknown) => void;
}

/** The values of one page. */
export interface NewestWhileUnshown<T> {
  /** Take VALUE now, or hold it, in place of any held, while the page is not shown. */
  offer(value: T): void;
  /** Drop what is held, and hear of no more shows. */
  dispose(): void;
}

/** The page's values over SPEC. */
export function newestWhileUnshown<T>(spec: NewestWhileUnshownSpec<T>): NewestWhileUnshown<T> {
  const { presence, timers, holdMs, take, failed } = spec;
  let taken = false;
  let held: { newest: T; readonly timer: number } | null = null;

  const drop = (): void => {
    if (held !== null) timers.clearTimeout(held.timer);
    held = null;
  };
  /** Take VALUE, which counts as taken only once `take` returns. */
  const takeNow = (value: T): void => {
    taken = false;
    take(value);
    taken = true;
  };
  const takeHeld = (): void => {
    if (held === null) return;
    const { newest } = held;
    drop();
    try {
      takeNow(newest);
    } catch (error) {
      failed(error);
    }
  };
  const unfollow = presence.onChange(() => {
    if (presence.shown()) takeHeld();
  });
  return {
    offer(value) {
      if (!taken || presence.shown()) {
        drop();
        takeNow(value);
        return;
      }
      if (held === null) held = { newest: value, timer: timers.setTimeout(takeHeld, holdMs) };
      else held.newest = value;
    },
    dispose() {
      unfollow();
      drop();
    },
  };
}
