/**
 * Where Zettel's own files stand in its checkout, as the tracked file
 * `.zettel/layout.json` names them. This is the TypeScript resolver of
 * `src/proto/vocab/layout.json`'s contract, which every other runtime's resolver is
 * asserted against too.
 *
 * The same file marks a directory as a checkout of Zettel, so the root is found
 * by it and never by counting directories: a landing may move this code.
 *
 * Nothing here has a default: a missing or malformed file, or a missing entry,
 * is an error naming the file.
 */
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";

/** The layout file, relative to the repository root. It never moves. */
export const LAYOUT_FILE = ".zettel/layout.json";

/** The layout's two groups: tracked sources, and built artifacts. */
export type LayoutGroup = "sources" | "artifacts";

/**
 * The root of the checkout that FROM stands in: the nearest directory at or
 * above FROM that holds the layout file.
 */
export function findRoot(from: string): string {
  let dir = path.resolve(from);
  for (;;) {
    if (existsSync(path.join(dir, LAYOUT_FILE))) return dir;
    const up = path.dirname(dir);
    if (up === dir) {
      throw new Error(`shim: no directory at or above ${from} holds ${LAYOUT_FILE}, so it stands in no checkout of Zettel`);
    }
    dir = up;
  }
}

/** Whether VALUE is a JSON object, as opposed to a list, a scalar or null. */
function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * The absolute path of GROUP's NAME in ROOT's layout, read from the file at
 * each call, since a landing moves a location under a running process.
 */
export function layoutPath(root: string, group: LayoutGroup, name: string): string {
  const file = path.join(root, LAYOUT_FILE);
  const refuse = (why: string, cause?: unknown): Error => new Error(`shim: the layout file ${file}: ${why}`, { cause });
  let parsed: unknown;
  try {
    parsed = JSON.parse(readFileSync(file, "utf8"));
  } catch (err) {
    throw refuse(`cannot be read: ${err instanceof Error ? err.message : String(err)}`, err);
  }
  if (!isObject(parsed)) throw refuse("is not a JSON object");
  const entries = parsed[group];
  if (!isObject(entries)) throw refuse(`has no ${group} object`);
  if (!Object.hasOwn(entries, name)) throw refuse(`has no ${group} entry ${name}`);
  const relative = entries[name];
  if (typeof relative !== "string") throw refuse(`the ${group} entry ${name} is not a string`);
  if (relative.split("/").some((step) => step === "" || step === "." || step === "..")) {
    throw refuse(`the ${group} entry ${name} is ${JSON.stringify(relative)}, not a clean path relative to the repository root`);
  }
  return path.join(root, relative);
}
