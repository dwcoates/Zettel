/**
 * THE PROOF THAT A WAITING PUSH MAY BE REPLACED UNDRAWN (src/feed/feed-delivery.ts)
 * READS A RESPONSE THROUGH THE READERS ITS DRAWING CALLS, never a copy of them:
 * a check the drawing made alone would let a push it refuses go unreported.
 */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { codeOf } from "../../test/source-text.js";
import { srcDir } from "../files-under.js";

/** Each reader, and the module whose drawing calls it. */
const SHARED: readonly [reader: string, drawing: string][] = [
  ["orderKeyOf", "feed/feed-view.ts"],
  ["readRowHover", "feed/hover-stamp.ts"],
  ["readFeedResponse", "feed/cards/response.ts"],
  ["readAnswers", "feed/entries.ts"],
  ["readTree", "metaprompt-tree.ts"],
  ["readEntryTree", "feed/entry-tree.ts"],
  ["byKind", "bubble/body.ts"],
];

/** How many times FILE's code calls NAME, its declaration not counted. */
function calls(file: string, name: string): number {
  const code = codeOf(readFileSync(join(srcDir, file), "utf8"));
  return [...code.matchAll(new RegExp(`(?<!function )\\b${name}(?:<[^>]*>)?\\(`, "g"))].length;
}

describe("what the proof of a waiting push reads", () => {
  it.each(SHARED)("is read by %s, which the drawing in %s calls too", (reader, drawing) => {
    // Act: the proof is `provenToDraw` and the `proveProse` it calls.
    const proof = calls("feed/feed-delivery.ts", reader) + calls("bubble/body.ts", reader);
    // Assert: byKind's one module holds both the drawing and the proof.
    expect([proof > 0, calls(drawing, reader) >= (reader === "byKind" ? 2 : 1)]).toEqual([true, true]);
  });
});
