import { describe, expect, it } from "vitest";
import { createListeners } from "../src/listeners.js";
import { newestWhileUnshown } from "../src/newest-while-unshown.js";
import type { Presence, PresenceCause } from "../src/presence.js";

const HOLD_MS = 700;

/** A page shown as SHOWN says, its timers run by hand, and what it took. */
function page(shown: boolean) {
  const listeners = createListeners<[boolean, PresenceCause]>();
  const presence: Pick<Presence, "shown" | "onChange"> = {
    shown: () => shown,
    onChange: (listener) => listeners.add(listener),
  };
  const pending = new Map<number, { fn: () => void; ms: number }>();
  let next = 0;
  const taken: string[] = [];
  const values = newestWhileUnshown<string>({
    presence,
    timers: {
      setTimeout: (fn, ms) => (pending.set(++next, { fn, ms }), next),
      clearTimeout: (handle) => void pending.delete(handle),
    },
    holdMs: HOLD_MS,
    take: (value) => taken.push(value),
  });
  return {
    values,
    taken,
    waits: () => [...pending.values()].map(({ ms }) => ms),
    /** Run the pending timers. */
    elapse: () => {
      const due = [...pending.values()];
      pending.clear();
      for (const { fn } of due) fn();
    },
    set: (now: boolean) => {
      shown = now;
      listeners.notify(now, "host");
    },
  };
}

describe("newestWhileUnshown", () => {
  it("takes every value at once on a shown page", () => {
    const p = page(true);
    p.values.offer("a");
    p.values.offer("b");
    expect([p.taken, p.waits()]).toEqual([["a", "b"], []]);
  });

  it("takes the first value at once on an unshown page", () => {
    const p = page(false);
    p.values.offer("a");
    expect([p.taken, p.waits()]).toEqual([["a"], []]);
  });

  it("holds the later values of an unshown page, one wait for them all", () => {
    const p = page(false);
    for (const value of ["a", "b", "c"]) p.values.offer(value);
    expect([p.taken, p.waits()]).toEqual([["a"], [HOLD_MS]]);
  });

  it("takes only the newest once the wait is over, and holds afresh after", () => {
    const p = page(false);
    for (const value of ["a", "b", "c"]) p.values.offer(value);
    p.elapse();
    p.values.offer("d");
    expect([p.taken, p.waits()]).toEqual([["a", "c"], [HOLD_MS]]);
  });

  it("takes the newest the moment the page is shown, and not again", () => {
    const p = page(false);
    for (const value of ["a", "b", "c"]) p.values.offer(value);
    p.set(true);
    expect([p.taken, p.waits()]).toEqual([["a", "c"], []]);
  });

  it("takes nothing on a show with nothing held", () => {
    const p = page(false);
    p.values.offer("a");
    p.set(true);
    expect(p.taken).toEqual(["a"]);
  });

  it("keeps holding through a presence change that shows nothing", () => {
    const p = page(false);
    for (const value of ["a", "b"]) p.values.offer(value);
    p.set(false);
    expect([p.taken, p.waits()]).toEqual([["a"], [HOLD_MS]]);
  });

  it("drops what it holds, and hears no more shows, once disposed", () => {
    const p = page(false);
    for (const value of ["a", "b"]) p.values.offer(value);
    p.values.dispose();
    p.set(true);
    expect([p.taken, p.waits()]).toEqual([["a"], []]);
  });
});
