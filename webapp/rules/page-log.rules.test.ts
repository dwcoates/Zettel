/** installPageLogger (test/webkit/page-log.ts) is the one logger setup of the WebKit pages. */
import { describe, expect, it } from "vitest";
import { webkitPages } from "./files-under.js";

describe("installPageLogger", () => {
  it("is the one logger setup: no WebKit page installs a logger of its own", () => {
    // Arrange
    const pages = webkitPages();
    const sharing = [...pages.values()].filter((src) => /installPageLogger\(/.test(src));
    // Act
    const own = [...pages]
      .filter(([, src]) => /\bsetLogger\(|\bbindLogContext\(/.test(src))
      .map(([path]) => path);
    // Assert
    expect([sharing.length >= 5, own]).toEqual([true, []]);
  });
});
