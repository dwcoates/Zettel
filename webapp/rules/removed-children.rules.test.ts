/** Every document of the bundle frees what it redraws over: src/removed-children.ts is installed before any of them starts. */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

describe("releaseRemovedChildren", () => {
  it("runs in the one entry before any of the three documents starts", () => {
    // Arrange
    const entry = readFileSync(join(process.cwd(), "src", "main.ts"), "utf8");

    // Act
    const installed = entry.indexOf("\nreleaseRemovedChildren(window);\n");
    const starts = ["bootWebhostDocument(", ": boot()"].map((start) => entry.indexOf(start, entry.indexOf("const started =")));

    // Assert
    expect(installed).toBeGreaterThan(0);
    expect(starts.map((start) => start > installed)).toEqual([true, true]);
  });
});
