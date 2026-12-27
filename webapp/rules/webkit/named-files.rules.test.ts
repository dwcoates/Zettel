/**
 * A WEBKIT TEST NAMES EVERY FILE IT READS WHERE THE RUNNER SEES IT.
 *
 * The runner reruns a webkit test only when something in its import graph
 * changed, and the graph follows two spellings: an import, and a literal
 * `new URL("./x", import.meta.url)` (tools/test/runner/internal/reuse/tsimports.go). A
 * path built any other way is a file the test reads and the runner does not
 * know of, so an edit to it would leave a stale pass standing. The sandbox does
 * not catch it either: files that run together may each read what any of them
 * names. The rail's glyph pictures were read that way (2026-12-23).
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { codeOf } from "../../test/source-text.js";
import { filesUnder, testDir } from "../files-under.js";
import { modulesReached } from "../import-cycles.js";

/**
 * The one spelling the runner follows, as its `urlSpecifierPattern` reads it
 * off the raw source and its `Closure` keeps it: a specifier that starts with
 * `./` or `../`, and nothing between it and the parenthesis but space.
 */
const FOLLOWED = /\bnew\s+URL\s*\(\s*["']\.{1,2}\/[^"'\n]*["']\s*,\s*import\.meta\.url/g;

/** What reads or finds a file the runner does not know of, once every followed URL is taken out. */
const HIDDEN: readonly RegExp[] = [
  // Where a module learns where it is, or where the run started.
  /\bimport\.meta\b(?!\.glob\b)/,
  /\b__(dirname|filename)\b/,
  /\bprocess\.cwd\(/,
  // A followed file's directory, joined to some other file's name.
  /\bdirname\s*\(/,
  // A path relative to the directory the run started in.
  /\b(readFile|readFileSync|readdir|readdirSync|createReadStream)\s*\(\s*["'`]/,
  /\badd(Script|Style)Tag\s*\(\s*\{\s*path\b/,
  // A helper `modulesReached` does not open, though the runner follows it.
  /\bimport\s*\(\s*["'`]\./,
  /\bvi\.(mock|doMock|importActual)\s*\(\s*["'`]\./,
  /\bfrom\s*["']\.[^"'\n]*\.mjs["']/,
];

/** Whether SOURCE reads a file, or runs a helper, that the runner or this rule does not see. */
function hidesAFile(source: string): boolean {
  const code = codeOf(source.replace(FOLLOWED, ""));
  return HIDDEN.some((hidden) => hidden.test(code));
}

/**
 * What starts a process of its own, whose reads the runner's record of a test
 * file never holds (tools/test/runner/vitest/file-reads.mjs): a bundler, or a child.
 */
const READS_ELSEWHERE = /["'](esbuild|vite|rollup|(node:)?(child_process|worker_threads))["']/;

/** Whether SOURCE imports what reads files in another process. */
function readsElsewhere(source: string): boolean {
  return READS_ELSEWHERE.test(codeOf(source));
}

/** Every module of `test/` a webkit test runs, by its path under `test/`. */
const modules = modulesReached(testDir, filesUnder(path.join(testDir, "webkit")).map((file) => path.relative(testDir, file)));

describe("the files a webkit test reads", () => {
  it("are named by an import or a literal new URL", () => {
    // Act
    const hiding = modules.filter((id) => hidesAFile(readFileSync(path.join(testDir, id), "utf8")));

    // Assert
    expect(hiding).toEqual([]);
  });

  // It looks up each file a bundle was made from, for every test file it serves.
  it("are read in another process by the pages' bundler alone", () => {
    // Act
    const elsewhere = modules.filter((id) => readsElsewhere(readFileSync(path.join(testDir, id), "utf8")));

    // Assert
    expect(elsewhere).toEqual([path.join("webkit", "bundle.ts")]);
  });

  it.each([
    ["a bundler", 'import { build } from "esbuild";'],
    ["a bundler imported as the test runs", 'await import("vite")'],
    ["a child process", 'import { spawn } from "node:child_process";'],
    ["a worker", 'import { Worker } from "worker_threads";'],
  ])("may not be read by %s of a test's own", (_name, code) => {
    // Act + Assert
    expect(readsElsewhere(code)).toBe(true);
  });

  it("are looked for in the helpers outside test/webkit too", () => {
    // Act + Assert
    expect(modules).toContain("glyph-pictures.ts");
  });

  it.each([
    ["a path joined to the module's directory", 'path.join(path.dirname(fileURLToPath(import.meta.url)), "../x.svg")'],
    ["a URL of a computed name", "new URL(name, import.meta.url)"],
    ["a URL of a template", "new URL(`./${name}.svg`, import.meta.url)"],
    ["the module's own directory", 'path.join(import.meta.dirname, "x.svg")'],
    ["the module's place, taken apart", "const { url } = import.meta;"],
    ["the directory the run started in", 'path.join(process.cwd(), "x.svg")'],
    ["a URL of the module's directory", 'path.join(fileURLToPath(new URL(".", import.meta.url)), "x.svg")'],
    ["a URL that does not say it is relative", 'new URL("x.svg", import.meta.url)'],
    ["a URL with a comment before its name", 'new URL(/* the glyph */ "./x.svg", import.meta.url)'],
    ["a followed file's directory", 'path.dirname(fileURLToPath(new URL("./a.ts", import.meta.url)))'],
    ["a reader given a bare path", 'readFileSync("../images/glyphs/x.svg", "utf8")'],
    ["a tag added by path", 'page.addStyleTag({ path: "src/styles.css" })'],
    ["a helper imported as the test runs", 'await import("./helper.js")'],
    ["a helper mocked", 'vi.mock("./helper.js")'],
    ["a helper that is no TypeScript", 'import { read } from "../helper.mjs";'],
  ])("may not come from %s", (_name, code) => {
    // Act + Assert
    expect(hidesAFile(code)).toBe(true);
  });

  it.each([
    ["a literal new URL", 'readFile(new URL("../x.svg", import.meta.url), "utf8")'],
    ["a literal new URL naming a directory", 'fileURLToPath(new URL("../../images/glyphs/", import.meta.url))'],
    ["a glob of the bundler's", 'import.meta.glob("./*.css")'],
  ])("may come from %s", (_name, code) => {
    // Act + Assert
    expect(hidesAFile(code)).toBe(false);
  });
});
