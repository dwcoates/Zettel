// file-reads.mjs -- records which test file reads what of the checkout, in a
// batch of vitest files the test runner (testrun) confines as one unit.
//
// A batch runs under one profile that allows whatever any of its files
// declares, so the kernel cannot refuse a file a read only another file
// declares, though that file's own reuse key does not hold it. Each worker
// loads this before anything else (suites' vitest units, --execArgv), and the
// runner checks the record against each file's own inputs
// (tools/test/runner/internal/reuse/batchreads.go).
//
// It appends one JSON line per distinct read to the path in
// ZETTEL_TESTRUN_READS:
//
//   {"file": "<test file>", "kind": "read"|"list"|"stat", "path": "<absolute path>"}
//
// A read is one through node:fs of a path in the checkout
// (ZETTEL_TESTRUN_READS_ROOT) while a test file is current, spelled under the
// checkout's real path. What a module reads as it loads counts for the file that
// loaded it first, so in a worker several files share, a later file's use of
// that module is not seen. Nor is the loading of a module, which vitest's main
// process does, nor what a child process reads: a helper that has one read for a
// test file looks each of those files up itself, for every file it serves
// (src/webapp/test/webkit/bundle.ts).
import fs from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

function required(name) {
  const value = process.env[name];
  if (!value) {
    throw new Error(`file-reads.mjs: ${name} is not set`);
  }
  return value;
}

const out = required("ZETTEL_TESTRUN_READS");
const named = required("ZETTEL_TESTRUN_READS_ROOT");
const root = fs.realpathSync(named);
const append = fs.appendFileSync;
const seen = new Set();

/** P spelled under the checkout's real path, null outside the checkout. */
function inCheckout(p) {
  for (const base of [root, named]) {
    if (p === base) return root;
    if (p.startsWith(base + path.sep)) return root + p.slice(base.length);
  }
  return null;
}

function pathOf(p) {
  if (typeof p === "string") return path.resolve(p);
  if (p instanceof URL && p.protocol === "file:") return fileURLToPath(p);
  if (Buffer.isBuffer(p)) return path.resolve(p.toString());
  return null;
}

function record(kind, p) {
  // Vitest's worker state names the test file it is on, none between runs.
  const file = globalThis.__vitest_worker__?.filepath;
  const asked = pathOf(p);
  const read = file && asked && inCheckout(asked);
  if (!read) return;
  const line = `${JSON.stringify({ file: inCheckout(file) ?? file, kind, path: read })}\n`;
  if (seen.has(line)) return;
  seen.add(line);
  append(out, line);
}

/** Whether open(2) FLAGS only write. */
function writesOnly(flags) {
  if (typeof flags === "string") return /^[wa]/.test(flags) && !flags.includes("+");
  return typeof flags === "number" && (flags & 3) === fs.constants.O_WRONLY;
}

function wrap(owner, name, kind) {
  const real = owner[name];
  function recorded(p, ...rest) {
    if (!(name === "open" || name === "openSync") || !writesOnly(rest[0])) record(kind, p);
    return real.call(this, p, ...rest);
  }
  Object.defineProperties(recorded, Object.getOwnPropertyDescriptors(real));
  owner[name] = recorded;
}

const kinds = {
  read: ["readFile", "open", "copyFile", "cp"],
  list: ["readdir", "opendir"],
  stat: ["stat", "lstat", "access", "realpath", "readlink", "statfs"],
};
for (const [kind, names] of Object.entries(kinds)) {
  for (const name of names) {
    wrap(fs, name, kind);
    wrap(fs, `${name}Sync`, kind);
    wrap(fs.promises, name, kind);
  }
}
for (const name of ["exists", "existsSync", "watch", "watchFile"]) {
  wrap(fs, name, "stat");
}
wrap(fs.promises, "watch", "stat");
wrap(fs.realpath, "native", "stat");
wrap(fs.realpathSync, "native", "stat");
wrap(fs, "createReadStream", "read");
syncBuiltinESMExports();

// The record exists once a worker started, though none of its files read a thing.
append(out, "");
