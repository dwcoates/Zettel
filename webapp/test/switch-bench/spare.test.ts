// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { assigned, holdBootUntilAssigned } from "./spare";

/** Put the document at SEARCH, in the bench's web view unless BARE; what it posts lands in the answer. */
function pageAt(search: string, bare = false): string[] {
  const posted: string[] = [];
  window.history.replaceState(null, "", search);
  if (!bare) vi.stubGlobal("webkit", { messageHandlers: { zettel: { postMessage: (body: string) => posted.push(body) } } });
  return posted;
}

afterEach(() => {
  vi.unstubAllGlobals();
  delete window.zettelSpare;
  window.history.replaceState(null, "", "/");
});

describe("holdBootUntilAssigned", () => {
  it("holds the one boot, and imports what holds it", () => {
    // Act
    const held = holdBootUntilAssigned("const started = other\n    ? 1\n    : boot();\n", "/bench/spare.ts");

    // Assert
    expect(held).toBe('import { assigned } from "/bench/spare.ts";\nconst started = other\n    ? 1\n    : assigned(window).then(boot);\n');
  });

  it.each([
    ["no boot", "start();\n", 0],
    ["two boots", "    : boot();\n    : boot();\n", 2],
  ])("refuses a source with %s", (_, main, count) => {
    // Act / Assert
    expect(() => holdBootUntilAssigned(main, "/bench/spare.ts")).toThrow(`src/main.ts holds ${String(count)} boots`);
  });
});

describe("assigned", () => {
  it("settles at once for a page loaded at its workspace's address, posting nothing", async () => {
    // Arrange
    const posted = pageAt("/?workspace=sb0&dir=%2Ftmp%2Fsb0");

    // Act
    await assigned(window);

    // Assert
    expect(posted).toEqual([]);
    expect(window.zettelSpare).toBeUndefined();
  });

  it("says a spare is ready and waits for its page", async () => {
    // Arrange
    const posted = pageAt("/?spare=1");
    const settled = vi.fn();

    // Act -- the macrotask runs after every reaction a settled wait would have.
    void assigned(window).then(settled);
    await new Promise((resolve) => {
      const { port1, port2 } = new MessageChannel();
      port1.onmessage = () => {
        port1.close();
        resolve(undefined);
      };
      port2.postMessage(null);
    });

    // Assert
    expect(posted).toEqual([JSON.stringify({ kind: "spareReady" })]);
    expect(settled).not.toHaveBeenCalled();
  });

  it("puts the assigned page's query in the address before it settles, and takes no second", async () => {
    // Arrange
    pageAt("/?spare=1");
    const waiting = assigned(window).then(() => window.location.search);

    // Act
    window.zettelSpare?.assign("?workspace=sb0&dir=%2Ftmp%2Fsb0");

    // Assert
    expect(await waiting).toBe("?workspace=sb0&dir=%2Ftmp%2Fsb0");
    expect(window.zettelSpare).toBeUndefined();
  });

  it("refuses a spare page outside the bench's web view", async () => {
    // Arrange
    pageAt("/?spare=1", true);

    // Act / Assert
    await expect(assigned(window)).rejects.toThrow("a spare page stands in no web view of the bench");
  });
});
