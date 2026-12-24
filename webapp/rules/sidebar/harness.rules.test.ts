/**
 * THE SIDEBAR TESTS READ A SECTION'S LIST THROUGH THE HARNESS'S ONE SPELLING
 * (`drawnEntries`, test/sidebar/harness.ts): the sidebar test files read for a
 * hand-rolled copy.
 */
import path from "node:path";
import { describe, expect, it } from "vitest";
import { rulesDir, testDir, textUnder } from "../files-under.js";

/** A test file directly in the directory asked for. */
const TEST_FILE = /^[^/]*\.test\.tsx?$/;

describe("drawnEntries", () => {
  it("is the one spelling the sidebar tests read a section's list by", () => {
    // Arrange
    const sources = [testDir, rulesDir].flatMap((dir) => [...textUnder(path.join(dir, "sidebar"))]).filter(([file]) => TEST_FILE.test(file));

    // Act
    const handRolled = sources
      .filter(([, source]) => /getAttribute\("data-roster-row"\) \?\? `\[\$\{el\.getAttribute\("data-subsection"\)/.test(source))
      .map(([file]) => file);

    // Assert
    expect(handRolled).toEqual([]);
  });
});
