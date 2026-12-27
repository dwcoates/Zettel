// Run a callback every interval on a rescheduled one-shot timer. See src/every.ts.
import { afterEach, describe, expect, it, vi } from "vitest";

import { every, pageAfter, type After } from "../src/every.js";
import { notedWork } from "./noted-work.js";

/** A timer the test fires by hand. */
function manualTimers(): { after: After; pending: () => number; fire: () => void } {
  let timers: { fn: () => void; ms: number }[] = [];
  return {
    after: (fn, ms) => {
      const timer = { fn, ms };
      timers.push(timer);
      return () => {
        timers = timers.filter((t) => t !== timer);
      };
    },
    pending: () => timers.length,
    fire: () => {
      const next = timers.shift();
      next?.fn();
    },
  };
}

describe("every", () => {
  it("runs the callback once per firing, rescheduling after each run", () => {
    // Arrange
    const timers = manualTimers();
    let runs = 0;
    every(timers.after, 1000, () => void runs++);

    // Act
    timers.fire();
    timers.fire();

    // Assert
    expect(runs).toBe(2);
    expect(timers.pending()).toBe(1);
  });

  it("schedules nothing before the first interval runs", () => {
    // Arrange
    const timers = manualTimers();
    let runs = 0;

    // Act
    every(timers.after, 1000, () => void runs++);

    // Assert
    expect(runs).toBe(0);
    expect(timers.pending()).toBe(1);
  });

  it("leaves no timer pending once stopped", () => {
    // Arrange
    const timers = manualTimers();
    const stop = every(timers.after, 1000, () => undefined);
    timers.fire();

    // Act
    stop();

    // Assert
    expect(timers.pending()).toBe(0);
  });
});

describe("pageAfter", () => {
  afterEach(() => vi.useRealTimers());

  it("runs the callback once its time comes, noted under the timer's name", () => {
    // Arrange
    vi.useFakeTimers();
    let runs = 0;
    pageAfter("a test's")(() => void runs++, 50);

    // Act
    const noted = notedWork(() => vi.advanceTimersByTime(50));

    // Assert
    expect(runs).toBe(1);
    expect(noted).toEqual(["timer:a test's"]);
  });

  it("runs nothing once cancelled", () => {
    // Arrange
    vi.useFakeTimers();
    const fn = vi.fn();
    const cancel = pageAfter("a test's")(fn, 50);

    // Act
    cancel();
    vi.advanceTimersByTime(50);

    // Assert
    expect(fn).not.toHaveBeenCalled();
  });
});
