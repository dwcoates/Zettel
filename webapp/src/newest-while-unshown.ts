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
  const { presence, timers, holdMs, take } = spec;
  let taken = false;
  let held: { newest: T; readonly timer: number } | null = null;

  const drop = (): void => {
    if (held !== null) timers.clearTimeout(held.timer);
    held = null;
  };
  const takeHeld = (): void => {
    if (held === null) return;
    const { newest } = held;
    drop();
    take(newest);
  };
  const unfollow = presence.onChange(() => {
    if (presence.shown()) takeHeld();
  });
  return {
    offer(value) {
      if (!taken || presence.shown()) {
        taken = true;
        drop();
        take(value);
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
