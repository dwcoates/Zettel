import { vi } from "vitest";

/**
 * Resolves once the work under way is done: every microtask queued now, and
 * every one those queue, has run, and every timer already set and due has fired.
 *
 * ONE TURN IS THE WHOLE WAIT, NOT A GUESS. The event loop runs the microtask
 * queue dry before it starts another task, so a chain of promises of any
 * length, such as a call over the in-memory router transport and everything
 * its answer sets off, has ended by the next task. Under a fake clock the
 * same turn fires what is due at the clock's present time, without moving it.
 *
 * It is not a wait for work that leaves the microtask queue: a timer still to
 * come, one that work sets even with no delay, a socket or a file. Await that
 * work's own promise, or move the clock.
 */
export async function settle(): Promise<void> {
  if (vi.isFakeTimers()) {
    await vi.advanceTimersByTimeAsync(0);
    return;
  }
  // A timer, not an immediate: a zero-delay timer set before this one, by the
  // page or by jsdom, fires before it, and an immediate would overtake both.
  await new Promise<void>((resolve) => setTimeout(resolve, 0));
}

/** Whether PROMISE has settled once the work under way is done (`settle`). */
export async function settledByNextTask(promise: Promise<unknown>): Promise<boolean> {
  let settled = false;
  void promise.then(
    () => (settled = true),
    () => (settled = true),
  );
  await settle();
  return settled;
}
