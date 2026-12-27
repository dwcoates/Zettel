/** A merge step is worded by the daemon's record alone: no source of the page spells a step's word. */
import { describe, expect, it } from "vitest";
import { codeUnder, srcDir } from "./files-under.js";

/** The step words no other sense of English spells by chance. */
const STEP_WORDS = /resolving conflicts|fixing tests/;

describe("only the merge record words a merge step", () => {
  it("spells a step word in no src file", () => {
    const offenders = [...codeUnder(srcDir)].filter(([, code]) => STEP_WORDS.test(code)).map(([file]) => file);
    expect(offenders).toEqual([]);
  });
});
