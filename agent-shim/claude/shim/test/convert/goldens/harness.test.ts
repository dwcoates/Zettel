/** The golden harness's own readers: what is read once per test process, and what is not. */
import { describe, expect, it } from "vitest";
import { foldScenario, goldenRun, toolUses } from "./harness.js";

const SCENARIO = "read-whole-head-range";

describe("goldenRun", () => {
  it("answers one fold however often a capture is read", () => {
    expect(goldenRun(SCENARIO)).toBe(goldenRun(SCENARIO));
  });

  it("answers what a fold of the capture produces", () => {
    const { records, ...run } = goldenRun(SCENARIO);

    expect(run).toEqual(foldScenario(SCENARIO));
    expect(records.length).toBeGreaterThan(0);
  });
});

describe("foldScenario", () => {
  it("folds the capture again on every call", () => {
    expect(foldScenario(SCENARIO).entries).not.toBe(foldScenario(SCENARIO).entries);
  });
});

describe("toolUses", () => {
  it("answers one reading however often a capture is read", () => {
    expect(toolUses(SCENARIO)).toBe(toolUses(SCENARIO));
  });
});
