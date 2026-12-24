// @vitest-environment node
/**
 * THE WEBAPP'S LINT (`bin/lint.mjs`) SKIPS ONLY WHAT NOTHING CAN HAVE CHANGED.
 *
 * Each case lints a small package of four files under the webapp's own eslint
 * config and tsconfig: `user.ts` calls `mid.ts`, which calls `leaf.ts`, and
 * `alone.ts` imports nothing. The rule that proves the point is type-aware:
 * whether `user.ts` leaves a promise unhandled is decided two files away.
 */
import { spawnSync } from "node:child_process";
import { copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { SETUP_FILES, STATE_FILE, lintPackage } from "../bin/lint.mjs";
import { errorLines } from "./eslint-errors.js";

/** The webapp's own files a small package is made of. Each is named by its URL, which is how the runner knows this file reads it. */
const SETUP: Record<string, URL> = {
  "eslint.config.js": new URL("../eslint.config.js", import.meta.url),
  "package.json": new URL("../package.json", import.meta.url),
  "package-lock.json": new URL("../package-lock.json", import.meta.url),
  "tsconfig.json": new URL("../tsconfig.json", import.meta.url),
};
const SCRIPTS: Record<string, URL> = {
  "lint.mjs": new URL("../bin/lint.mjs", import.meta.url),
  "lint-reach.mjs": new URL("../bin/lint-reach.mjs", import.meta.url),
};
const LINT = fileURLToPath(SCRIPTS["lint.mjs"]);
const NODE_MODULES = path.resolve(path.dirname(LINT), "../node_modules");

/** One case lints the package up to three times: 2.0s at most (measured 2026-12-23, load 42). */
const LINTS_TIMEOUT_MS = 5_000;
/** One lint as a command of its own, where node, eslint and TypeScript start with it: 2.9s at most (same run). */
const COMMAND_TIMEOUT_MS = 8_000;

const LEAF = "export function go(): number { return 1; }\n";
const LEAF_BODY = "export function go(): number { return 2; }\n";
const LEAF_PROMISE = "export function go(): Promise<number> { return Promise.resolve(1); }\n";
const USER = 'import { relay } from "./mid";\nexport function use(): void { relay(); }\n';
const UNHANDLED = "src/user.ts:2:31 @typescript-eslint/no-floating-promises";

describe("lintPackage", { timeout: LINTS_TIMEOUT_MS }, () => {
  let base: string;
  let root: string;
  const write = (file: string, text: string): void => writeFileSync(path.join(root, file), text);
  const read = (file: string): string => readFileSync(path.join(root, file), "utf8");

  /** Lint the package: the files under src/ it linted, and each error without its prose. */
  async function lint(): Promise<{ linted: string[]; errors: string[] }> {
    const { results } = await lintPackage(root);
    return {
      linted: results.map((r) => path.relative(root, r.filePath)).filter((f) => f.startsWith("src/")).sort(),
      errors: errorLines(results, root).map((line) => line.split(": ")[0]),
    };
  }

  beforeEach(() => {
    base = mkdtempSync(path.join(tmpdir(), "webapp-lint-"));
    root = path.join(base, "webapp");
    mkdirSync(path.join(root, "src"), { recursive: true });
    symlinkSync(NODE_MODULES, path.join(root, "node_modules"));
    for (const [file, url] of Object.entries(SETUP)) copyFileSync(url, path.join(root, file));
    write("src/leaf.ts", LEAF);
    write("src/mid.ts", 'import { go } from "./leaf";\nexport const relay = () => go();\n');
    write("src/user.ts", USER);
    write("src/alone.ts", "export const x = 1;\n");
  });

  afterEach(() => {
    rmSync(base, { recursive: true });
  });

  it("is set up by the files these cases copy", () => {
    // Act / Assert
    expect(Object.keys(SETUP)).toEqual(SETUP_FILES);
  });

  it("lints every file when no lint has passed before", async () => {
    // Act / Assert
    expect(await lint()).toEqual({ linted: ["src/alone.ts", "src/leaf.ts", "src/mid.ts", "src/user.ts"], errors: [] });
  });

  it("lints nothing again when nothing changed, run after run", async () => {
    // Arrange
    await lint();

    // Act
    const [second, third] = [await lint(), await lint()];

    // Assert
    expect([second.linted, third.linted]).toEqual([[], []]);
  });

  it("lints a changed file alone when what it declares stands", async () => {
    // Arrange
    await lint();
    write("src/leaf.ts", LEAF_BODY);

    // Act / Assert
    expect((await lint()).linted).toEqual(["src/leaf.ts"]);
  });

  it("fails an untouched file when a type it sees changed two files away", async () => {
    // Arrange
    await lint();
    write("src/leaf.ts", LEAF_PROMISE);

    // Act / Assert
    expect(await lint()).toEqual({ linted: ["src/leaf.ts", "src/mid.ts", "src/user.ts"], errors: [UNHANDLED] });
  });

  it("goes on failing until the error is fixed: a failed lint keeps no state", async () => {
    // Arrange
    await lint();
    write("src/leaf.ts", LEAF_PROMISE);
    await lint();

    // Act / Assert
    expect((await lint()).errors).toEqual([UNHANDLED]);
  });

  it("lints a new file", async () => {
    // Arrange
    await lint();
    write("src/new.ts", "debugger;\nexport {};\n");

    // Act / Assert
    expect(await lint()).toEqual({ linted: ["src/new.ts"], errors: ["src/new.ts:1:1 no-debugger"] });
  });

  it("lints every file when a new one declares something global", async () => {
    // Arrange: a file with no import or export is a script, whose names every file sees.
    await lint();
    write("src/script.ts", "var everywhere = 1;\n");

    // Act / Assert
    expect((await lint()).linted).toHaveLength(5);
  });

  /**
   * What a file declares can stand while what is seen through it changes. In
   * each case USER is untouched, still compiles, and leaves a promise unhandled
   * (or a method unbound) only since the edit.
   */
  const HELD = (go: string): string => `export class Held {\n  private go = ${go};\n  run(): void { void this.go(); }\n}\n`;
  const NUMBER = "() => 1";
  const PROMISE = "() => Promise.resolve(1)";
  const FLOATING = "@typescript-eslint/no-floating-promises";
  it.each<{ how: string; before: Record<string, string>; reader: string; edit: Record<string, string | undefined>; error: string }>([
    {
      how: "through a file that only names the type",
      before: { "src/deps.ts": "export interface Deps { go(): void }\n", "src/page.ts": 'import type { Deps } from "./deps";\nexport interface Page { deps: Deps }\n' },
      reader: 'import type { Page } from "./page";\nexport function use(p: Page): void { p.deps.go(); }\n',
      edit: { "src/deps.ts": "export interface Deps { go(): Promise<void> }\n" },
      error: `2:38 ${FLOATING}`,
    },
    {
      how: "through a private member read by name",
      before: { "src/held.ts": HELD(NUMBER) },
      reader: 'import { Held } from "./held";\nexport function use(held: Held): void { held["go"](); }\n',
      edit: { "src/held.ts": HELD(PROMISE) },
      error: `2:41 ${FLOATING}`,
    },
    {
      how: "through a private member another file reads",
      before: { "src/held.ts": HELD(NUMBER), "src/relay.ts": 'import type { Held } from "./held";\nexport const relay = (h: Held) => h["go"]();\n' },
      reader: 'import { Held } from "./held";\nimport { relay } from "./relay";\nexport function use(held: Held): void { relay(held); }\n',
      edit: { "src/held.ts": HELD(PROMISE) },
      error: `3:41 ${FLOATING}`,
    },
    {
      how: "through how a member of one type was initialized",
      before: { "src/held.ts": "export class Held { go = (): void => {}; }\n" },
      reader: 'import type { Held } from "./held";\nexport const use = (held: Held): (() => void) => held.go;\n',
      edit: { "src/held.ts": "export class Held { go = function (): void {}; }\n" },
      error: "2:50 @typescript-eslint/unbound-method",
    },
    {
      how: "through a type a global names",
      before: { "src/deps.ts": "export interface Deps { go(): void }\n", "src/window.ts": 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n' },
      reader: "export function use(win: Window): void { win.lintDeps.go(); }\n",
      edit: { "src/deps.ts": "export interface Deps { go(): Promise<void> }\n" },
      error: `1:42 ${FLOATING}`,
    },
    {
      how: "through a global's keys, by a helper that names neither",
      before: {
        "src/deps.ts": "export interface Deps { go(): void }\n",
        "src/window.ts": 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n',
        "src/pick.ts": "export function pick<T>(from: T, key: Extract<keyof T, `lint${string}`>): T[Extract<keyof T, `lint${string}`>] { return from[key]; }\n",
      },
      reader: 'import { pick } from "./pick";\nexport function use(key: Extract<keyof Window, `lint${string}`>): void { pick(window, key).go(); }\n',
      edit: { "src/deps.ts": "export interface Deps { go(): Promise<void> }\n" },
      error: `2:74 ${FLOATING}`,
    },
    {
      how: "through a file outside the package",
      before: { "../shared.ts": "export interface Deps { go(): void }\n", "src/page.ts": 'import type { Deps } from "../../shared";\nexport interface Page { deps: Deps }\n' },
      reader: 'import type { Page } from "./page";\nexport function use(p: Page): void { p.deps.go(); }\n',
      edit: { "../shared.ts": "export interface Deps { go(): Promise<void> }\n" },
      error: `2:38 ${FLOATING}`,
    },
    {
      how: "through an import that another file now answers",
      before: { "src/spot.ts": "export const go = (): number => 1;\n", "src/spot/index.ts": "export const go = (): Promise<number> => Promise.resolve(1);\n", "src/pass.ts": 'export { go } from "./spot";\n' },
      reader: 'import { go } from "./pass";\nexport function use(): void { go(); }\n',
      edit: { "src/spot.ts": undefined },
      error: `2:31 ${FLOATING}`,
    },
    {
      how: "through a file that is gone",
      before: { "src/spot.ts": "export const go = (): number => 1;\n", "src/pass.ts": 'export { go } from "./spot";\n' },
      reader: 'import { go } from "./pass";\nexport const use = (): number => go();\n',
      edit: { "src/spot.ts": undefined },
      error: "2:34 @typescript-eslint/no-unsafe-return",
    },
  ])("fails an untouched file reached $how", async ({ before, reader, edit, error }) => {
    // Arrange
    mkdirSync(path.join(root, "src/spot"));
    for (const [file, text] of Object.entries(before)) write(file, text);
    write("src/reader.ts", reader);
    expect((await lint()).errors).toEqual([]);
    for (const [file, text] of Object.entries(edit)) {
      if (text === undefined) rmSync(path.join(root, file));
      else write(file, text);
    }

    // Act / Assert
    expect((await lint()).errors).toContain(`src/reader.ts:${error}`);
  });

  /**
   * `alone.ts` neither imports nor names what the global adds, so it is linted
   * again only when some file may see the global by its keys.
   */
  it.each([
    ["not when no file asks for keys", "export type Keys = keyof { a: 1 };\n", false],
    ["when one asks for those of a window", "export type Keys = keyof typeof window;\n", true],
    ["when one asks for those of a type that wraps it", "export type Keys = keyof Partial<Window>;\n", true],
    ["when one asks for those of a type that extends it", "interface Mine extends Window { a: 1 }\nexport type Keys = keyof Mine;\n", true],
    ["when one asks for those of a type parameter", "export type Keys<T> = keyof T;\n", true],
    ["when one asks for those of what wraps a type parameter", "export type Keys<T> = keyof Partial<T>;\n", true],
    ["when one walks the keys of a type parameter", "export function walk<T extends object>(from: T): void { for (const key in from) void key; }\n", true],
  ])("reaches every file from what a global names %s", async (_when, keys, every) => {
    // Arrange
    write("src/deps.ts", "export interface Deps { go(): void }\n");
    write("src/window.ts", 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n');
    write("src/keys.ts", keys);
    expect((await lint()).errors).toEqual([]);
    write("src/deps.ts", "export interface Deps { go(): Promise<void> }\n");

    // Act / Assert
    expect((await lint()).linted.includes("src/alone.ts")).toBe(every);
  });

  it("lints every file when a global is withdrawn from a file that stays", async () => {
    // Arrange
    write("src/window.ts", "export {};\ndeclare global { interface Window { lintDeps: number } }\n");
    await lint();
    write("src/window.ts", "export {};\n");

    // Act / Assert
    expect((await lint()).linted).toHaveLength(5);
  });

  it("always lints a file the typed program does not hold", async () => {
    // Arrange
    write("root.mjs", "export const y = 1;\n");
    await lint();
    write("root.mjs", "debugger;\n");

    // Act / Assert
    expect((await lint()).errors).toEqual(["root.mjs:1:1 no-debugger"]);
  });

  it.each(SETUP_FILES)("lints every file again when %s changed", async (file) => {
    // Arrange: a trailing newline, which changes no setting.
    await lint();
    write(file, `${read(file)}\n`);

    // Act / Assert
    expect((await lint()).linted).toHaveLength(4);
  });

  it("lints nothing in another checkout of the same files given this one's state", async () => {
    // Arrange
    await lint();
    const other = path.join(base, "other");
    cpSync(root, other, { recursive: true, verbatimSymlinks: true });

    // Act
    const { unreached } = await lintPackage(other);

    // Assert
    expect(unreached).toBe(4);
  });

  it("obeys no other config in a directory of its own", async () => {
    // Arrange
    write("src/eslint.config.js", "export default [];\n");
    write("src/alone.ts", "debugger;\nexport {};\n");

    // Act / Assert
    expect((await lint()).errors).toEqual(["src/alone.ts:1:1 no-debugger"]);
  });

  it("refuses a state file it cannot read, rather than linting less", async () => {
    // Arrange
    await lint();
    write(STATE_FILE, "{");

    // Act / Assert
    await expect(lint()).rejects.toThrow(`${STATE_FILE} is not JSON; delete it to lint every file`);
  });

  it("refuses a package without its setup", async () => {
    // Arrange
    rmSync(path.join(root, "tsconfig.json"));

    // Act / Assert
    await expect(lint()).rejects.toThrow(/the lint's setup lacks .*tsconfig\.json/);
  });

  it("writes no state when a file has an error", async () => {
    // Arrange
    write("src/alone.ts", "debugger;\n");

    // Act
    await lint();

    // Assert
    expect(existsSync(path.join(root, STATE_FILE))).toBe(false);
  });

  /** Make the lint rewrite FILE, its text unchanged, once its own config is loaded: an edit in the middle of a lint. */
  const touchMidLint = (file: string): void => {
    const target = JSON.stringify(path.join(root, file));
    write("eslint.config.js", `${read("eslint.config.js")}\nimport { readFileSync, writeFileSync } from "node:fs";\nwriteFileSync(${target}, readFileSync(${target}));\n`);
  };

  it.each(["tsconfig.json", "src/leaf.ts"])("keeps no state of a lint during which %s was touched", async (file) => {
    // Arrange
    touchMidLint(file);

    // Act
    const { results, touched } = await lintPackage(root);

    // Assert
    expect({ errors: errorLines(results, root), touched, kept: existsSync(path.join(root, STATE_FILE)) }).toEqual({ errors: [], touched: [path.join(root, file)], kept: false });
  });

  it("keeps no state when eslint's walk missed a file the program holds", async () => {
    // Arrange: a directory is away while eslint walks, and back when it has passed.
    mkdirSync(path.join(root, "src/sub"));
    write("src/sub/moved.ts", "debugger;\nexport {};\n");
    const [here, away] = [path.join(root, "src/sub"), path.join(base, "away")].map((dir) => JSON.stringify(dir));
    write(
      "eslint.config.js",
      `${read("eslint.config.js").replace("export default tseslint.config(", "const own = tseslint.config(")}
import { existsSync, renameSync } from "node:fs";
renameSync(${here}, ${away});
const comesBack = (file) => {
  if (file.endsWith("user.ts") && existsSync(${away})) renameSync(${away}, ${here});
  return false;
};
export default [...own, { ignores: [comesBack] }];
`,
    );

    // Act
    const { touched } = await lintPackage(root);

    // Assert
    expect({ touched, kept: existsSync(path.join(root, STATE_FILE)) }).toEqual({ touched: [path.join(root, "src/sub/moved.ts")], kept: false });
  });

  it("keeps no state when its own scripts were touched since the process started", async () => {
    // Arrange: a process that started before any file was written.
    Object.defineProperty(performance, "timeOrigin", { value: 0, configurable: true });

    // Act
    const { touched } = await lintPackage(root);
    Reflect.deleteProperty(performance, "timeOrigin");

    // Assert
    expect({ touched, kept: existsSync(path.join(root, STATE_FILE)) }).toEqual({
      touched: [...Object.values(SCRIPTS), SETUP["eslint.config.js"]].map((url) => fileURLToPath(url)),
      kept: false,
    });
  });

  describe("as a command", { timeout: 3 * COMMAND_TIMEOUT_MS }, () => {
    const command = (script: string): { status: number | null; out: string } => {
      const { status, stdout, stderr } = spawnSync(process.execPath, [script, root], { encoding: "utf8", timeout: COMMAND_TIMEOUT_MS });
      return { status, out: stdout + stderr };
    };

    it("exits 0 when no file has an error", () => {
      // Act / Assert
      expect(command(LINT)).toEqual({ status: 0, out: expect.stringMatching(/^linted \d+ files, 0 errors; 0 files/) as string });
    });

    it("exits 1 and names the error when a file has one", () => {
      // Arrange
      write("src/alone.ts", "debugger;\n");

      // Act / Assert
      expect(command(LINT)).toEqual({ status: 1, out: expect.stringContaining("no-debugger") as string });
    });

    it("exits 1 and names the file when one was touched meanwhile", () => {
      // Arrange
      touchMidLint("src/leaf.ts");

      // Act / Assert
      expect(command(LINT)).toEqual({ status: 1, out: expect.stringMatching(/lint again: .*src\/leaf\.ts/) as string });
    });

    it.each(Object.keys(SCRIPTS))("lints every file again when its script %s changed", (changed) => {
      // Arrange: the package's own copy of the scripts.
      mkdirSync(path.join(root, "bin"));
      for (const [script, url] of Object.entries(SCRIPTS)) copyFileSync(url, path.join(root, "bin", script));
      const own = path.join(root, "bin/lint.mjs");
      command(own);
      expect(command(own).out).toContain("; 4 files no change can reach");
      write(`bin/${changed}`, `${read(`bin/${changed}`)}\n`);

      // Act / Assert
      expect(command(own).out).toContain("; 0 files no change can reach");
    });
  });
});
