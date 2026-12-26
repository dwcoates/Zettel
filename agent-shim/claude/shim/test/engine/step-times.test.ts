import { describe, expect, it } from "vitest";
import { StepTimes } from "../../src/engine/step-times.js";

describe("StepTimes", () => {
  it("states each ended step from the end of the one before it, and the whole", () => {
    // Arrange.
    let now = 100;
    const times = new StepTimes<"lookup" | "write">(() => now);

    // Act.
    now = 103;
    times.ended("lookup");
    now = 110;
    times.ended("write");
    now = 111;

    // Assert.
    expect(times.fields()).toEqual({ took_ms: 11, lookup_ms: 3, write_ms: 7 });
  });

  it("states no figure for a step that never ended", () => {
    // Arrange.
    const times = new StepTimes<"lookup" | "write">(() => 5);

    // Act.
    times.ended("lookup");

    // Assert.
    expect(times.fields()).toEqual({ took_ms: 0, lookup_ms: 0 });
  });
});
