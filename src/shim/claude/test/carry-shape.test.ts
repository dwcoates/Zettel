/**
 * The shape of the state two shims exchange (scripts/carry-shape.mjs): what
 * changes it, what does not, and what it refuses to carry at all.
 */
import { writeFileSync } from "node:fs";
import path from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { expandType } from "../scripts/carry-shape.mjs";
import { testTempDir } from "./temp-dir.js";

const OPTIONS: ts.CompilerOptions = { strict: true, target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext, types: [] };

/** Every source the cases declare, read by the one program they share. */
const sources: string[] = [];
let compiled: { readonly program: ts.Program; readonly files: readonly string[] } | undefined;

/** The one program over every declared source: making one costs far more than any case's own expansion. */
function compile(): NonNullable<typeof compiled> {
  if (compiled !== undefined) return compiled;
  const dir = testTempDir("carry-shape-");
  const files = sources.map((source, at) => {
    const file = path.join(dir, `carry-${at}.ts`);
    writeFileSync(file, source);
    return file;
  });
  compiled = { program: ts.createProgram(files, OPTIONS), files };
  return compiled;
}

/**
 * Declare SOURCE while the cases are collected. The answer expands its `Carry`
 * once a case runs.
 */
function shapeOf(source: string): () => string {
  if (compiled !== undefined) throw new Error("a source declared after the program was made is not in it");
  const at = sources.push(source) - 1;
  return () => {
    const { program, files } = compile();
    return expandType(program, files[at] ?? "", "Carry");
  };
}

/** A table's row, its source declared. */
function declared<Row extends { readonly source: string }>(row: Row): Row & { readonly shape: () => string } {
  return { ...row, shape: shapeOf(row.source) };
}

const BASE_SOURCE = "export interface Carry { readonly turn: { id: string } | undefined; kinds: Set<string> }";
const base = shapeOf(BASE_SOURCE);

describe("a change of the type changes the shape", () => {
  it.each([
    { name: "a field added", source: "export interface Carry { turn: { id: string } | undefined; kinds: Set<string>; more: number }" },
    { name: "a field dropped", source: "export interface Carry { turn: { id: string } | undefined }" },
    { name: "a field renamed", source: "export interface Carry { turns: { id: string } | undefined; kinds: Set<string> }" },
    { name: "a nested field retyped", source: "export interface Carry { turn: { id: number } | undefined; kinds: Set<string> }" },
    { name: "a field made optional", source: "export interface Carry { turn?: { id: string } | undefined; kinds: Set<string> }" },
    { name: "a collection's element retyped", source: "export interface Carry { turn: { id: string } | undefined; kinds: Set<number> }" },
  ].map(declared))("$name", ({ shape }) => {
    expect(shape()).not.toBe(base());
  });

  const enumOf = (value: number): (() => string) =>
    shapeOf(`enum Kind { A = 0, B = ${value} } export interface Carry { kind: Kind }`);
  const [one, two] = [enumOf(1), enumOf(2)];
  it("an enum's member renumbered", () => {
    expect(one()).not.toBe(two());
  });
});

describe("what leaves the shape alone", () => {
  it.each([
    { name: "a type's name", source: "interface Turn { id: string } export interface Carry { turn: Turn | undefined; kinds: Set<string> }" },
    { name: "the order of the fields", source: "export interface Carry { kinds: Set<string>; turn: { id: string } | undefined }" },
    { name: "read-only marks", source: "export interface Carry { turn: { readonly id: string } | undefined; readonly kinds: ReadonlySet<string> }" },
    { name: "an alias of the standard library", source: "export interface Carry extends Omit<{ turn: { id: string } | undefined; kinds: Set<string>; dropped: 1 }, 'dropped'> {}" },
  ].map(declared))("$name", ({ shape }) => {
    expect(shape()).toBe(base());
  });
});

const recursive = shapeOf("export interface Carry { next: Carry | undefined }");
it("ends on a type that names itself", () => {
  expect(recursive()).toBe("#0\n#0={next:#0|undefined}");
});

describe("what cannot be carried fails the build, naming the field", () => {
  it.each([
    { name: "a function", source: "export interface Carry { done: { resolve: () => void } }", says: "Carry.done.resolve is a function" },
    { name: "a class instance", source: "class Box { x = 1 } export interface Carry { box: Box }", says: "Carry.box is an instance of class Box" },
  ].map(declared))("$name", ({ shape, says }) => {
    expect(shape).toThrow(says);
  });

  const other = shapeOf("export interface Other { a: 1 }");
  it("a type the file does not export", () => {
    expect(other).toThrow("exports no Carry");
  });
});
