// How a fault worker has a package evaluated anew for each visit. Its hook holds
// for a whole process, so each case is one node of its own.
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterAll, beforeAll, expect, it } from "vitest";

const HOOK = new URL("../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/packages.mjs", import.meta.url);
const ANEW = 'const anew = globalThis[Symbol.for("zettel.redundancy.packages")];\n';

/** Each module counts how often it was evaluated, by a global of its own. */
const counts = (name) => `(globalThis.${name} = (globalThis.${name} ?? 0) + 1)`;
const FILES = {
  "node_modules/plain/package.json": '{"name": "plain", "main": "index.js"}',
  "node_modules/plain/index.js": `exports.times = ${counts("plain")}; exports.inner = require("./inner.js").times; exports.registered = [];`,
  "node_modules/plain/inner.js": `exports.times = ${counts("inner")};`,
  "node_modules/@scope/modern/package.json": '{"name": "@scope/modern", "type": "module", "exports": "./index.js"}',
  "node_modules/@scope/modern/index.js": `export { part } from "./part.js"; import plain from "plain"; export const times = ${counts("modern")}; export const seen = plain;`,
  "node_modules/@scope/modern/part.js": `export const part = ${counts("part")};`,
  // As react's entry does, and node reads what it passes on before it runs any of it.
  "node_modules/passes/package.json": '{"name": "passes", "main": "index.js"}',
  "node_modules/passes/index.js": `if (globalThis.never) module.exports = require("./other.js"); else module.exports = require("./real.js");`,
  "node_modules/passes/other.js": "exports.word = 'other';",
  "node_modules/passes/real.js": `exports.word = "real"; exports.times = ${counts("real")};`,
  "node_modules/late/package.json": '{"name": "late", "main": "index.js"}',
  "node_modules/late/index.js": 'exports.modern = require("@scope/modern").times;',
  "own.mjs": `export const times = ${counts("own")};`,
};

let dir;
beforeAll(() => {
  dir = mkdtempSync(path.join(tmpdir(), "packages-"));
  for (const [name, text] of Object.entries(FILES)) {
    mkdirSync(path.dirname(path.join(dir, name)), { recursive: true });
    writeFileSync(path.join(dir, name), text);
  }
});
afterAll(() => rmSync(dir, { recursive: true }));

/** What CODE logs, as one JSON value, run with the hook in place. */
function run(code) {
  const file = path.join(dir, "case.mjs");
  writeFileSync(file, ANEW + code);
  return JSON.parse(execFileSync(process.execPath, ["--import", fileURLToPath(HOOK), file], { encoding: "utf8" }));
}

it("evaluates every module of a package once a visit, however it is loaded", () => {
  const visits = run(`
    const visits = [];
    for (let i = 0; i < 2; i += 1) {
      anew();
      const modern = await import("@scope/modern");
      const { default: plain } = await import("plain");
      const again = await import("@scope/modern");
      visits.push({ modern: modern.times, part: modern.part, plain: plain.times, inner: plain.inner, one: again === modern && modern.seen === plain, left: plain.registered.length });
      plain.registered.push("left");
    }
    console.log(JSON.stringify(visits));`);

  expect(visits).toEqual([1, 2].map((n) => ({ modern: n, part: n, plain: n, inner: n, one: true, left: 0 })));
});

it("answers whole, visit after visit, a package whose entry passes another module on", () => {
  const visits = run(`
    const visits = [];
    for (let i = 0; i < 3; i += 1) {
      anew();
      const { default: passes, word } = await import("passes");
      visits.push({ passes, word });
    }
    console.log(JSON.stringify(visits));`);

  expect(visits).toEqual([1, 2, 3].map((n) => ({ passes: { word: "real", times: n }, word: "real" })));
});

it("refuses to go on past an ES module that was required, which stays as it is", () => {
  const said = run(`
    anew();
    await import("late");
    let said = "";
    try { anew(); } catch (error) { said = error.message; }
    console.log(JSON.stringify(said));`);

  expect(said).toMatch(/modern\/index\.js is an ES module that was required/);
});

it("leaves alone a package loaded before the first visit, and a module of none", () => {
  const visits = run(`
    await import("@scope/modern");
    const visits = [];
    for (let i = 0; i < 2; i += 1) {
      anew();
      visits.push([(await import("@scope/modern")).times, (await import("plain")).default.times, (await import("./own.mjs")).times]);
    }
    console.log(JSON.stringify(visits));`);

  expect(visits).toEqual([[1, 1, 1], [1, 1, 1]]);
});
