/**
 * ONE TABLE OF TAIL LANDINGS: a rule over the scroll test's source. The test
 * file `test/scroll.test.ts` drives every tail-landing cause from its
 * `TAIL_LANDINGS` table, so a hand-rolled table beside it would drift.
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { TAIL_LANDING_CAUSES } from "../src/scroll.js";
import { testDir } from "./files-under.js";

describe("test/scroll.test.ts", () => {
  it("has one tail-landing table, with no hand-rolled one beside it", () => {
    // Arrange
    const source = readFileSync(path.join(testDir, "scroll.test.ts"), "utf8");
    const causes = TAIL_LANDING_CAUSES.join("|");
    // Act -- a table row naming a landing cause and then its act, as an it.each row would.
    const handRolled = source.match(new RegExp(`\\[\\s*"(?:${causes})",\\s*\\(`, "g"));
    // Assert
    expect(handRolled).toBeNull();
  });
});
