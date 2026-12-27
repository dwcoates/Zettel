// @vitest-environment node
/**
 * THE WEBAPP'S LINT (`bin/lint.mjs`) SKIPS ONLY WHAT NOTHING CAN HAVE CHANGED.
 *
 * ONE STORY RUNS UNDER THE WEBAPP'S OWN CONFIG AND TSCONFIG, since each such lint
 * types its program over TypeScript's whole library, nearly all it costs: a file
 * nobody touched fails for a type two files away, in a file eslint never opens,
 * so eslint judged by the program the lint built.
 *
 * EVERY OTHER CASE IS ABOUT WHAT THE LINT ITSELF DOES (the state it reads, writes,
 * keeps and refuses, and what it hands lint-reach.mjs), which no rule and no
 * library decides, so it runs under a small config and a program with no
 * library. Which files a change reaches is lint-reach.test.ts's.
 */
import { spawnSync } from "node:child_process";
import { copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { SETUP_FILES, STATE_FILE, lintPackage } from "../bin/lint.mjs";
import { errorLines } from "./eslint-errors.js";

/** The webapp's own files the story's package is made of. Each is named by its URL, which is how the runner knows this file reads it. */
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
const NODE_MODULES = path.resolve(path.dirname(fileURLToPath(SCRIPTS["lint.mjs"])), "../node_modules");

/** The setup every other case starts from. The lint's own copy, where a case runs one, takes TYPED_FILES from it. */
const SMALL_SETUP: Record<string, string> = {
  "eslint.config.js": 'export const TYPED_FILES = ["src/**/*.ts"];\nexport default [{ files: ["**/*.ts", "**/*.mjs"], rules: { "no-debugger": "error" } }];\n',
  "package.json": '{ "type": "module" }\n',
  "package-lock.json": "{}\n",
  "tsconfig.json": '{ "compilerOptions": { "module": "ESNext", "moduleResolution": "Bundler", "noLib": true, "types": [], "noEmit": true }, "include": ["src/**/*.ts"] }\n',
};

/** The story lints the package three times: 2.0s at most for a case of three such lints (measured 2026-12-23, load 42), 1.0s at load 5. */
const STORY_TIMEOUT_MS = 5_000;
/**
 * One lint as a command of its own, where node, eslint and TypeScript start with
 * it: 0.30s at load 5 (measured 2026-12-26). Under the webapp's own config, which
 * loads and types far more, the same command took 2.9s at most at load 42.
 */
const COMMAND_TIMEOUT_MS = 3_000;

const ALL = ["src/alone.ts", "src/leaf.ts", "src/mid.ts", "src/user.ts"];

describe("lintPackage", () => {
  let base: string;
  let root: string;
  const write = (file: string, text: string): void => writeFileSync(path.join(root, file), text);
  const read = (file: string): string => readFileSync(path.join(root, file), "utf8");
  const kept = (): boolean => existsSync(path.join(root, STATE_FILE));

  /** Lint the package: the files under src/ it linted, and each error without its prose. */
  async function lint(): Promise<{ linted: string[]; errors: string[] }> {
    const { results } = await lintPackage(root);
    return {
      linted: results.map((r) => path.relative(root, r.filePath)).filter((f) => f.startsWith("src/")).sort(),
      errors: errorLines(results, root).map((line) => line.split(": ")[0]),
    };
  }

  /** `user.ts` calls `mid.ts`, which calls `leaf.ts`, and `alone.ts` imports nothing. */
  beforeEach(() => {
    base = mkdtempSync(path.join(tmpdir(), "webapp-lint-"));
    root = path.join(base, "webapp");
    mkdirSync(path.join(root, "src"), { recursive: true });
    symlinkSync(NODE_MODULES, path.join(root, "node_modules"));
    for (const [file, text] of Object.entries(SMALL_SETUP)) write(file, text);
    write("src/leaf.ts", "export function go() { return 1; }\n");
    write("src/mid.ts", 'import { go } from "./leaf";\nexport const relay = () => go();\n');
    write("src/user.ts", 'import { relay } from "./mid";\nexport function use() { relay(); }\n');
    write("src/alone.ts", "export const x = 1;\n");
  });

  /** Have this process seem to have started at MS, for the case. */
  const startedAt = (ms: number): void => void Object.defineProperty(performance, "timeOrigin", { value: ms, configurable: true });

  afterEach(() => {
    Reflect.deleteProperty(performance, "timeOrigin");
    rmSync(base, { recursive: true });
  });

  it("fails an untouched file for a type two files away, by the webapp's own rules, until it is fixed", { timeout: STORY_TIMEOUT_MS }, async () => {
    // Arrange: the type is of a file outside the package, which eslint never
    // opens, so only the program the lint built knows it changed. `root.mjs` is
    // linted beside, and that program does not hold it.
    for (const [file, url] of Object.entries(SETUP)) copyFileSync(url, path.join(root, file));
    write("root.mjs", "export const y = 1;\n");
    write("../shared.ts", "export interface Deps { go(): void }\n");
    write("src/page.ts", 'import type { Deps } from "../../shared";\nexport interface Page { deps: Deps }\n');
    write("src/reader.ts", 'import type { Page } from "./page";\nexport function use(p: Page): void { p.deps.go(); }\n');
    const passed = await lint();
    write("../shared.ts", "export interface Deps { go(): Promise<void> }\n");

    // Act
    const [failed, again] = [await lint(), await lint()];

    // Assert
    const unhandled = { linted: ["src/page.ts", "src/reader.ts"], errors: ["src/reader.ts:2:38 @typescript-eslint/no-floating-promises"] };
    const all = ["src/alone.ts", "src/leaf.ts", "src/mid.ts", "src/page.ts", "src/reader.ts", "src/user.ts"];
    expect([passed, failed, again]).toEqual([{ linted: all, errors: [] }, unhandled, unhandled]);
  });

  it("lints every file when a type a global names changes and a file asks for keys, and nothing until it changes", async () => {
    // Arrange: `alone.ts` neither imports nor names what the global adds. The
    // parser is told the root, which it refuses to guess once the story ran here.
    write("eslint.config.js", 'import tseslint from "typescript-eslint";\nexport default [{ files: ["**/*.ts"], languageOptions: { parser: tseslint.parser, parserOptions: { tsconfigRootDir: import.meta.dirname } } }];\n');
    write("src/deps.ts", "export interface Deps { go(): void }\n");
    write("src/window.ts", 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n');
    write("src/keys.ts", "export type Keys<T> = keyof T;\n");
    await lint();
    const unchanged = await lint();
    write("src/deps.ts", "export interface Deps { go(): number }\n");

    // Act
    const changed = await lint();

    // Assert
    expect([unchanged.linted, changed.linted]).toEqual([[], ["src/alone.ts", "src/deps.ts", "src/keys.ts", "src/leaf.ts", "src/mid.ts", "src/user.ts", "src/window.ts"]]);
  });

  it("is set up by the files these cases write", () => {
    // Act / Assert
    expect([Object.keys(SETUP), Object.keys(SMALL_SETUP)]).toEqual([SETUP_FILES, SETUP_FILES]);
  });

  it("lints every file when no lint has passed before", async () => {
    // Act / Assert
    expect(await lint()).toEqual({ linted: ALL, errors: [] });
  });

  it("lints nothing again when nothing changed, run after run", async () => {
    // Arrange
    await lint();

    // Act
    const [second, third] = [await lint(), await lint()];

    // Assert
    expect([second.linted, third.linted]).toEqual([[], []]);
  });

  it("lints the files a change reaches, and no other", async () => {
    // Arrange
    await lint();
    write("src/leaf.ts", "export function go() { return 2; }\n");

    // Act / Assert
    expect((await lint()).linted).toEqual(["src/leaf.ts", "src/mid.ts", "src/user.ts"]);
  });

  it("goes on failing until the error is fixed: a failed lint keeps no state", async () => {
    // Arrange
    await lint();
    write("src/alone.ts", "debugger;\nexport {};\n");
    await lint();

    // Act / Assert
    expect(await lint()).toEqual({ linted: ["src/alone.ts"], errors: ["src/alone.ts:1:1 no-debugger"] });
  });

  it("lints a new file", async () => {
    // Arrange
    await lint();
    write("src/new.ts", "debugger;\nexport {};\n");

    // Act / Assert
    expect(await lint()).toEqual({ linted: ["src/new.ts"], errors: ["src/new.ts:1:1 no-debugger"] });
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
    expect((await lint()).linted).toEqual(ALL);
  });

  it("lints nothing in another checkout of the same files given this one's state", async () => {
    // Arrange
    await lint();
    const other = path.join(base, "other");
    cpSync(root, other, { recursive: true, verbatimSymlinks: true });

    // Act
    const { unreached } = await lintPackage(other);

    // Assert
    expect(unreached).toBe(ALL.length);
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
    expect(kept()).toBe(false);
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
    expect({ errors: errorLines(results, root), touched, kept: kept() }).toEqual({ errors: [], touched: [path.join(root, file)], kept: false });
  });

  it("keeps no state when eslint's walk missed a file the program holds", async () => {
    // Arrange: a directory is away while eslint walks, and back when it has passed.
    mkdirSync(path.join(root, "src/sub"));
    write("src/sub/moved.ts", "debugger;\nexport {};\n");
    const [here, away] = [path.join(root, "src/sub"), path.join(base, "away")].map((dir) => JSON.stringify(dir));
    write(
      "eslint.config.js",
      `${read("eslint.config.js").replace("export default", "const own =")}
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
    expect({ touched, kept: kept() }).toEqual({ touched: [path.join(root, "src/sub/moved.ts")], kept: false });
  });

  it("keeps no state when its own scripts were touched since the process started", async () => {
    // Arrange: a process that started before any file was written.
    startedAt(0);

    // Act
    const { touched } = await lintPackage(root);

    // Assert
    expect({ touched, kept: kept() }).toEqual({
      touched: [...Object.values(SCRIPTS), SETUP["eslint.config.js"]].map((url) => fileURLToPath(url)),
      kept: false,
    });
  });

  describe("as a command", { timeout: COMMAND_TIMEOUT_MS }, () => {
    /** The package's own copy of the lint, which loads none of the webapp's rules. */
    beforeEach(() => {
      mkdirSync(path.join(root, "bin"));
      for (const [script, url] of Object.entries(SCRIPTS)) copyFileSync(url, path.join(root, "bin", script));
    });
    const command = (...args: string[]): { status: number | null; out: string } => {
      const { status, stdout, stderr } = spawnSync(process.execPath, [path.join(root, "bin/lint.mjs"), ...args], { encoding: "utf8", timeout: COMMAND_TIMEOUT_MS });
      return { status, out: stdout + stderr };
    };

    it("exits 0 when no file of its own package has an error, and lints every file again only when a script of its own changed", { timeout: 4 * COMMAND_TIMEOUT_MS }, () => {
      // Act
      const runs = [command(), command()];
      for (const script of Object.keys(SCRIPTS)) {
        write(`bin/${script}`, `${read(`bin/${script}`)}\n`);
        runs.push(command());
      }

      // Assert
      const passed = (skipped: number): unknown => ({ status: 0, out: expect.stringMatching(new RegExp(`^linted \\d+ files, 0 errors; ${skipped} files no change can reach`)) as string });
      expect(runs).toEqual([passed(0), passed(ALL.length), passed(0), passed(0)]);
    });

    it("exits 1 and names the error when a file of the package it is given has one", () => {
      // Arrange
      write("src/alone.ts", "debugger;\n");

      // Act / Assert
      expect(command(root)).toEqual({ status: 1, out: expect.stringContaining("no-debugger") as string });
    });

    it("exits 1 and names the file when one was touched meanwhile", () => {
      // Arrange
      touchMidLint("src/leaf.ts");

      // Act / Assert
      expect(command(root)).toEqual({ status: 1, out: expect.stringMatching(/lint again: .*src\/leaf\.ts/) as string });
    });
  });
});
