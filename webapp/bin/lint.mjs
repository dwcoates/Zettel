/**
 * THE WEBAPP'S LINT (`npm run lint`): eslint over the whole package, skipping
 * only the files whose result nothing since the last passing lint can have
 * changed.
 *
 * WHY. Linting all 1,210 files cost 31 CPU-seconds in every merge gate that
 * touched the webapp (the gates' mean, 2026-12-23), nearly all of it per file.
 *
 * WHAT DECIDES A FILE'S RESULT: its own text, the lint's own setup (its config,
 * the packages installed, these scripts), and the types it sees. lint-reach.mjs
 * says which files a change reaches through those types.
 *
 * WHAT IS SKIPPED IS WHAT IS PROVEN. eslint walks the package as `eslint .`
 * does, and is told to leave out the program's unreached files. A file the
 * program does not hold is always linted.
 *
 * ONE STATE FILE holds the setup's fingerprint and the program's shape. It is
 * written whole or not at all, and only after a lint with no error during which
 * no file it judged was touched: a lint of moving files has judged no one text,
 * so it fails and says so. A missing state, or one of another setup, lints
 * everything.
 */
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, realpathSync, renameSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { TYPED_FILES } from "../eslint.config.js";
import { programOf, reached } from "./lint-reach.mjs";

/** Where the state lives, under the package; git ignores it. */
export const STATE_FILE = ".lint-cache/state.json";

/** What the lint's setup is read from, under the package: a change to any lints every file. */
export const SETUP_FILES = ["eslint.config.js", "package.json", "package-lock.json", "tsconfig.json"];

/** What the lint itself is loaded from, part of its setup too. */
const SCRIPTS = ["./lint.mjs", "./lint-reach.mjs", "../eslint.config.js"].map((file) => fileURLToPath(new URL(file, import.meta.url)));

/** The scripts touched since this process started, so perhaps after it loaded them. */
const reloaded = () => SCRIPTS.filter((file) => statSync(file).ctimeMs > performance.timeOrigin);

/** Files read once each, and whether any was touched since: an edit undone in between is a touch as well. */
class Reads {
  #stamps = new Map();

  static #stampOf(file) {
    const stat = statSync(file, { bigint: true, throwIfNoEntry: false });
    return stat === undefined ? "absent" : `${stat.ino} ${stat.ctimeNs}`;
  }

  /** FILE's text, or undefined when there is none. */
  read = (file) => {
    // An installed package's file is told by its text: an install linking it elsewhere touches it.
    if (!file.includes("/node_modules/") && !this.#stamps.has(file)) this.#stamps.set(file, Reads.#stampOf(file));
    try {
      return readFileSync(file, "utf8");
    } catch (err) {
      if (err.code === "ENOENT") return undefined;
      throw err;
    }
  };

  touched() {
    return [...this.#stamps].filter(([file, stamp]) => Reads.#stampOf(file) !== stamp).map(([file]) => file);
  }
}

/** The fingerprint of the lint's own setup in the package at ROOT. */
function setupOf(root, reads) {
  const hash = createHash("sha256").update(`${process.version}\n`);
  for (const file of [...SETUP_FILES.map((name) => path.join(root, name)), ...SCRIPTS]) {
    const text = reads.read(file);
    if (text === undefined) throw new Error(`the lint's setup lacks ${file}`);
    hash.update(`${path.basename(file)} ${text.length}\n`).update(text);
  }
  return hash.digest("hex");
}

/** The shape the last passing lint left in the state file at FILE, or undefined when none was made under SETUP. */
function shapeIn(file, setup) {
  const text = new Reads().read(file);
  if (text === undefined) return undefined;
  let state;
  try {
    state = JSON.parse(text);
  } catch (err) {
    throw new Error(`the lint's state ${file} is not JSON; delete it to lint every file`, { cause: err });
  }
  return state.setup === setup ? state.shape : undefined;
}

/** The package's files among REACH that eslint has rules for and RESULTS lack: its walk did not find what the program holds. */
async function missed(root, eslint, reach, results) {
  const linted = new Set(results.map((result) => path.relative(root, result.filePath)));
  const files = [];
  for (const name of reach) {
    if (name.startsWith("..") || linted.has(name)) continue;
    const file = path.join(root, name);
    if ((await eslint.calculateConfigForFile(file)) !== undefined) files.push(file);
  }
  return files;
}

/**
 * Lint the package at ROOT. Answers eslint's results for the files it linted,
 * how many it proved unreached, and the files touched meanwhile. The state is
 * kept when no file has an error and none was touched.
 */
export async function lintPackage(root) {
  const reads = new Reads();
  const setup = setupOf(root, reads);
  const file = path.join(root, STATE_FILE);
  const before = shapeIn(file, setup);
  const { program, asksKeys, shape } = programOf(root, reads.read, before);
  const reach = reached(before, shape, asksKeys);
  const unreached = new Set(Object.keys(shape.files).filter((name) => !name.startsWith("..") && !reach.has(name)));
  const eslint = new ESLint({
    cwd: root,
    // The one config: eslint would else look for another in each file's own directory.
    overrideConfigFile: path.join(root, "eslint.config.js"),
    overrideConfig: [
      { ignores: [(absolute) => unreached.has(path.relative(root, absolute))] },
      { files: TYPED_FILES, languageOptions: { parserOptions: { project: null, programs: [program] } } },
    ],
  });
  const results = await eslint.lintFiles(["."]);
  const touched = [...new Set([...reads.touched(), ...reloaded(), ...(await missed(root, eslint, reach, results))])];
  if (touched.length === 0 && results.every((result) => result.errorCount === 0)) {
    mkdirSync(path.dirname(file), { recursive: true });
    const next = `${file}.${process.pid}`;
    writeFileSync(next, JSON.stringify({ setup, shape }));
    renameSync(next, file);
  }
  return { results, unreached: unreached.size, touched, eslint };
}

/** Lint the package at ROOT and report it. Answers whether it passed. */
async function main(root) {
  const { results, unreached, touched, eslint } = await lintPackage(root);
  const report = await (await eslint.loadFormatter("stylish")).format(results);
  if (report !== "") console.log(report);
  const errors = results.reduce((sum, result) => sum + result.errorCount, 0);
  console.log(`linted ${results.length} files, ${errors} errors; ${unreached} files no change can reach were skipped`);
  if (touched.length > 0) console.error(`changed while the lint ran, so it judged no one text; lint again: ${touched.join(", ")}`);
  return errors === 0 && touched.length === 0;
}

if (process.argv[1] !== undefined && realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)) {
  if (!(await main(path.resolve(process.argv[2] ?? path.join(path.dirname(SCRIPTS[0]), ".."))))) process.exitCode = 1;
}
