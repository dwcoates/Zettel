/**
 * THE SHARED RECURSIVE FILE WALK (`rules/files-under.ts`), AND THE PROOF EVERY
 * SCAN USES IT.
 */
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { codeUnder, filesUnder, sourceNamesIn, srcDir, testCodeFiles, testDir, textUnder, webappRoot, webkitPages } from "./files-under.js";
import { sourceReads } from "./source-reads.js";
import { codeOf } from "../test/source-text.js";

const here = dirname(fileURLToPath(import.meta.url));

describe("filesUnder", () => {
  let root = "";

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), "files-under-"));
    mkdirSync(join(root, "b", "deep"), { recursive: true });
    for (const file of ["a.ts", "a.html", "b/c.ts", "b/deep/d.ts", "b/deep/e.css", "b/view.tsx", "z.ts"]) writeFileSync(join(root, file), "");
  });

  afterEach(() => {
    rmSync(root, { recursive: true, force: true });
  });

  it.each([
    { name: "keeps .ts and .tsx sources by default, at every depth, in walk order", suffixes: undefined, want: ["a.ts", "b/c.ts", "b/deep/d.ts", "b/view.tsx", "z.ts"] },
    { name: "keeps a file ending with any of several suffixes", suffixes: [".ts", ".html"], want: ["a.html", "a.ts", "b/c.ts", "b/deep/d.ts", "z.ts"] },
    { name: "keeps nothing when no file ends with the suffix", suffixes: [".json"], want: [] },
  ])("$name", ({ suffixes, want }) => {
    // Arrange / Act
    const files = filesUnder(root, suffixes).map((file) => relative(root, file));
    // Assert
    expect(files).toEqual(want);
  });

  it("answers full paths under the directory", () => {
    // Arrange / Act
    const files = filesUnder(join(root, "b"));
    // Assert
    expect(files).toEqual([join(root, "b", "c.ts"), join(root, "b", "deep", "d.ts"), join(root, "b", "view.tsx")]);
  });

  it("throws when the directory does not exist", () => {
    // Arrange / Act / Assert
    expect(() => filesUnder(join(root, "missing"))).toThrow(/ENOENT/);
  });
});

describe("textUnder", () => {
  let root = "";

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), "text-under-"));
    mkdirSync(join(root, "b"));
    writeFileSync(join(root, "a.ts"), "const a = 1; // kept\n");
    writeFileSync(join(root, "b", "c.tsx"), "export const c = 2;\n");
    writeFileSync(join(root, "b", "d.css"), "/* not a source */");
  });

  afterEach(() => {
    rmSync(root, { recursive: true, force: true });
  });

  it("keys every .ts and .tsx source by its path under the directory, in walk order", () => {
    expect([...textUnder(root).keys()]).toEqual(["a.ts", join("b", "c.tsx")]);
  });

  it("answers each file as it is written, comments included", () => {
    expect(textUnder(root).get("a.ts")).toBe("const a = 1; // kept\n");
  });

  it("reads a directory once, however often it is asked for", () => {
    expect(textUnder(root)).toBe(textUnder(root));
  });

  it("throws when the directory does not exist", () => {
    expect(() => textUnder(join(root, "missing"))).toThrow(/ENOENT/);
  });

  it("reads a directory whose first read failed once it exists", () => {
    // Arrange
    const late = join(root, "late");
    expect(() => textUnder(late)).toThrow(/ENOENT/);
    mkdirSync(late);
    writeFileSync(join(late, "e.ts"), "");
    // Act / Assert
    expect([...textUnder(late).keys()]).toEqual(["e.ts"]);
  });
});

describe("webkitPages", () => {
  it("answers exactly the page modules directly in test/webkit", () => {
    // Arrange
    const want = sourceNamesIn(join(testDir, "webkit")).filter((name) => name.endsWith("-page.ts") || name.endsWith("-page.tsx"));
    // Act
    const pages = [...webkitPages().keys()];
    // Assert
    expect(pages).toEqual(want);
    expect(pages.length).toBeGreaterThan(0);
  });
});

describe("codeUnder", () => {
  let root = "";

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), "code-under-"));
    mkdirSync(join(root, "b"), { recursive: true });
    writeFileSync(join(root, "a.ts"), "/* a block */\n// a line\nconst a = 1; // kept\n");
    writeFileSync(join(root, "b", "c.ts"), "export const c = 2;\n");
    writeFileSync(join(root, "b", "d.css"), "/* not a source */");
    writeFileSync(join(root, "e.tsx"), "export const e = () => (\n  <p>\n    {/* a JSX comment */}\n    {\n      // a line in a JSX expression\n    }\n  </p>\n);\n");
  });

  afterEach(() => {
    rmSync(root, { recursive: true, force: true });
  });

  it("keys every .ts and .tsx source by its path under the directory, in walk order", () => {
    expect([...codeUnder(root).keys()]).toEqual(["a.ts", join("b", "c.ts"), "e.tsx"]);
  });

  it("strips a TSX source's JSX and expression comments", () => {
    expect(codeUnder(root).get("e.tsx")).not.toContain("JSX");
  });

  it("answers each file as code, its comments stripped as codeOf strips them", () => {
    expect(codeUnder(root).get("a.ts")).toBe(codeOf(readFileSync(join(root, "a.ts"), "utf8")));
  });

  it("reads a directory once, however often it is asked for", () => {
    expect(codeUnder(root)).toBe(codeUnder(root));
  });

  it("throws when the directory does not exist", () => {
    expect(() => codeUnder(join(root, "missing"))).toThrow(/ENOENT/);
  });
});

describe("sourceNamesIn", () => {
  let root = "";

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), "source-names-"));
    mkdirSync(join(root, "deep"));
    for (const file of ["a.ts", "b.tsx", "c.css", "deep/d.ts"]) writeFileSync(join(root, file), "");
  });

  afterEach(() => {
    rmSync(root, { recursive: true, force: true });
  });

  it("names the .ts and .tsx sources directly in the directory", () => {
    expect(sourceNamesIn(root)).toEqual(["a.ts", "b.tsx"]);
  });

  it("throws when the directory does not exist", () => {
    expect(() => sourceNamesIn(join(root, "missing"))).toThrow(/ENOENT/);
  });
});

describe("the call sites", () => {
  it("test no file name for .ts alone", () => {
    // Arrange: a suffix test of .ts alone skips every .tsx source.
    const self = fileURLToPath(import.meta.url);
    // Act
    const narrow = testCodeFiles()
      .filter((file) => file !== self && /endsWith\("\.ts"\)/.test(readFileSync(file, "utf8")))
      .map((file) => relative(webappRoot, file));
    // Assert
    expect(narrow).toEqual([]);
  });

  it("load no source through the bundler's module glob", () => {
    // Arrange: knip reads a globbed file as one whose every export is used,
    // unless the call spells a raw query in place, so ONE such glob of src/
    // hides every unused export there is. These three hold a glob as text they
    // parse and never run.
    const owners = new Set(["source-reads.ts", "source-reads.test.ts", join("webkit", "named-files.rules.test.ts")].map((name) => join(here, name)));
    // Act
    const globs = [...testCodeFiles(), ...filesUnder(srcDir)]
      .filter((file) => !owners.has(file))
      .flatMap((file) =>
        sourceReads(codeOf(readFileSync(file, "utf8")))
          .filter((read) => read.kind === "module glob")
          .map((read) => `${relative(webappRoot, file)}: ${read.text}`),
      );
    // Assert
    expect(globs).toEqual([]);
  });

  it("read a directory's sources as code only through codeUnder", () => {
    // Arrange: the shape codeUnder replaced, one walk chained to comment-stripped reads.
    const owners = new Set([join(here, "files-under.ts"), fileURLToPath(import.meta.url)]);
    const handRolled = /filesUnder\([^;]*?codeOf\(readFileSync\(/;
    // Act
    const rolled = testCodeFiles()
      .filter((file) => !owners.has(file) && handRolled.test(readFileSync(file, "utf8")))
      .map((file) => relative(webappRoot, file));
    // Assert
    expect(rolled).toEqual([]);
  });

  it("read a directory's sources as written, keyed by path, only through textUnder", () => {
    // Arrange: the shape textUnder replaced, one walk mapped to path and text
    // pairs. A walk given suffixes of its own is another set of files.
    const owners = new Set([join(here, "files-under.ts"), fileURLToPath(import.meta.url)]);
    const handRolled = /filesUnder\((?:[^(),;]|\([^()]*\))*\)\.map\(\(\w+\) => (?:\[|\(\{)[^;]*?\breadFileSync\(/;
    // Act
    const rolled = testCodeFiles()
      .filter((file) => !owners.has(file) && handRolled.test(readFileSync(file, "utf8")))
      .map((file) => relative(webappRoot, file));
    // Assert
    expect(rolled).toEqual([]);
  });

  it("walk a directory recursively only through filesUnder", () => {
    // Arrange: a recursive walk is a directory read that also descends, or
    // node's own glob, which knip reads as it does the bundler's.
    const owners = new Set([join(here, "files-under.ts"), fileURLToPath(import.meta.url)]);
    const descends = /isDirectory\(\)|recursive:\s*true/;
    const globs = /(?<!import\.meta\.)\bglob(?:Sync)?\(/;
    // Act
    const handRolled = testCodeFiles()
      .filter((file) => !owners.has(file))
      .filter((file) => {
        const source = readFileSync(file, "utf8");
        return globs.test(source) || (/\breaddir(?:Sync)?\(/.test(source) && descends.test(source));
      })
      .map((file) => relative(webappRoot, file));
    // Assert
    expect(handRolled).toEqual([]);
  });
});
