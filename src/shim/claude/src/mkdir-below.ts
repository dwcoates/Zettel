/**
 * mkdir-below.ts — the one way the shim makes a directory under the state root.
 *
 * ONLY THE DAEMON'S BOOT MAKES THE STATE ROOT. A recursive `mkdir` on a path
 * under it would put back a root that was removed, and the daemon would then
 * name it "replaced by another directory" (2026-12-26). The daemon's own half
 * is `stateroot.MkdirBelow`. `test/parent-makers.test.ts` lists the recursive
 * calls that remain, none of them on a path under the state root.
 */
import { existsSync, mkdirSync, statSync } from "node:fs";
import path from "node:path";
import { bindLog } from "./log.js";

const LOGGER = bindLog("shim.mkdir-below", { component: "shim-mkdir-below", operation: "shim.mkdir_below" });

/**
 * Make DIR and each directory between it and ROOT that is missing, and NEVER
 * ROOT itself or anything above it. Throws on any failure; a missing ROOT is
 * also recorded, since every later write under it fails too.
 *
 * A DIR that is not below ROOT is a programming error.
 */
export function mkdirBelow(root: string, dir: string, options: { readonly mode?: number } = {}): void {
  const below = path.relative(root, dir);
  if (below === "" || below === ".." || below.startsWith(`..${path.sep}`) || path.isAbsolute(below)) {
    throw new Error(`mkdir below: ${JSON.stringify(dir)} is not below ${JSON.stringify(root)}`);
  }
  let at = root;
  for (const part of below.split(path.sep)) {
    at = path.join(at, part);
    try {
      // Not recursive, so a missing parent is refused and no step can make ROOT.
      mkdirSync(at, options);
    } catch (err) {
      const { code } = err as NodeJS.ErrnoException;
      if (code === "EEXIST" && statSync(at).isDirectory()) continue;
      if (code === "ENOENT" && !existsSync(root)) {
        LOGGER.error({ state_root: root, directory: dir, cause: err }, "the state root is gone, and only the daemon's boot makes it; nothing is made under it");
      }
      throw new Error(`mkdir below: make ${dir} below ${root}: ${(err as Error).message}`, { cause: err });
    }
  }
}
