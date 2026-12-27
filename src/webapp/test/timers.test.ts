// @vitest-environment jsdom
/** The one timer seam (src/timers.ts). */
import { afterEach, describe, expect, it, vi } from "vitest";
import { createKeyedTimers, pageInterval, pageTimers } from "../src/timers.js";
import { notedWork } from "./noted-work.js";

describe("pageTimers", () => {
  afterEach(() => vi.useRealTimers());

  it("runs a scheduled function once its time comes", () => {
    vi.useFakeTimers();
    const fn = vi.fn();
    pageTimers("a test's").setTimeout(fn, 50);
    vi.advanceTimersByTime(50);
    expect(fn).toHaveBeenCalledTimes(1);
  });

  it("runs nothing it was told to clear", () => {
    vi.useFakeTimers();
    const fn = vi.fn();
    const timers = pageTimers("a test's");
    timers.clearTimeout(timers.setTimeout(fn, 50));
    vi.advanceTimersByTime(50);
    expect(fn).not.toHaveBeenCalled();
  });
});

describe("pageTimers' and pageInterval's callbacks", () => {
  afterEach(() => vi.useRealTimers());

  it("are noted under the one-shot timer's name", () => {
    // ARRANGE
    vi.useFakeTimers();
    pageTimers("a test's").setTimeout(() => undefined, 50);
    // ACT
    const noted = notedWork(() => vi.advanceTimersByTime(50));
    // ASSERT
    expect(noted).toEqual(["timer:a test's"]);
  });

  it("are noted under the repeating timer's name, each run", () => {
    // ARRANGE
    vi.useFakeTimers();
    const stop = pageInterval("a test's")(() => undefined, 50);
    // ACT
    const noted = notedWork(() => vi.advanceTimersByTime(100));
    stop();
    // ASSERT
    expect(noted).toEqual(["timer:a test's", "timer:a test's"]);
  });

  it("stop with the repeating timer", () => {
    // ARRANGE
    vi.useFakeTimers();
    const fn = vi.fn();
    const stop = pageInterval("a test's")(fn, 50);
    // ACT
    stop();
    vi.advanceTimersByTime(100);
    // ASSERT
    expect(fn).not.toHaveBeenCalled();
  });
});

describe("createKeyedTimers", () => {
  afterEach(() => vi.useRealTimers());

  it("runs a started timer's function once its time comes", () => {
    // ARRANGE
    vi.useFakeTimers();
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    const fn = vi.fn();
    // ACT
    timers.start("a", 50, fn);
    vi.advanceTimersByTime(50);
    // ASSERT
    expect(fn).toHaveBeenCalledTimes(1);
  });

  it("replaces the timer a key already had pending", () => {
    // ARRANGE
    vi.useFakeTimers();
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    const first = vi.fn();
    const second = vi.fn();
    timers.start("a", 50, first);
    // ACT
    timers.start("a", 50, second);
    vi.runAllTimers();
    // ASSERT
    expect([first.mock.calls.length, second.mock.calls.length]).toEqual([0, 1]);
  });

  it("keeps each key's timer apart", () => {
    // ARRANGE
    vi.useFakeTimers();
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    const a = vi.fn();
    const b = vi.fn();
    timers.start("a", 50, a);
    timers.start("b", 50, b);
    // ACT
    timers.cancel("a");
    vi.runAllTimers();
    // ASSERT
    expect([a.mock.calls.length, b.mock.calls.length]).toEqual([0, 1]);
  });

  it("runs nothing for a key cancelled before its time", () => {
    // ARRANGE
    vi.useFakeTimers();
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    const fn = vi.fn();
    timers.start("a", 50, fn);
    // ACT
    timers.cancel("a");
    vi.runAllTimers();
    // ASSERT
    expect([fn.mock.calls.length, timers.pending("a"), vi.getTimerCount()]).toEqual([0, false, 0]);
  });

  it("ignores a cancel for a key with nothing pending", () => {
    // ARRANGE
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    // ACT
    timers.cancel("a");
    // ASSERT
    expect(timers.pending("a")).toBe(false);
  });

  it("cancels every pending timer at once", () => {
    // ARRANGE
    vi.useFakeTimers();
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    const fn = vi.fn();
    timers.start("a", 50, fn);
    timers.start("b", 50, fn);
    // ACT
    timers.cancelAll();
    vi.runAllTimers();
    // ASSERT
    expect([fn.mock.calls.length, timers.pending("a"), timers.pending("b")]).toEqual([0, false, false]);
  });

  it("forgets a timer before its function runs", () => {
    // ARRANGE
    vi.useFakeTimers();
    const timers = createKeyedTimers<string>(pageTimers("a test's"));
    let pendingInside: boolean | undefined;
    timers.start("a", 50, () => {
      pendingInside = timers.pending("a");
    });
    // ACT
    vi.advanceTimersByTime(50);
    // ASSERT
    expect(pendingInside).toBe(false);
  });

  it("schedules on the timers it was handed", () => {
    // ARRANGE
    const scheduled: number[] = [];
    const timers = createKeyedTimers<string>({
      setTimeout: (_fn, ms) => scheduled.push(ms),
      clearTimeout: () => undefined,
    });
    // ACT
    timers.start("a", 70, () => undefined);
    // ASSERT
    expect(scheduled).toEqual([70]);
  });
});
