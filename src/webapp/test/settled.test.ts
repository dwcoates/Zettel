// The helper tests ask whether a promise has settled. See test/settled.ts.
import { afterEach, describe, expect, it, vi } from "vitest";

import { settle, settledByNextTask } from "./settled.js";

afterEach(() => {
  vi.useRealTimers();
});

/** A promise that settles only after TURNS microtasks, one queueing the next. */
async function chain(turns: number): Promise<void> {
  for (let i = 0; i < turns; i += 1) await Promise.resolve();
}

describe("settle", () => {
  it.each([
    { clock: "the real clock", fake: false },
    { clock: "a fake clock", fake: true },
  ])("outlasts a chain of a thousand promises under $clock", async ({ fake }) => {
    // Arrange
    if (fake) vi.useFakeTimers();
    let ended = false;
    void chain(1000).then(() => (ended = true));

    // Act
    await settle();

    // Assert
    expect(ended).toBe(true);
  });

  it.each([
    { clock: "the real clock", fake: false },
    { clock: "a fake clock", fake: true },
  ])("outlasts a zero-delay timer set before it, and what the timer sets off, under $clock", async ({ fake }) => {
    // Arrange
    if (fake) vi.useFakeTimers();
    let ended = false;
    setTimeout(() => void chain(3).then(() => (ended = true)), 0);

    // Act
    await settle();

    // Assert
    expect(ended).toBe(true);
  });

  it("fires a timer a promise sets for now under a fake clock, and runs what the timer sets off", async () => {
    // Arrange
    vi.useFakeTimers();
    let ended = false;
    void chain(3).then(() => setTimeout(() => void chain(3).then(() => (ended = true)), 0));

    // Act
    await settle();

    // Assert
    expect(ended).toBe(true);
  });

  it("leaves a fake clock where it stood, and a later timer unfired", async () => {
    // Arrange
    vi.useFakeTimers();
    vi.setSystemTime(5000);
    const later = vi.fn();
    setTimeout(later, 1);

    // Act
    await settle();

    // Assert
    expect([Date.now(), later.mock.calls.length]).toEqual([5000, 0]);
  });
});

describe("settledByNextTask", () => {
  it.each([
    { name: "resolved", promise: () => Promise.resolve(1), settled: true },
    { name: "rejected", promise: () => Promise.reject(new Error("no")), settled: true },
    { name: "resolved after a chain of microtasks", promise: () => Promise.resolve().then(() => undefined).then(() => 2), settled: true },
    { name: "never settling", promise: () => new Promise<never>(() => undefined), settled: false },
  ])("answers $settled for a promise $name", async ({ promise, settled }) => {
    // Act
    const answer = await settledByNextTask(promise());

    // Assert
    expect(answer).toBe(settled);
  });
});
