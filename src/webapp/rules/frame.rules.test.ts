/** Every page module waits for a frame through src/frame.ts, but the render probe, whose own frames are no work. */
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { codeUnder } from "./files-under.js";

const here = path.dirname(fileURLToPath(import.meta.url));
const SRC = path.join(here, "../src");

describe("who waits for a frame", () => {
  it("leaves every page module to src/frame.ts, but the render probe", () => {
    // Arrange
    const exempt = new Set(["frame.ts", "render-probe.ts"]);

    // Act
    const rolled = [...codeUnder(SRC)]
      .filter(([file, code]) => !exempt.has(file) && /requestAnimationFrame/.test(code))
      .map(([file]) => file);

    // Assert
    expect(rolled).toEqual([]);
  });
});
