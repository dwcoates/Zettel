/**
 * EACH FILE'S OWN BROWSER OVER THE PROCESS'S ONE WEBKIT (browser.ts): what one
 * connection opens, no other sees or closes.
 */
import { beforeAll, describe, expect, it } from "vitest";
import { openBrowser } from "./browser";

describe("openBrowser", () => {
  const seen: { contexts?: number; survivor?: string } = {};

  beforeAll(async () => {
    const [first, second] = await Promise.all([openBrowser(), openBrowser()]);
    const page = await first.newPage();
    await page.setContent("<title>first</title>");
    seen.contexts = second.contexts().length;
    const other = await second.newPage();
    await other.setContent("<title>second</title>");
    await first.close();
    seen.survivor = await other.title();
    await second.close();
  });

  it("shows one connection none of another's pages", () => {
    // Arrange + Act: the hook's two connections. Assert
    expect(seen.contexts).toBe(0);
  });

  it("leaves the other connections' pages open when one closes", () => {
    // Arrange + Act: the hook's close of the first. Assert
    expect(seen.survivor).toBe("second");
  });
});
