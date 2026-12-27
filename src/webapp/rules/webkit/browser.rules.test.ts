/**
 * THE ONE WEBKIT LAUNCH (`test/webkit/browser-server.ts`): no webkit suite
 * launches a browser of its own; each connects through `openBrowser`. Read off
 * the suites' text, so it runs in node with no browser.
 */
import path from "node:path";
import { describe, expect, it } from "vitest";
import { codeUnder, testDir } from "../files-under.js";

describe("a process's one WebKit", () => {
  it("is launched by the global setup alone", () => {
    // Act
    const launching = [...codeUnder(path.join(testDir, "webkit"))]
      .filter(([, code]) => /\bwebkit\s*\.\s*(launch|connect)/.test(code) || /launchServer\(\{/.test(code))
      .map(([file]) => file);

    // Assert
    expect(launching.sort()).toEqual(["browser-server.ts", "browser.ts"]);
  });
});
