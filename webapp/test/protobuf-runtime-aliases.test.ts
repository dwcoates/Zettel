// The webapp's one protobuf runtime. What the helper answers, and refuses, is
// tested once, by the shim (test/protobuf-runtime-aliases.test.ts there).
import { existsSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { protobufRuntimeAliases } from "../protobuf-runtime-aliases";

describe("the webapp's protobuf runtime aliases", () => {
  it("name files of its own installed copy", () => {
    const library = path.resolve(import.meta.dirname, "../node_modules/@bufbuild/protobuf");

    expect(protobufRuntimeAliases.length).toBeGreaterThan(0);
    for (const { find, replacement } of protobufRuntimeAliases) {
      expect(path.relative(library, replacement), find).not.toMatch(/^\.\./);
      expect(existsSync(replacement), replacement).toBe(true);
    }
  });
});
