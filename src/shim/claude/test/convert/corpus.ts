/**
 * The golden corpus (tests/testdata/corpus/): real, anonymized captures of the actual
 * agent binary, never transcribed copies, so a converter that only agrees with
 * our own idea of the shapes fails here rather than in production.
 *
 * A FILE OF ITS OWN, for the tests that read it: naming the directory makes the
 * corpus an input of every test file that imports this one
 * (tools/test/runner/internal/reuse/tsimports.go).
 */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { SdkMessage } from "../../src/sdk/types.js";

const CORPUS = fileURLToPath(new URL("../../../../../tests/testdata/corpus/", import.meta.url));

/** One corpus file's records, in file order. */
export function corpusLines(relativePath: string): Record<string, unknown>[] {
  return readFileSync(join(CORPUS, relativePath), "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>);
}

/** One corpus file's single record. */
export function corpusLine(relativePath: string): Record<string, unknown> {
  const [first] = corpusLines(relativePath);
  if (first === undefined) throw new Error(`corpus fixture ${relativePath} is empty`);
  return first;
}

/** One corpus stream record, as the SDK would hand it to the fold. */
export function streamMessage(name: string): SdkMessage {
  return corpusLine(join("stream", `${name}.jsonl`)) as unknown as SdkMessage;
}
