/**
 * Every callback the page schedules is noted in its work ledger
 * (src/work-ledger.ts), so a stall can name it: timers are set only by
 * src/timers.ts, and an observer's callback is built with `asWork`.
 */
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { codeUnder, srcDir } from "./files-under.js";

describe("who sets a timer", () => {
  it("leaves every timer to src/timers.ts, but those that run no work of the page", () => {
    // Arrange: the worker's own timer, off the main thread; and a stream's
    // backoff, whose callback only resolves a promise.
    const exempt = new Set(["timers.ts", "stall-heartbeat.ts", join("rpc", "streams.ts")]);

    // Act
    const raw = [...codeUnder(srcDir)]
      .filter(([file, code]) => !exempt.has(file) && /(?<!\.)\bset(?:Timeout|Interval)\(|\b(?:window|globalThis)\.set(?:Timeout|Interval)\(/.test(code))
      .map(([file]) => file);

    // Assert
    expect(raw).toEqual([]);
  });
});

describe("who builds an observer", () => {
  it("hands every observer a callback noted in the ledger", () => {
    // Act: `new ResizeObserver(`, `new IntersectionObserver(`, a constructor
    // read off the view (`new Observer(`, `new Ctor(`), or the page's mutation
    // observer, whose callback is anything but `asWork(...)`.
    const unnoted = [...codeUnder(srcDir)]
      .filter(([file]) => file !== "dom.ts")
      .flatMap(([file, code]) =>
        [
          ...code.matchAll(/\bnew (?:\w*Observer|Ctor)\((?!\s*asWork\("observer")/g),
          ...code.matchAll(/\bpageMutationObserver\(\s*[\w.]+,(?!\s*asWork\("observer")/g),
        ].map((match) => `${file}: ${match[0].trim()}`),
      );

    // Assert
    expect(unnoted).toEqual([]);
  });
});
