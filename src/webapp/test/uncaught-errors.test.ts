// @vitest-environment jsdom
// The record of an error nothing caught. See src/uncaught-errors.ts.
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { tearDownPage } from "../src/page-teardown.js";
import { recordedBeforeThrown, recordUncaughtErrors, writesRepeat } from "../src/uncaught-errors.js";
import { spyLog } from "./log-spy.js";

beforeEach(() => recordUncaughtErrors(window));
afterEach(() => tearDownPage());

/** Hand the window THROWN as the browser does an error nothing caught, or its MESSAGE alone. */
function uncaught(thrown: unknown, message = "boom"): void {
  window.dispatchEvent(new ErrorEvent("error", { message, error: thrown, filename: "http://h/a.js", lineno: 3, colno: 7 }));
}

/** Hand the window REASON as the browser does a rejection nobody handled. */
function unhandled(reason: unknown): void {
  const event = new Event("unhandledrejection") as Event & { reason?: unknown };
  event.reason = reason;
  window.dispatchEvent(event);
}

describe("recordUncaughtErrors", () => {
  it("records an uncaught error at ERROR with its cause, its place and its stack", () => {
    // Arrange
    const errors = spyLog("error");
    const thrown = new TypeError("no such row");

    // Act
    uncaught(thrown);

    // Assert
    expect(errors.mock.calls).toEqual([[
      "an uncaught error reached the window: TypeError: no such row",
      {
        operation: "page.uncaught-error",
        context: { kind: "error", cause: "TypeError: no such row", where: "http://h/a.js:3:7", stack: thrown.stack, times: 1 },
      },
    ]]);
  });

  it("records an error the browser gave no value for by its message", () => {
    // Arrange
    const errors = spyLog("error");

    // Act
    uncaught(null, "Script error.");

    // Assert
    expect(errors.mock.calls.map(([message]) => message)).toEqual(["an uncaught error reached the window: Script error."]);
  });

  it.each([
    ["an Error", new Error("gone"), "Error: gone"],
    ["a string", "gone", "gone"],
    ["nothing", undefined, "undefined"],
  ])("records an unhandled rejection of %s at ERROR", (_name, reason, cause) => {
    // Arrange
    const errors = spyLog("error");

    // Act
    unhandled(reason);

    // Assert
    expect(errors.mock.calls.map(([message]) => message)).toEqual([`an uncaught rejection reached the window: ${cause}`]);
  });

  it("does not record again an error its owner recorded and threw on", () => {
    // Arrange
    const errors = spyLog("error");
    const thrown = new Error("the boot failed");
    recordedBeforeThrown(thrown);

    // Act
    uncaught(thrown);

    // Assert
    expect(errors).not.toHaveBeenCalled();
  });

  it("spares only the one throw its owner spoke for", () => {
    // Arrange
    const errors = spyLog("error");
    const thrown = new Error("the boot failed");
    recordedBeforeThrown(thrown);
    uncaught(thrown);

    // Act
    uncaught(thrown);

    // Assert
    expect(errors).toHaveBeenCalledTimes(1);
  });

  it("writes a repeated error at ERROR the 1st and 10th time and at DEBUG between", () => {
    // Arrange
    const errors = spyLog("error");
    const debugs = spyLog("debug");
    const thrown = new Error("every frame");

    // Act
    for (let i = 0; i < 12; i++) uncaught(thrown);

    // Assert
    expect(errors.mock.calls.map(([, options]) => options.context?.times)).toEqual([1, 10]);
    expect(debugs.mock.calls.map(([, options]) => options.context?.times)).toEqual([2, 3, 4, 5, 6, 7, 8, 9, 11, 12]);
  });

  it("counts two different errors apart", () => {
    // Arrange
    const errors = spyLog("error");

    // Act
    uncaught(new Error("one"));
    uncaught(new Error("two"));

    // Assert
    expect(errors.mock.calls.map(([, options]) => options.context?.times)).toEqual([1, 1]);
  });

  /** An error of MESSAGE with the one stack WebKit gives every error made at a place: its frames alone. */
  function madeAtOnePlace(message: string): Error {
    const err = new Error(message);
    err.stack = "refuse@http://h/a.js:3:7\nconnect@http://h/a.js:9:1";
    return err;
  }

  it.each([
    ["counts errors of different causes apart when their stacks are equal", "not found", "unavailable", [1, 1]],
    ["counts errors apart in nothing but a number as one", "row 12 of 40", "row 13 of 41", [1]],
  ])("%s", (_name, first, second, written) => {
    // Arrange
    const errors = spyLog("error");

    // Act
    uncaught(madeAtOnePlace(first));
    uncaught(madeAtOnePlace(second));

    // Assert
    expect(errors.mock.calls.map(([, options]) => options.context?.times)).toEqual(written);
  });

  it("records the browser's notice of a deferred resize at DEBUG, as no error", () => {
    // Arrange
    const errors = spyLog("error");
    const debugs = spyLog("debug");

    // Act
    uncaught(undefined, "ResizeObserver loop completed with undelivered notifications.");

    // Assert
    expect(errors).not.toHaveBeenCalled();
    expect(debugs.mock.calls.map(([, options]) => options.operation)).toEqual(["page.resize-deferred"]);
  });

  it("records an error of ours whose message begins like that notice as an error", () => {
    // Arrange
    const errors = spyLog("error");

    // Act
    uncaught(new Error("ResizeObserver loop"), "ResizeObserver loop");

    // Assert
    expect(errors).toHaveBeenCalledTimes(1);
  });

  it("records nothing once the page is torn down", () => {
    // Arrange
    const errors = spyLog("error");

    // Act: no value, because vitest fails a run whose window meets an error
    // that no listener is there for.
    tearDownPage();
    uncaught(null, "late");
    unhandled(new Error("late"));

    // Assert
    expect(errors).not.toHaveBeenCalled();
  });
});

describe("writesRepeat", () => {
  it.each([
    [1, true],
    [2, false],
    [10, true],
    [20, false],
    [100, true],
    [101, false],
    [110, false],
  ])("answers the %ith of one error as %s", (times, written) => {
    expect(writesRepeat(times)).toBe(written);
  });
});
