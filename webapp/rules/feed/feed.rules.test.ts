/**
 * THE FEED'S TAIL OWNER IS BUILT IN ONE PLACE: a rule over the sources and
 * the webkit pages.
 */
import { describe, expect, it } from "vitest";
import { srcDir, textUnder, webkitPages } from "../files-under.js";

describe("createFeedTail", () => {
  it("is the one place the feed's tail owner is built, in production and in the webkit pages", () => {
    // Arrange
    const sources = [...textUnder(srcDir), ...webkitPages()];
    // Act
    const builders = sources
      .filter(([, src]) => /new TailFollow\(/.test(src))
      .map(([path]) => path);
    // Assert
    expect([sources.length > 5, builders]).toEqual([true, ["feed/feed.ts"]]);
  });
});
