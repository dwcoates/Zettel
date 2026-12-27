/** paintedFrames (test/webkit/painted-frames.ts) is the one painted-frame clock of the WebKit pages. */
import { describe, expect, it } from "vitest";
import { webkitPages } from "./files-under.js";

describe("paintedFrames", () => {
  it("is the one painted-frame clock: no WebKit page observes a resize of its own", () => {
    // Arrange
    const pages = webkitPages();
    const measuring = [...pages].filter(([, src]) => /paintedFrames\(/.test(src));
    // Act
    const ownObservers = [...pages]
      .filter(([, src]) => /new ResizeObserver\(/.test(src))
      .map(([path]) => path);
    // Assert
    expect([measuring.length >= 2, ownObservers]).toEqual([true, []]);
  });
});
