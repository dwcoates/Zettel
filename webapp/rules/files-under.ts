/**
 * THE ONE RECURSIVE FILE WALK the rule suite's source scans share. Every scan
 * that asks "which files under this directory say X" lists them here, so the
 * walk (which files it keeps, in what order, read how) cannot drift between
 * scans. It reads synchronously: a scan awaiting each of some two hundred
 * reads in turn outran the suite's timeout on a busy merge gate.
 */
import { readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { codeOf } from "../test/source-text.js";

/** The webapp package's root, the directory `src/`, `test/` and `rules/` sit in. */
export const webappRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");

/** The suffixes a TypeScript source of the webapp has: what every source scan reads. */
export const SOURCE_SUFFIXES: readonly string[] = [".ts", ".tsx"];

/** The webapp's sources. */
export const srcDir = join(webappRoot, "src");

/** The webapp's behavior tests and their helpers. */
export const testDir = join(webappRoot, "test");

/** The webapp's rule tests and their helpers: this directory. */
export const rulesDir = join(webappRoot, "rules");

/**
 * Every file of the webapp's own test code whose path ends with one of
 * SUFFIXES: `test/` first, then `rules/`, each in `filesUnder` order. A scan
 * that holds the TEST code to a rule walks both, since the rule tests moved
 * out of `test/` are test code all the same.
 */
export function testCodeFiles(suffixes: readonly string[] = SOURCE_SUFFIXES): string[] {
  return [...filesUnder(testDir, suffixes), ...filesUnder(rulesDir, suffixes)];
}

/**
 * Every file under DIR whose path ends with one of SUFFIXES, recursively, as
 * full paths: each directory's entries in `readdirSync` order, a
 * subdirectory's files in place of its name.
 */
export function filesUnder(dir: string, suffixes: readonly string[] = SOURCE_SUFFIXES): string[] {
  return readdirSync(dir).flatMap((name) => {
    const full = join(dir, name);
    if (statSync(full).isDirectory()) return filesUnder(full, suffixes);
    return endsWithAny(full, suffixes) ? [full] : [];
  });
}

/**
 * The names of the sources directly in DIR, in `readdirSync` order: what a
 * scan of one directory alone, its subdirectories aside, lists.
 */
export function sourceNamesIn(dir: string): string[] {
  return readdirSync(dir).filter((name) => endsWithAny(name, SOURCE_SUFFIXES));
}

function endsWithAny(path: string, suffixes: readonly string[]): boolean {
  return suffixes.some((suffix) => path.endsWith(suffix));
}

/** What each directory's sources read as, by the directory asked for. */
type Sources = ReadonlyMap<string, string>;
const texts = new Map<string, Sources>();
const codes = new Map<string, Sources>();

/** What CACHE holds for DIR, READ once and kept. */
function readOnce(cache: Map<string, Sources>, dir: string, read: () => Sources): Sources {
  let sources = cache.get(dir);
  if (sources === undefined) {
    sources = read();
    cache.set(dir, sources);
  }
  return sources;
}

/**
 * Every source file under DIR as it is written, comments included, keyed by its
 * path under DIR. READ ONCE PER PROCESS: some forty rules ask for all of `src/`,
 * and nothing edits a source while the rules run. A rule reads the sources
 * through here or `codeUnder`, never through `import.meta.glob`, which loads
 * each file as a module of its own, and which knip reads as a use of everything
 * the file exports unless the call spells a raw query in place.
 */
export function textUnder(dir: string): Sources {
  return readOnce(texts, dir, () => new Map(filesUnder(dir).map((path) => [relative(dir, path), readFileSync(path, "utf8")])));
}

/** The page modules the WebKit suites bundle, as written, by their paths under `test/webkit`. */
export function webkitPages(): Sources {
  return new Map([...textUnder(join(testDir, "webkit"))].filter(([path]) => /^[^/]*-page\.tsx?$/.test(path)));
}

/**
 * Every source file under DIR as code, keyed by its path under DIR, comments
 * stripped (`codeOf`): what a scan reads when it asks which sources CALL
 * something, as opposed to which merely mention it. Read once, as `textUnder`.
 */
export function codeUnder(dir: string): Sources {
  return readOnce(codes, dir, () => new Map([...textUnder(dir)].map(([path, text]) => [path, codeOf(text)])));
}
