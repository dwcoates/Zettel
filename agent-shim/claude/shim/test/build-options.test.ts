/** The one esbuild configuration every Node bundle of this package shares. */
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { build } from "esbuild";
import { describe, expect, it } from "vitest";
import { asciiSource, bundleOptions } from "../build-options.mjs";

const root = path.join(path.dirname(fileURLToPath(import.meta.url)), "..");

describe("bundleOptions", () => {
  it("bundles one entry into one ESM file for node, resolving from this package", () => {
    // Act.
    const options = bundleOptions("/src/entry.ts", "/out/entry.mjs") as Record<string, unknown>;

    // Assert.
    expect(options.entryPoints).toEqual(["/src/entry.ts"]);
    expect(options.outfile).toBe("/out/entry.mjs");
    expect(options.bundle).toBe(true);
    expect(options.platform).toBe("node");
    expect(options.format).toBe("esm");
    expect(options.nodePaths).toEqual([path.join(root, "node_modules")]);
    expect((options.plugins as unknown[]).length).toBe(2);
  });

  it.each(["build.mjs", "test/fakes/build-store-server.mjs"])("%s builds through it", (script) => {
    // Act.
    const source = readFileSync(path.join(root, script), "utf8");

    // Assert: the shared options, and no esbuild configuration of its own.
    expect(source).toContain("...bundleOptions(");
    expect(source).not.toMatch(/nodePaths\s*:/);
  });
});

describe("asciiSource", () => {
  it.each([
    { what: "ASCII alone", source: "const a = 1; // plain", want: "const a = 1; // plain" },
    { what: "a comment", source: "// one \u2014 two", want: "// one \\u2014 two" },
    { what: "a regular expression", source: "/can\u2019t/", want: "/can\\u2019t/" },
    { what: "a Latin-1 character", source: "/* \u00e9 */", want: "/* \\u00e9 */" },
    { what: "a character beyond the basic plane", source: "/\u{1F600}/", want: "/\\ud83d\\ude00/" },
    { what: "a character behind a backslash of its own", source: "/a\\\u2014b/", want: "/a\\u2014b/" },
    { what: "a character behind an escaped backslash", source: "/a\\\\\u2014b/", want: "/a\\\\\\u2014b/" },
  ])("escapes $what", ({ source, want }) => {
    expect(asciiSource(source)).toBe(want);
  });
});

describe("a bundle built with bundleOptions", () => {
  it("is written in ASCII alone and still means what its source means", async () => {
    // Arrange: a comment esbuild keeps, a regular expression, a string, and a
    // tagged template, whose tag reads the source text.
    const dir = mkdtempSync(path.join(os.tmpdir(), "shim-ascii-bundle-"));
    const entry = path.join(dir, "entry.js");
    const outfile = path.join(dir, "out", "bundle.mjs");
    writeFileSync(entry, "export function f() {\n  // kept \u2014 here\n  return [/can\u2019t/.test('can\u2019t'), /a\\\u2014b/.test('a\u2014b'), '\u00e9', String.raw`\u00e9\\n`];\n}\n");

    // Act.
    await build({ ...bundleOptions(entry, outfile), logLevel: "silent" });
    const written = readFileSync(outfile, "utf8");
    const { f } = (await import(outfile)) as { f: () => unknown };

    // Assert.
    expect(/[\u0080-\uffff]/.test(written)).toBe(false);
    expect(f()).toEqual([true, true, "\u00e9", "\u00e9\\n"]);
  });
});
