/**
 * A helper program of the shim's, compiled from Go by `pretest:integration`
 * into dist/, beside the bundle.
 */
import { statSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const DIST = path.resolve(import.meta.dirname, "../../dist");

/**
 * The helper called NAME, compiled from the directories SOURCES.
 *
 * A HELPER HAS A MODULE OF ITS OWN, WHICH NAMES ITS SOURCES by
 * `new URL("...", import.meta.url)`. dist/ is a build's output, so no test's
 * reuse key holds it: the URLs are how each test that imports the module is keyed
 * on the program it runs (tools/test/runner/internal/reuse/tsimports.go). A directory
 * that is not there would key it on nothing, so it is an error.
 */
export function helperBinary(name: string, sources: readonly URL[]): string {
  for (const source of sources) {
    if (statSync(source, { throwIfNoEntry: false })?.isDirectory() !== true) {
      throw new Error(`${name} is compiled from ${fileURLToPath(source)}, which is no directory`);
    }
  }
  return path.join(DIST, name);
}
