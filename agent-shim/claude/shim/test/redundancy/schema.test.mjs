// The faults `testrun redundancy vitest` injects: what each snippet answers as
// written, and under each fault laid out in it.
import { parseAst } from "vite";
import { describe, expect, it } from "vitest";
import { kindOf, layOut, regexVariants } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/schema.mjs";
import { Faults } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/runtime.mjs";
import { faulted } from "./faulted.mjs";

const NONE = undefined;

// source; what is asked of it; its answer; the answer under each fault.
const ROWS = [
  ["a value is emptied by its type", "export const f = (x: unknown) => x;", (m) => ["a", 3, true, [1], { a: 1 }, null].map(m.f), ["a", 3, true, [1], { a: 1 }, null], { "value -> zero": ["", 0, false, [], NONE, null] }],
  ["an empty list stays the same one", "const none: number[] = []; export const f = () => none; export const same = (x: unknown) => x === none;", (m) => m.same(m.f()), true, { "value -> zero": true }],
  ["a function is left alone", "export const f = (x: unknown) => x;", (m) => typeof m.f(Math.max), "function", { "value -> zero": "function" }],
  ["a returned string", 'export const f = () => "text";', (m) => m.f(), "text", { 'string -> ""': "" }],
  ["a template", "export const f = (n: number) => `n${n}`;", (m) => m.f(2), "n2", { 'string -> ""': "", "value -> zero": "n0" }],
  ["an empty string, null and undefined become something", 'export const f = () => ["", null, undefined];', (m) => m.f(), ["", null, NONE], { '"" -> "mutant"': ["mutant", null, NONE], "null -> a value": ["", "mutant", NONE], "undefined -> a value": ["", null, "mutant"] }],
  ["numbers", "export const f = () => [0, 7];", (m) => m.f(), [0, 7], { "0 -> 1": [1, 7], "literal -> 0": [0, 0], "literal + 1": [0, 8] }],
  ["a constant", "export const f = () => true;", (m) => m.f(), true, { "flip constant": false }],
  ["a condition", "export function f(x: boolean) { if (x) return 1; return 2; }", (m) => m.f(true), 1, { negate: 2 }],
  ["a negation", "export const f = (x: boolean) => !x;", (m) => m.f(true), false, { "drop !": true }],
  ["a conditional's arms", "export const f = (x: boolean, a: string, b: string) => (x ? a : b);", (m) => m.f(true, "a", "b"), "a", { negate: "b", "value -> zero": "" }],
  ["an ordered comparison", "export const f = (a: number, b: number) => [a < b, b < a, a < a];", (m) => m.f(1, 2), [true, false, false], { "< -> <=": [true, false, true], "negate <": [false, true, true] }],
  ["an equality", "export const f = (a: number) => a === 1;", (m) => m.f(1), true, { "negate ===": false }],
  ["and", "export const f = (a: unknown, b: unknown) => a && b;", (m) => m.f(1, 2), 2, { "&& -> ||": 1 }],
  ["or", "export const f = (a: unknown, b: unknown) => a || b;", (m) => m.f(1, 2), 1, { "|| -> &&": 2 }],
  ["a default taken and not", "export const f = (a: unknown) => a ?? 9;", (m) => [m.f(null), m.f(1)], [9, 1], { "drop the default": [null, 1], "always the default": [9, 9] }],
  ["an optional chain", "export const f = (a?: { b: { c: number } }) => a?.b.c;", (m) => m.f(), NONE, { "drop ?.": { threw: "zettel.faults: read from nothing" } }],
  ["a parameter's default", "export const f = ({ a = 4 }: { a?: number }, b = 5) => [a, b];", (m) => m.f({}), [4, 5], { "literal -> 0": [0, 0] }],
  ["arithmetic", "export const f = (a: number, b: number) => a - b;", (m) => m.f(5, 2), 3, { "- -> +": 7 }],
  ["a joined text loses its right part", "export const f = (a: string, b: string) => a + b;", (m) => m.f("a", "b"), "ab", { "+ -> -": "a" }],
  ["bits", "export const f = (a: number, b: number) => a | b;", (m) => m.f(1, 2), 3, { "| -> &": 0 }],
  ["a call run for what it does", "export function f() { const a: number[] = []; a.push(1); return a; }", (m) => m.f(), [1], { "remove call": [] }],
  ["an awaited call", "export async function f() { const a: number[] = []; await Promise.resolve(a.push(1)); return a; }", (m) => m.f(), [1], { "remove call": [] }],
  ["a call answers its argument", "export const f = (s: string) => s.trim();", (m) => m.f(" a "), "a", { "call -> its argument": " a " }],
  ["a call's receiver is read once", "export const f = (o: { s: string }) => o.s.trim();", (m) => { let reads = 0; m.f({ get s() { reads += 1; return " a "; } }); return reads; }, 1, {}],
  ["an assignment", "export function f() { let a = 1; a = 2; return a; }", (m) => m.f(), 2, { "remove =": 1 }],
  ["a compound assignment", "export function f(b: number) { let a = 1; a += b; return a; }", (m) => m.f(2), 3, { "remove +=": 1, "+= -> =": 2 }],
  ["one on a member", "export class C { n = 1; f(b: number) { this.n += b; return this.n; } }", (m) => new m.C().f(2), 3, { "+= -> =": 2 }],
  ["an update", "export function f() { let a = 1; a++; return a; }", (m) => m.f(), 2, { "remove ++": 1 }],
  ["a throw", 'export function f() { throw new Error("no"); }', (m) => m.f(), { threw: "no" }, { "remove throw": NONE }],
  ["a bare return", "export function f(a: number[], x: boolean) { if (x) return; a.push(1); }", (m) => { const a = []; m.f(a, true); return a; }, [], { "remove return": [1] }],
  ["break and continue", "export function f() { const a: number[] = []; for (const i of [1, 2, 3, 4]) { if (i === 2) continue; if (i === 4) break; a.push(i); } return a; }", (m) => m.f(), [1, 3], { "remove continue": [1, 2, 3], "remove break": [1, 3, 4], "range: only the first": [1] }],
  ["an else keeps its if", "export function f(a: boolean, b: boolean) { let r = 0; if (a) if (b) r = 1; else r = 2; return r; }", (m) => m.f(true, false), 2, { "remove =": 0 }],
  ["a while loop", "export function f(n: number) { let i = 0; while (i < n) i++; return i; }", (m) => m.f(3), 3, { "loop: only once": 1, "remove ++": { threw: "Hang" } }],
  ["an endless for loop ends at the bound", "export function f() { let i = 0; for (; i < 3; ) { i++; } return i; }", (m) => m.f(), 3, { "remove ++": { threw: "Hang" } }],
  ["a log level", 'export const f = () => log.warn("x");', (m) => m.f(), "warn", { "level warn -> info": "info" }],
  ["a shorthand property", "export const f = (a: number) => ({ a });", (m) => m.f(1), { a: 1 }, { "value -> zero": { a: 0 } }],
  ["a method keeps its this", "export class C { v = 7; get() { return this.v; } } export const f = () => new C().get();", (m) => m.f(), 7, { "literal + 1": 8 }],
  ["a switch", 'export function f(s: string) { switch (s) { case "a": return 1; default: return 2; } }', (m) => m.f("a"), 1, { 'string -> ""': 2 }],
  ["a regular expression's alternatives", "export const f = (s: string) => /^(ab|cd)$/.test(s);", (m) => [m.f("ab"), m.f("cd"), m.f("xcd")], [true, true, false], { "regex: drop /ab/": [false, true, false], "regex: drop /cd/": [true, false, false], "regex: drop ^": [true, true, true] }],
];

describe("each fault", () => {
  it.each(ROWS)("%s", async (_name, source, use, answer, faults) => {
    const module = await faulted(source);

    expect(await module.clean(use)).toEqual(answer);
    for (const [op, changed] of Object.entries(faults)) expect(await module.under(op, use), op).toEqual(changed);
    expect(await module.clean(use)).toEqual(answer);
  });
});

describe("the rewrite", () => {
  it("keeps every line where it was", () => {
    const code = "export function f(a, b) {\n  return a /* one\n  two */ && b\n    || b;\n}\n";

    const { code: laid } = layOut(code, parseAst(code), 1);

    expect(laid.split("\n")).toHaveLength(code.split("\n").length);
    expect(laid.split("\n").at(-2)).toBe("}");
  });

  it("numbers on from where it is told and leaves a module of no fault alone", () => {
    const code = "export const f = (a) => a;\n";

    expect(layOut(code, parseAst(code), 41).code).toBe("export const f = (a) => $zf.zero(41, a);\n");
    expect(layOut("export {};\n", parseAst("export {};\n"), 1)).toEqual({ code: "export {};\n", faults: [] });
  });

  it("says where each fault is, in which function, and of what kind", () => {
    const code = "class C {\n  m(a) {\n    return a < 1;\n  }\n}\n";

    const { faults } = layOut(code, parseAst(code), 1);

    expect(faults).toEqual([
      { op: "< -> <=", kind: "operators", start: code.indexOf("a < 1"), end: code.indexOf("a < 1") + 5, fn: "C.m" },
      { op: "negate <", kind: "operators", start: code.indexOf("a < 1"), end: code.indexOf("a < 1") + 5, fn: "C.m" },
    ]);
  });

  it("works for a function called before its module's body ran, as an import cycle does", async () => {
    const module = await faulted("export const early = f(2); export function f(a: number) { return a + 1; }");

    expect(await module.clean((m) => m.early)).toBe(3);
  });

  it("leaves a right operand that waits outside its own function", async () => {
    const module = await faulted("export const f = async (a: unknown, b: Promise<number>) => a ?? (await b);");

    expect(await module.clean((m) => m.f(null, Promise.resolve(3)))).toBe(3);
    expect(module.faults.map((fault) => fault.op)).not.toContain("drop the default");
  });
});

describe("a trace", () => {
  it.each([
    ["a value already empty", "export const f = (x: string) => x;", (m) => m.f(""), "value -> zero", false],
    ["a value that is not", "export const f = (x: string) => x;", (m) => m.f("a"), "value -> zero", true],
    ["a boundary not met", "export const f = (a: number) => a < 5;", (m) => m.f(1), "< -> <=", false],
    ["a boundary met", "export const f = (a: number) => a < 5;", (m) => m.f(5), "< -> <=", true],
    ["a default not needed", "export const f = (a: unknown) => a ?? 9;", (m) => m.f(1), "drop the default", false],
    ["a chain with something there", "export const f = (a?: { b: number }) => a?.b;", (m) => m.f({ b: 1 }), "drop ?.", false],
    ["a call that changes nothing", "export const f = (s: string) => s.trim();", (m) => m.f("a"), "call -> its argument", false],
    ["a loop over one element", "export function f(a: number[]) { let n = 0; for (const i of a) n = i; return n; }", (m) => m.f([4]), "range: only the first", false],
    ["and, with both true alike", "export const f = (a: unknown, b: unknown) => a && b;", (m) => m.f(1, 1), "&& -> ||", false],
    ["and, whose right operand never ran", "export const f = (a: unknown, b: unknown) => a && b;", (m) => m.f(0, 1), "&& -> ||", true],
  ])("of %s", async (_name, source, use, op, changes) => {
    const module = await faulted(source);

    const { reached, changed } = await module.traced(use);

    expect(reached).toContain(op);
    expect(changed.includes(op)).toBe(changes);
  });

  it("records a right operand that throws as a change", async () => {
    const module = await faulted('export const f = (a: unknown) => a && g(); function g() { throw new Error("no"); }');

    expect((await module.traced((m) => m.f(1))).changed).toContain("&& -> ||");
  });
});

describe("a pattern's variants", () => {
  it.each([
    ["a+", ["regex: drop +"], ["a"]],
    ["[a-z]", ["regex: [ -> [^"], ["[^a-z]"]],
    ["[^a|b]", ["regex: [^ -> ["], ["[a|b]"]],
    ["\\d\\.", ["regex: \\d -> \\D"], ["\\D\\."]],
    ["(?:a|b)c", ["regex: drop /a/", "regex: drop /b/"], ["(?:b)c", "(?:a)c"]],
    ["a{2,3}?", ["regex: drop {2,3}?"], ["a"]],
    ["\\(\\|", [], []],
  ])("of /%s/", (pattern, ops, patterns) => {
    const variants = regexVariants(pattern, "");

    expect(variants.map((one) => one.op)).toEqual(ops);
    expect(variants.map((one) => one.pattern)).toEqual(patterns);
  });
});

it.each([
  ["regex: drop ^", "patterns"],
  ["range: only the first", "repetition"],
  ["+= -> =", "repetition"],
  ["remove call", "statements"],
  ["value -> zero", "values"],
  ['string -> ""', "values"],
  ["flip constant", "values"],
  ["negate", "conditions"],
  ["&& -> ||", "conditions"],
  ["negate <", "operators"],
  ["drop ?.", "operators"],
])("%s is of the kind %s", (op, kind) => {
  expect(kindOf(op)).toBe(kind);
});

describe("a loop past its bound", () => {
  const TURNS = 2_048; // more than between two looks at the clock

  it("is ended, and told of once though its error was caught", () => {
    const faults = new Faults(0);
    faults.activate([], 0);

    expect(() => { for (let i = 0; i < TURNS; i += 1) faults.tick(); }).toThrow("a loop outlived its test's bound");
    expect([faults.next(), faults.next()]).toEqual([true, false]);
  });

  it("is left alone where nothing bounds it", () => {
    const faults = new Faults(0);
    faults.record();

    for (let i = 0; i < TURNS; i += 1) faults.tick();

    expect(faults.next()).toBe(false);
  });
});
