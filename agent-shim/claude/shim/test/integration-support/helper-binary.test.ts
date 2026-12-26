import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { helperBinary } from "./helper-binary.js";

describe("helperBinary", () => {
  it("is the program in dist/", () => {
    // Act.
    const binary = helperBinary("some-helper", [new URL("./", import.meta.url)]);

    // Assert.
    expect(binary).toBe(path.resolve(import.meta.dirname, "../../dist/some-helper"));
  });

  it.each([
    ["is not there", new URL("./no-such-directory/", import.meta.url)],
    ["is a file", new URL("./helper-binary.ts", import.meta.url)],
  ])("refuses a source that %s", (_, source) => {
    // Act / Assert.
    expect(() => helperBinary("some-helper", [new URL("./", import.meta.url), source])).toThrow(
      `some-helper is compiled from ${fileURLToPath(source)}, which is no directory`,
    );
  });
});
