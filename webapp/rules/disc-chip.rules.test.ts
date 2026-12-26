/** Every disc chip is drawn through src/topbar/disc-chip.ts, never by hand. */
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { codeUnder } from "./files-under.js";

const here = path.dirname(fileURLToPath(import.meta.url));
const SRC = path.join(here, "../src");

describe("who draws a disc glyph", () => {
  it("leaves every chip to src/topbar/disc-chip.ts", () => {
    // Arrange
    const owners = new Set(["disc-chip.ts", "disc-glyph.ts"]);

    // Act
    const rolled = [...codeUnder(SRC)]
      .filter(([file, code]) => !owners.has(path.basename(file)) && /\bdrawDiscGlyph\b/.test(code))
      .map(([file]) => file);

    // Assert
    expect(rolled).toEqual([]);
  });
});
