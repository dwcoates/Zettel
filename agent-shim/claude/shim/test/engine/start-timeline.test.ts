/** Where one start's time went: each step is charged the time since the step before it. */
import { describe, expect, it } from "vitest";
import { StartTimeline } from "../../src/engine/start-timeline.js";

describe("StartTimeline", () => {
  it("charges each step the time since the one before it, and the start the whole", () => {
    // Arrange.
    let now = 1_000;
    const timeline = new StartTimeline(() => now);

    // Act.
    now += 5;
    timeline.ended("facts");
    now += 70;
    timeline.ended("repair");
    now += 2;

    // Assert.
    expect(timeline.fields()).toEqual({ start_ms: 77, facts_ms: 5, repair_ms: 70 });
  });

  it("states how long the start has run", () => {
    let now = 0;
    const timeline = new StartTimeline(() => now);

    now = 42;

    expect(timeline.elapsedMs()).toBe(42);
  });
});
