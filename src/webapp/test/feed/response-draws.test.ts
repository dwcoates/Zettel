import { describe, expect, it } from "vitest";
import { NAMED_RESPONSES, ResponseDraws } from "../../src/feed/response-draws.js";

/** A tally of COUNT settled responses of one character each. */
function drawsOf(count: number): ResponseDraws {
  const draws = new ResponseDraws();
  for (let i = 0; i < count; i += 1) draws.note(`row-${i}`, "success", 1);
  return draws;
}

describe("ResponseDraws", () => {
  it("states zeros and names no rows when nothing was drawn", () => {
    expect(new ResponseDraws().context()).toEqual({
      responses: 0,
      response_characters: 0,
      responses_arriving: 0,
      responses_cut_short: 0,
    });
  });

  it("sums the characters and tells the arriving and the cut short apart", () => {
    // Arrange
    const draws = new ResponseDraws();
    // Act
    draws.note("a", "success", 10);
    draws.note("b", "update", 5);
    draws.note("c", "error", 2);
    // Assert
    expect(draws.context()).toEqual({
      responses: 3,
      response_characters: 17,
      responses_arriving: 1,
      responses_cut_short: 1,
      response_rows: ["a", "b", "c"],
    });
  });

  it("names every row at the most it names", () => {
    expect(drawsOf(NAMED_RESPONSES).context().response_rows).toHaveLength(NAMED_RESPONSES);
  });

  it("states the counts alone past it", () => {
    const context = drawsOf(NAMED_RESPONSES + 1).context();
    expect([context.responses, "response_rows" in context]).toEqual([NAMED_RESPONSES + 1, false]);
  });

  it("answers how many it counted", () => {
    expect(drawsOf(2).count).toBe(2);
  });
});
