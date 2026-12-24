/** One bound on one call (engine/bound.ts). */
import { describe, expect, it, vi } from "vitest";
import { withinBound } from "../../src/engine/bound.js";
import { BoundExceededError } from "../../src/engine/start-failure.js";

describe("withinBound", () => {
  it.each([
    { name: "a positive bound", boundMs: 1_000 },
    { name: "no bound", boundMs: 0 },
  ])("answers the work's own value under $name", async ({ boundMs }) => {
    // Arrange, Act, Assert
    await expect(withinBound(Promise.resolve("answer"), boundMs, "call")).resolves.toBe("answer");
  });

  it("answers the work's own failure", async () => {
    // Arrange, Act, Assert
    await expect(withinBound(Promise.reject(new Error("refused")), 1_000, "call")).rejects.toThrow("refused");
  });

  it("fails with the call's name once the bound passes unanswered", async () => {
    // Arrange
    vi.useFakeTimers();
    try {
      const bounded = withinBound(new Promise(() => undefined), 1_000, "enableRemoteControl");
      const failed = expect(bounded).rejects.toBeInstanceOf(BoundExceededError);

      // Act, Assert
      await vi.advanceTimersByTimeAsync(1_000);
      await failed;
    } finally {
      vi.useRealTimers();
    }
  });
});
