/** A sessionless ask against what a StartSession states (engine/outranks.ts). */
import { describe, expect, it } from "vitest";
import { askOutranksStart } from "../../src/engine/outranks.js";

describe("askOutranksStart", () => {
  it.each([
    { name: "nothing was asked", askedAtMs: undefined, readAtMs: 0n, want: false },
    { name: "asked before the read", askedAtMs: 99, readAtMs: 100n, want: false },
    { name: "asked at the read", askedAtMs: 100, readAtMs: 100n, want: true },
    { name: "asked after the read", askedAtMs: 101, readAtMs: 100n, want: true },
    { name: "the start read nothing", askedAtMs: 1, readAtMs: 0n, want: true },
  ])("is $want when $name", ({ askedAtMs, readAtMs, want }) => {
    // Arrange, Act, Assert
    expect(askOutranksStart(askedAtMs, readAtMs)).toBe(want);
  });
});
