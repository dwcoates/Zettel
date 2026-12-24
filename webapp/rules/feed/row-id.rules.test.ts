/**
 * THE FEED ROW ATTRIBUTE IS SPELLED ONCE (src/feed/row-id.ts): a rule over
 * every other source.
 */
import { describe, expect, it } from "vitest";
import { srcDir, textUnder } from "../files-under.js";

describe("the feed row attribute is spelled once", () => {
  const sources = textUnder(srcDir);
  const others = [...sources].filter(([path]) => path !== "feed/row-id.ts");

  it("scans a real set of modules, so an empty walk cannot pass it", () => {
    // Arrange + Act + Assert
    expect(others.length).toBeGreaterThan(5);
  });

  it("finds the attribute as a string literal in no other module", () => {
    // Arrange + Act -- a quoted or templated spelling, not a mention in prose.
    const found = others.filter(([, src]) => /["']\[?data-feed-row\b|`\[data-feed-row=/.test(src)).map(([path]) => path);
    // Assert
    expect(found).toEqual([]);
  });
});
