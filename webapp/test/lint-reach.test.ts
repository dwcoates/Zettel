// @vitest-environment node
/** WHAT THE LINT HOLDS TO BE SEEN OF A FILE BY OTHERS (bin/lint-reach.mjs), one edit at a time. */
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { globalsOf, outsideOf, reached, type FileShape, type Shape } from "../bin/lint-reach.mjs";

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
