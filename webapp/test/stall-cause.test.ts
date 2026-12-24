// What a stall's record says held the page. See src/stall-cause.ts.
import { describe, expect, it } from "vitest";

import { MAX_NAMED_CAUSES, stallCause } from "../src/stall-cause.js";
import type { Attribution, CauseShare } from "../src/work-ledger.js";

const share = (name: string, ms: number, count = 1, longestMs = ms): CauseShare => ({ source: "timer", name, ms, count, longestMs });

function attribution(causes: CauseShare[], over: Partial<Attribution> = {}): Attribution {
  return { windowMs: 200, causes, unattributedMs: 0, truncated: false, ...over };
}

describe("stallCause", () => {
  it("states each cause by source and name, with its total, count and longest piece", () => {
    // Act
    const said = stallCause(attribution([share("ticker", 70, 3, 40)], { unattributedMs: 130 }));

    // Assert
    expect(said).toEqual({
      causes: [{ cause: "timer:ticker", ms: 70, count: 3, longest_ms: 40 }],
      longest: { cause: "timer:ticker", ms: 40 },
      unattributed_ms: 130,
    });
  });

  it("names the longest single piece, whichever cause took the most in all", () => {
    // Act
    const said = stallCause(attribution([share("many", 90, 9, 10), share("one", 60)]));

    // Assert
    expect(said.longest).toEqual({ cause: "timer:one", ms: 60 });
  });

  it("names no longest piece when nothing was timed", () => {
    expect(stallCause(attribution([], { unattributedMs: 200 }))).toEqual({ causes: [], longest: null, unattributed_ms: 200 });
  });

  it("adds up the causes past the ones it names", () => {
    // Arrange
    const causes = Array.from({ length: MAX_NAMED_CAUSES + 2 }, (_, i) => share(`t${i}`, 20 - i));

    // Act
    const said = stallCause(attribution(causes));

    // Assert
    expect(said.causes).toHaveLength(MAX_NAMED_CAUSES);
    expect(said.other_causes).toEqual({ causes: 2, ms: 10 + 9 });
  });

  it("rounds to a tenth of a millisecond", () => {
    // Act
    const said = stallCause(attribution([share("a", 10.04)], { unattributedMs: 1.26 }));

    // Assert
    expect([said.causes[0]?.ms, said.unattributed_ms]).toEqual([10, 1.3]);
  });

  it("says when the ledger no longer held the window's oldest work", () => {
    expect(stallCause(attribution([], { truncated: true })).truncated).toBe(true);
  });
});
