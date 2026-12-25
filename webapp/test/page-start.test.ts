// The page's own start, by phase. See src/page-start.ts.
import { beforeEach, describe, expect, it } from "vitest";

import { createPageStart, type PageStart } from "../src/page-start.js";
import { WorkLedger } from "../src/work-ledger.js";

let clock: number;
let ledger: WorkLedger;
let start: PageStart;

/** The boot's phases the ledger charged, as `name ms`. */
function phases(): string[] {
  return ledger.attribute(0, clock).causes.map((cause) => `${cause.source}:${cause.name} ${cause.ms}`);
}

beforeEach(() => {
  clock = 0;
  ledger = new WorkLedger(() => clock);
  start = createPageStart(ledger, () => clock);
});

describe("enter", () => {
  it("charges each phase with what runs in it", () => {
    // Arrange
    start.enter("runtime");
    clock += 10;

    // Act
    start.enter("context");
    clock += 30;
    start.leave();

    // Assert
    expect(phases()).toEqual(["boot:context 30", "boot:runtime 10"]);
  });
});

describe("leave", () => {
  it("charges nothing while the boot waits", () => {
    // Arrange
    start.enter("runtime");
    clock += 10;

    // Act
    start.leave();
    clock += 500;

    // Assert
    expect(phases()).toEqual(["boot:runtime 10"]);
  });

  it("does nothing when no phase is entered", () => {
    expect(() => start.leave()).not.toThrow();
  });
});

describe("under", () => {
  it("is so at every instant until the start is finished", () => {
    expect(start.under(1_000_000)).toBe(true);
  });

  it.each([
    ["before the end", 99, true],
    ["at the end", 100, false],
    ["after the end", 101, false],
  ])("answers by the instant once finished: %s", (_case, at, want) => {
    // Arrange
    clock = 100;
    start.finish();

    // Act / Assert
    expect(start.under(at)).toBe(want);
  });

  it("keeps the first end it was told", () => {
    // Arrange
    clock = 100;
    start.finish();
    clock = 900;

    // Act
    start.finish();

    // Assert
    expect(start.under(500)).toBe(false);
  });
});
