// @vitest-environment jsdom
/**
 * test/worker-page.ts: what one file left on the page never reaches the next.
 */
import { describe, expect, it } from "vitest";
import { overlayDismissal } from "../src/overlay/dismiss.js";
import { restoreWorkerPage } from "./worker-page.js";

describe("restoreWorkerPage", () => {
  it("takes off a stylesheet a module left in the head", () => {
    // Arrange
    const style = document.createElement("style");
    style.textContent = "div { display: flex }";
    document.head.append(style);

    // Act
    restoreWorkerPage();

    // Assert
    expect(document.styleSheets).toHaveLength(0);
  });

  it("empties the document's dismissal of an overlay no test disposed", () => {
    // Arrange
    overlayDismissal(document).register({ name: "left", holds: () => false, close: () => false });

    // Act
    restoreWorkerPage();

    // Assert
    expect(overlayDismissal(document).registered()).toEqual([]);
  });

  it("puts the page's address back", () => {
    // Arrange
    window.history.replaceState(null, "", "/?workspace=ws-left");

    // Act
    restoreWorkerPage();

    // Assert
    expect(window.location.search).toBe("");
  });

  it.each(["localStorage", "sessionStorage"] as const)("empties %s", (storage) => {
    // Arrange
    window[storage].setItem("left", "behind");

    // Act
    restoreWorkerPage();

    // Assert
    expect(window[storage]).toHaveLength(0);
  });
});
