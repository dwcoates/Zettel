// @vitest-environment node
/** WHAT THE LINT HOLDS TO BE SEEN OF A FILE BY OTHERS (bin/lint-reach.mjs), one edit at a time. */
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import ts from "typescript";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { globalsOf, outsideOf, programOf, reached, type FileShape, type Shape } from "../bin/lint-reach.mjs";

const parse = (text: string, name = "a.ts"): ts.SourceFile => ts.createSourceFile(name, text, ts.ScriptTarget.ES2022, true);
const outside = (text: string, name?: string): string => outsideOf(parse(text, name));

describe("outsideOf", () => {
  it.each([
    ["a comment", "/** One. */ export const a = 1; // two", "export const a = 1;"],
    ["the body of a function with a written return type", "export function f(): number { return 1; }", "export function f(): number { const b = 2; return b; }"],
    ["the body of a method with one", "export class A { f(): void {} }", "export class A { f(): void { this.f(); } }"],
    ["the body of an arrow with one", "export const f = (): void => {};", "export const f = (): void => { f(); };"],
    ["a body that comes to assign a member", "export function f(a: { b: number }): void {}", "export function f(a: { b: number }): void { a.b = 1; }"],
  ])("does not hold %s", (_what, before, after) => {
    // Act / Assert
    expect(outside(after)).toBe(outside(before));
  });

  it.each([
    ["the body of a function whose return type is inferred", "export function f() { return 1; }", "export function f() { return 2; }"],
    ["a constructor's body, which types the members it assigns", "export class A { a; constructor() { this.a = 1; } }", 'export class A { a; constructor() { this.a = ""; } }'],
    ["a private member", "export class A { private a = 1; }", 'export class A { private a = ""; }'],
    ["how a member is initialized", "export class A { a = (): void => {}; }", "export class A { a = function (): void {}; }"],
    ["a variable's value", "export const a = 1;", "export const a = 2;"],
    ["a variable a hidden body assigns", "let a = 1; export function f(): void {}", "let a = 1; export function f(): void { a = 2; }"],
    ["one a hidden body assigns by destructuring", "let a = 1; export function f(): void {}", "let a = 1; export function f(): void { [a] = [2]; }"],
    ["one a hidden body's loop assigns", "let a = 1; export function f(): void {}", "let a = 1; export function f(): void { for (a of [2]); }"],
    ["a deprecation", "export const a = 1;", "/** @deprecated */ export const a = 1;"],
    ["a reference comment", "export const a = 1;", '/// <reference types="b" />\nexport const a = 1;'],
    ["a variable a hidden body steps", "let a = 1; export function f(): void {}", "let a = 1; export function f(): void { a++; }"],
    ["one a hidden body steps back", "let a = 1; export function f(): void {}", "let a = 1; export function f(): void { --a; }"],
    ["the body of a function called where it stands", "((): void => {})(); export const a = 1;", "((): void => { throw 1; })(); export const a = 1;"],
    ["a line end that ends a statement", "export function f() { return 1 }", "export function f() { return\n1 }"],
  ])("holds %s", (_what, before, after) => {
    // Act / Assert
    expect(outside(after)).not.toBe(outside(before));
  });

  it("is the whole text of a declaration file and of JSON", () => {
    // Act / Assert
    expect([outside("declare const a: 1; // b", "a.d.ts"), outside('{ "a": 1 }', "a.json")]).toEqual(["declare const a: 1; // b", '{ "a": 1 }']);
  });
});

describe("globalsOf", () => {
  it("finds nothing global in a module", () => {
    // Act / Assert
    expect(globalsOf(parse("export const a = 1;"))).toEqual({ declared: "", names: [] });
  });

  it.each([
    ["a member added to Window, without Window itself", "declare global { interface Window { a?: 1; b(): void } }", ["a", "b"]],
    ["an interface and its members", "declare global { interface A { b: 1 } }", ["b", "A"]],
    ["variables, destructured ones too", "declare global { var a: 1; const { b, c: d }: X; }", ["a", "b", "d"]],
    ["functions, classes, types and what a namespace holds", "declare global { function a(): void; class B {} type C = 1; namespace D { const e: 1 } }", ["a", "B", "C", "D", "e"]],
    ["an addition to another module", 'declare module "vitest" { interface A { b: 1 } }', ["b", "A"]],
  ])("names %s", (_what, block, names) => {
    // Act / Assert
    expect(globalsOf(parse(`export {};\n${block}`))).toEqual({ declared: block, names });
  });

  it.each([
    ["a script", "var a = 1;"],
    ["an interface that extends another", "export {}; declare global { interface Window extends A { b: 1 } }"],
    ["a class that extends another", "export {}; declare global { class A extends B {} }"],
    ["a member with no name", "export {}; declare global { interface Window { [key: `x-${string}`]: 1 } }"],
    ["a member whose name is no plain word", 'export {}; declare global { interface Window { "a-b": 1 } }'],
    ["one inside a namespace", "export {}; declare global { namespace A { interface B { 1: 2 } } }"],
    ["a module that references another file", '/// <reference types="b" />\nexport {};'],
  ])("cannot name what %s makes global", (_what, text) => {
    // Act / Assert
    const { declared, names } = globalsOf(parse(text));
    expect([declared === "", names]).toEqual([false, undefined]);
  });
});

describe("reached", () => {
  const file = (over: Partial<FileShape> = {}): FileShape => ({ text: "t", outside: "o", imports: {}, global: "", whole: false, ...over });
  /** `c` imports `b`, which imports `a`; `d` stands alone. */
  const shape = (over: Record<string, FileShape> = {}, libraries = "l"): Shape => ({
    libraries,
    files: { a: file(), b: file({ imports: { "./a": "a" } }), c: file({ imports: { "./b": "b" } }), d: file(), ...over },
  });
  const all = ["a", "b", "c", "d"];

  it.each([
    ["nothing when nothing changed", shape(), shape(), []],
    ["everything when nothing passed before", undefined, shape(), all],
    ["everything when an installed package changed", shape(), shape({}, "other"), all],
    ["one file when only its inside changed", shape(), shape({ a: file({ text: "u" }) }), ["a"]],
    ["every importer, however far, when its outside changed", shape(), shape({ a: file({ text: "u", outside: "p" }) }), ["a", "b", "c"]],
    ["the importers of a file one of whose imports resolves elsewhere", shape(), shape({ b: file({ imports: { "./a": "d" } }) }), ["b", "c"]],
    ["a new file alone when nothing imports it", shape(), shape({ e: file() }), ["e"]],
    ["everything when a file comes to declare something global", shape(), shape({ d: file({ global: "g" }) }), all],
    ["everything when a file no longer does", shape({ d: file({ global: "g" }) }), shape(), all],
    ["everything when a file that did is gone", shape({ e: file({ global: "g" }) }), shape(), all],
    ["everything when a file that is global as a whole is reached", shape({ c: file({ whole: true, global: "g", imports: { "./b": "b" } }) }), shape({ a: file({ outside: "p" }), c: file({ whole: true, global: "g", imports: { "./b": "b" } }) }), all],
  ] as const)("is %s", (_what, before, after, names) => {
    // Act / Assert
    expect([...reached(before, after, () => false)].sort()).toEqual(names);
  });

  describe("a file that declares something global by name", () => {
    const declaring = (outside: string): Shape => shape({ a: file({ outside }), b: file({ global: "g", imports: { "./a": "a" } }) });

    it.each([
      ["its importers when no file asks for keys", false, ["a", "b", "c"]],
      ["everything when one may see it by its keys", true, all],
    ])("reaches %s", (_what, asks, names) => {
      // Act / Assert
      expect([...reached(declaring("o"), declaring("p"), () => asks)].sort()).toEqual(names);
    });
  });

  it("does not ask about keys when nothing global is reached", () => {
    // Arrange
    const asksKeys = (): boolean => {
      throw new Error("asked");
    };

    // Act / Assert
    expect(reached(shape(), shape({ a: file({ outside: "p" }) }), asksKeys).size).toBe(3);
  });

  it("ends when two files import each other", () => {
    // Arrange
    const loop = (outside: string): Shape => ({ libraries: "l", files: { a: file({ outside, imports: { "./b": "b" } }), b: file({ imports: { "./a": "a" } }) } });

    // Act / Assert
    expect([...reached(loop("o"), loop("p"), () => false)].sort()).toEqual(["a", "b"]);
  });
});

/**
 * WHAT AN EDIT REACHES IN A REAL PROGRAM: `reached` over the shapes `programOf`
 * finds before and after it. In the package, `user.ts` calls `mid.ts`, which
 * calls `leaf.ts`, and `alone.ts` imports nothing.
 *
 * Its program is typed over LIB alone, an installed package of a few lines, since
 * parsing TypeScript's own library is nearly all a small program costs. That a
 * reached file is then linted, and its error found through real types, is
 * lint.test.ts's to show.
 */
describe("programOf and reached", () => {
  const LIB = `interface Array<T> { length: number; [n: number]: T }
interface Boolean {} interface CallableFunction {} interface Function {} interface IArguments {} interface NewableFunction {}
interface Number {} interface Object {} interface RegExp {} interface String {} interface Promise<T> { then(done: (value: T) => void): void }
interface Window { name: string }
declare var window: Window & typeof globalThis;
declare var Promise: { resolve<T>(value: T): Promise<T> };
type Partial<T> = { [K in keyof T]?: T[K] };
type Extract<T, U> = T extends U ? T : never;
`;
  const TSCONFIG = { compilerOptions: { target: "ES2022", module: "ESNext", moduleResolution: "Bundler", noLib: true, types: ["lib"], strict: true, noEmit: true }, include: ["src/**/*.ts"] };
  let base: string;
  let root: string;
  const write = (file: string, text: string): void => {
    mkdirSync(path.dirname(path.join(root, file)), { recursive: true });
    writeFileSync(path.join(root, file), text);
  };
  const read = (asked: string): string | undefined => {
    try {
      return readFileSync(asked, "utf8");
    } catch {
      return undefined;
    }
  };
  let before: Shape | undefined;
  /** The files under src/ that what was written since the last call reaches: all of them at the first. */
  const reach = (): string[] => {
    const { shape, asksKeys } = programOf(root, read, before);
    const names = [...reached(before, shape, asksKeys)].filter((name) => name.startsWith("src/")).sort();
    before = shape;
    return names;
  };

  beforeEach(() => {
    base = mkdtempSync(path.join(tmpdir(), "webapp-lint-reach-"));
    root = path.join(base, "webapp");
    before = undefined;
    write("tsconfig.json", JSON.stringify(TSCONFIG));
    write("node_modules/@types/lib/index.d.ts", LIB);
    write("src/leaf.ts", "export function go(): number { return 1; }\n");
    write("src/mid.ts", 'import { go } from "./leaf";\nexport const relay = () => go();\n');
    write("src/user.ts", 'import { relay } from "./mid";\nexport function use(): void { relay(); }\n');
    write("src/alone.ts", "export const x = 1;\n");
  });

  afterEach(() => {
    rmSync(base, { recursive: true });
  });

  const PACKAGE = ["src/alone.ts", "src/leaf.ts", "src/mid.ts", "src/user.ts"];

  it("types the program over its installed library", () => {
    // Act: a name LIB lacks would be an error of the program.
    const { program } = programOf(root, read, undefined);

    // Assert
    expect(ts.getPreEmitDiagnostics(program).map((d) => ts.flattenDiagnosticMessageText(d.messageText, " "))).toEqual([]);
  });

  it("reaches every file at first, and none when nothing changed since", () => {
    // Act / Assert
    expect([reach(), reach()]).toEqual([PACKAGE, []]);
  });

  it.each<[string, Record<string, string>, string[]]>([
    ["a changed file alone when what it declares stands", { "src/leaf.ts": "export function go(): number { return 2; }\n" }, ["src/leaf.ts"]],
    ["a file two imports away when a type changed", { "src/leaf.ts": "export function go(): Promise<number> { return Promise.resolve(1); }\n" }, ["src/leaf.ts", "src/mid.ts", "src/user.ts"]],
    ["a new file alone", { "src/new.ts": "export {};\n" }, ["src/new.ts"]],
    ["every file from a new one that declares something global", { "src/script.ts": "var everywhere = 1;\n" }, ["src/alone.ts", "src/leaf.ts", "src/mid.ts", "src/script.ts", "src/user.ts"]],
    ["every file from a change to the installed library", { "node_modules/@types/lib/index.d.ts": `${LIB}interface Date {}\n` }, PACKAGE],
  ])("reaches %s", (_what, edit, names) => {
    // Arrange
    reach();
    for (const [file, text] of Object.entries(edit)) write(file, text);

    // Act / Assert
    expect(reach()).toEqual(names);
  });

  it("reaches every file when a global is withdrawn from a file that stays", () => {
    // Arrange
    write("src/window.ts", "export {};\ndeclare global { interface Window { lintDeps: number } }\n");
    reach();
    write("src/window.ts", "export {};\n");

    // Act / Assert
    expect(reach()).toEqual([...PACKAGE, "src/window.ts"]);
  });

  /**
   * What a file declares can stand while what is seen through it changes. In
   * each case the reader is untouched, still compiles, and leaves a promise
   * unhandled (or a method unbound, or a value untyped) only since the edit.
   */
  const HELD = (go: string): string => `export class Held {\n  private go = ${go};\n  run(): void { void this.go(); }\n}\n`;
  const NUMBER = "() => 1";
  const PROMISE = "() => Promise.resolve(1)";
  it.each<{ how: string; first: Record<string, string>; reader: string; edit: Record<string, string | undefined> }>([
    {
      how: "through a file that only names the type",
      first: { "src/deps.ts": "export interface Deps { go(): void }\n", "src/page.ts": 'import type { Deps } from "./deps";\nexport interface Page { deps: Deps }\n' },
      reader: 'import type { Page } from "./page";\nexport function use(p: Page): void { p.deps.go(); }\n',
      edit: { "src/deps.ts": "export interface Deps { go(): Promise<void> }\n" },
    },
    {
      how: "through a private member read by name",
      first: { "src/held.ts": HELD(NUMBER) },
      reader: 'import { Held } from "./held";\nexport function use(held: Held): void { held["go"](); }\n',
      edit: { "src/held.ts": HELD(PROMISE) },
    },
    {
      how: "through a private member another file reads",
      first: { "src/held.ts": HELD(NUMBER), "src/relay.ts": 'import type { Held } from "./held";\nexport const relay = (h: Held) => h["go"]();\n' },
      reader: 'import { Held } from "./held";\nimport { relay } from "./relay";\nexport function use(held: Held): void { relay(held); }\n',
      edit: { "src/held.ts": HELD(PROMISE) },
    },
    {
      how: "through how a member of one type was initialized",
      first: { "src/held.ts": "export class Held { go = (): void => {}; }\n" },
      reader: 'import type { Held } from "./held";\nexport const use = (held: Held): (() => void) => held.go;\n',
      edit: { "src/held.ts": "export class Held { go = function (): void {}; }\n" },
    },
    {
      how: "through a type a global names",
      first: { "src/deps.ts": "export interface Deps { go(): void }\n", "src/window.ts": 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n' },
      reader: "export function use(win: Window): void { win.lintDeps.go(); }\n",
      edit: { "src/deps.ts": "export interface Deps { go(): Promise<void> }\n" },
    },
    {
      how: "through a global's keys, by a helper that names neither",
      first: {
        "src/deps.ts": "export interface Deps { go(): void }\n",
        "src/window.ts": 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n',
        "src/pick.ts": "export function pick<T>(from: T, key: Extract<keyof T, `lint${string}`>): T[Extract<keyof T, `lint${string}`>] { return from[key]; }\n",
      },
      reader: 'import { pick } from "./pick";\nexport function use(key: Extract<keyof Window, `lint${string}`>): void { pick(window, key).go(); }\n',
      edit: { "src/deps.ts": "export interface Deps { go(): Promise<void> }\n" },
    },
    {
      how: "through a file outside the package",
      first: { "../shared.ts": "export interface Deps { go(): void }\n", "src/page.ts": 'import type { Deps } from "../../shared";\nexport interface Page { deps: Deps }\n' },
      reader: 'import type { Page } from "./page";\nexport function use(p: Page): void { p.deps.go(); }\n',
      edit: { "../shared.ts": "export interface Deps { go(): Promise<void> }\n" },
    },
    {
      how: "through an import that another file now answers",
      first: { "src/spot.ts": "export const go = (): number => 1;\n", "src/spot/index.ts": "export const go = (): Promise<number> => Promise.resolve(1);\n", "src/pass.ts": 'export { go } from "./spot";\n' },
      reader: 'import { go } from "./pass";\nexport function use(): void { go(); }\n',
      edit: { "src/spot.ts": undefined },
    },
    {
      how: "through a file that is gone",
      first: { "src/spot.ts": "export const go = (): number => 1;\n", "src/pass.ts": 'export { go } from "./spot";\n' },
      reader: 'import { go } from "./pass";\nexport const use = (): number => go();\n',
      edit: { "src/spot.ts": undefined },
    },
  ])("reaches an untouched file $how, and none that imports nothing", ({ how, first, reader, edit }) => {
    // Arrange
    for (const [file, text] of Object.entries(first)) write(file, text);
    write("src/reader.ts", reader);
    reach();
    for (const [file, text] of Object.entries(edit)) {
      if (text === undefined) rmSync(path.join(root, file));
      else write(file, text);
    }

    // Act
    const names = reach();

    // Assert: a helper that takes a type parameter's keys may see the global from any file.
    expect([names.includes("src/reader.ts"), names.includes("src/alone.ts")]).toEqual([true, how.includes("a global's keys")]);
  });

  /**
   * A generated bindings file is seen by its declarations. `a_pb.ts` declares
   * Held, Other and Kind and a constant for each, and Held holds an Inner of
   * `b_pb.ts`; `reader.ts` takes something of it. Each edit is of generated code
   * alone, but for the reader's own import.
   */
  describe("a change to generated bindings", () => {
    const A = `import type { GenMessage } from "./kit";
import { messageDesc } from "./kit";
import type { Inner } from "./b_pb";
/** @generated from message Held */
export type Held = { inner: Inner; go(): void };
export const HeldSchema: GenMessage<Held> = messageDesc(0);
export type Other = { a: number };
export const OtherSchema: GenMessage<Other> = messageDesc(1);
export enum Kind { ONE = 1 }
`;
    const B = "export type Inner = { b: number };\nexport type Apart = { c: number };\n";
    const HELD = 'import type { Held } from "../../gen/a_pb";\nexport function use(held: Held): void { held.go(); }\n';
    const WHOLE = 'import * as a from "../../gen/a_pb";\nexport function use(held: a.Held): void { held.go(); }\n';
    const otherChanged = { "../gen/a_pb.ts": A.replace("a: number", "a: string") };

    it.each<[string, string, Record<string, string>, boolean]>([
      ["not a file from a comment", HELD, { "../gen/a_pb.ts": A.replace("message Held", "message Held, reworded") }, false],
      ["not a file from a constant's value", HELD.replace("{ Held }", "{ Held, HeldSchema }"), { "../gen/a_pb.ts": A.replace("messageDesc(0)", "messageDesc(2)") }, false],
      ["not a file that takes another message", HELD, otherChanged, false],
      ["not a file from what no message it takes holds", HELD, { "../gen/b_pb.ts": B.replace("c: number", "c: string") }, false],
      ["a file from the message it takes", HELD, { "../gen/a_pb.ts": A.replace("go(): void", "go(): Promise<void>") }, true],
      ["a file from a message that its message holds", HELD, { "../gen/b_pb.ts": B.replace("b: number", "b: string") }, true],
      ["a file from a message now held from elsewhere", HELD, { "../gen/a_pb.ts": A.replace("./b_pb", "./c_pb") }, true],
      ["a file from the message whose constant it takes", 'import { HeldSchema } from "../../gen/a_pb";\nexport const use = () => HeldSchema.of;\n', { "../gen/a_pb.ts": A.replace("go(): void", "go(): Promise<void>") }, true],
      ["a file from an enum's value", 'import { Kind } from "../../gen/a_pb";\nexport const use = () => Kind.ONE;\n', { "../gen/a_pb.ts": A.replace("ONE = 1", "ONE = 2") }, true],
      ["a file from a message it takes under another name", HELD.replace("{ Held }", "{ Held as Other }").replace("held: Held", "held: Other"), { "../gen/a_pb.ts": A.replace("go(): void", "go(): Promise<void>") }, true],
      ["a file from what the message it takes came to be: deprecated", HELD, { "../gen/a_pb.ts": A.replace("message Held", "message Held\n * @deprecated") }, true],
      ["a file from the message it takes going", HELD, { "../gen/a_pb.ts": A.replace("type Held =", "type Gone =") }, true],
      ["a file that takes the whole of it", WHOLE, otherChanged, true],
      ["a file that takes the whole of it for its effect", 'import "../../gen/a_pb";\n', otherChanged, true],
      ["a file that takes the whole of it by a type", 'export type Use = import("../../gen/a_pb").Held;\n', otherChanged, true],
      ["a file that passes all of it on", 'export * from "../../gen/a_pb";\n', otherChanged, true],
      ["not a file that passes another message on", 'export { type Held } from "../../gen/a_pb";\n', otherChanged, false],
    ])("reaches %s", (_what, reader, edit, expected) => {
      // Arrange
      write("../gen/kit.ts", "export interface GenMessage<T> { of: T }\nexport declare function messageDesc<T>(at: number): GenMessage<T>;\n");
      write("../gen/a_pb.ts", A);
      write("../gen/b_pb.ts", B);
      write("../gen/c_pb.ts", B);
      write("src/reader.ts", reader);
      reach();
      for (const [file, text] of Object.entries(edit)) write(file, text);

      // Act / Assert
      expect(reach()).toEqual(expected ? ["src/reader.ts"] : []);
    });

    it.each([
      ["a function", "export function make(): Other { return { a: 1 }; }\n"],
      ["a constant whose type is inferred", "export const made = { a: 1 };\n"],
      ["a class", "export class Made {}\n"],
      ["two constants at once", "export const one: Other = { a: 1 }, two: Other = { a: 2 };\n"],
      ["a variable", "export let made: Other;\n"],
      ["a declaration it keeps to itself", "type Kept = Other;\nexport type Shown = Kept;\n"],
      ["an import of a whole module", 'import * as b from "./b_pb";\nexport type Shown = b.Inner;\n'],
    ])("is a change to all of it when it holds %s, which the generator does not write", (_what, more) => {
      // Arrange
      write("../gen/kit.ts", "export interface GenMessage<T> { of: T }\nexport declare function messageDesc<T>(at: number): GenMessage<T>;\n");
      write("../gen/b_pb.ts", B);
      write("../gen/a_pb.ts", `${A}${more}`);
      write("src/reader.ts", HELD);
      reach();
      write("../gen/a_pb.ts", `${A}${more}// more\n`);

      // Act / Assert
      expect(reach()).toEqual(["src/reader.ts"]);
    });
  });

  /**
   * `alone.ts` neither imports nor names what the global adds, so it is reached
   * only when some file may see the global by its keys.
   */
  it.each([
    ["not when no file asks for keys", "export type Keys = keyof { a: 1 };\n", false],
    ["when one asks for those of a window", "export type Keys = keyof typeof window;\n", true],
    ["when one asks for those of a type that wraps it", "export type Keys = keyof Partial<Window>;\n", true],
    ["when one asks for those of a type that extends it", "interface Mine extends Window { a: 1 }\nexport type Keys = keyof Mine;\n", true],
    ["when one asks for those of a type parameter", "export type Keys<T> = keyof T;\n", true],
    ["when one asks for those of what wraps a type parameter", "export type Keys<T> = keyof Partial<T>;\n", true],
    ["when one walks the keys of a type parameter", "export function walk<T extends object>(from: T): void { for (const key in from) void key; }\n", true],
  ])("reaches every file from what a global names %s", (_when, keys, every) => {
    // Arrange
    write("src/deps.ts", "export interface Deps { go(): void }\n");
    write("src/window.ts", 'import type { Deps } from "./deps";\ndeclare global { interface Window { lintDeps: Deps } }\n');
    write("src/keys.ts", keys);
    reach();
    write("src/deps.ts", "export interface Deps { go(): Promise<void> }\n");

    // Act / Assert
    expect(reach().includes("src/alone.ts")).toBe(every);
  });
});
