/** A sessionless ask against what a StartSession states (engine/outranks.ts). */
import { readFileSync } from "node:fs";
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

  it("is how the session orders every sessionless ask", () => {
    // Arrange
    const session = readFileSync(new URL("../../src/engine/session.ts", import.meta.url), "utf8");

    // Act
    const shared = session.match(/askOutranksStart\(/g) ?? [];
    const byHand = session.match(/>= request\.\w+ReadAtMs/g) ?? [];

    // Assert
    expect({ shared: shared.length, byHand: byHand.length }).toEqual({ shared: 2, byHand: 0 });
  });
});
