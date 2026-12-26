/**
 * replace-file.ts — the one way the shim replaces a file's whole content.
 *
 * ATOMIC: the bytes are staged beside the file and renamed over it, which is
 * atomic within one directory, so a reader finds the old file or the new one and
 * never a partial one. A failure throws, leaving the file as it was and nothing
 * staged beside it. The
 * directory must exist. A content too large to hold is written a piece at a
 * time, by a function handed the staged file open for writing.
 */
import { closeSync, openSync, renameSync, rmSync, writeFileSync } from "node:fs";

export function replaceFile(
  file: string,
  data: string | Uint8Array | ((staged: number) => void),
  options: {
    /** The mode the staged file is created with, under the process's umask. */
    readonly mode?: number;
    /** Run on the staged file before it takes the file's place. */
    readonly beforeRename?: (staged: string) => void;
  } = {},
): void {
  // A PROCESS'S OWN NAME, so two shims replacing one file never share a staged one.
  const staged = `${file}.${String(process.pid)}.tmp`;
  try {
    if (typeof data === "function") {
      const fd = openSync(staged, "w", options.mode);
      try {
        data(fd);
      } finally {
        closeSync(fd);
      }
    } else {
      writeFileSync(staged, data, options.mode === undefined ? {} : { mode: options.mode });
    }
    options.beforeRename?.(staged);
    renameSync(staged, file);
  } catch (err) {
    discard(staged, err);
    throw err;
  }
}

/** Remove the file staged by a replacement that failed with CAUSE; a removal that fails too is thrown with it. */
function discard(staged: string, cause: unknown): void {
  try {
    rmSync(staged, { force: true });
  } catch (err) {
    throw new AggregateError([cause, err], `replace file: ${String(cause)}; its staged ${staged} could not be removed: ${String(err)}`, { cause: err });
  }
}
