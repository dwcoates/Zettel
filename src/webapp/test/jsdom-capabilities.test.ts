// @vitest-environment jsdom
import { describe, expect, it, onTestFinished } from "vitest";
import { workerHeartbeat } from "../src/stall-heartbeat.js";
import { installJsdomCapabilities } from "./jsdom-capabilities.js";

describe("the jsdom capabilities", () => {
  it.each([
    { name: "ResizeObserver", present: (): boolean => typeof globalThis.ResizeObserver === "function" },
    { name: "IntersectionObserver", present: (): boolean => typeof globalThis.IntersectionObserver === "function" },
    { name: "Range.getClientRects", present: (): boolean => typeof Range.prototype.getClientRects === "function" },
  ])("installs $name", ({ present }) => {
    // Arrange / Act
    installJsdomCapabilities();

    // Assert
    expect(present()).toBe(true);
  });

  it("installs a Worker that never beats, so a page's stall heartbeat can start", () => {
    // Arrange
    installJsdomCapabilities();

    // Act
    const stop = workerHeartbeat(250, () => {
      throw new Error("the stub worker beat");
    });
    stop();

    // Assert
    expect(typeof stop).toBe("function");
  });

  it("answers a navigation timing entry, which jsdom never records", () => {
    // Arrange
    installJsdomCapabilities();

    // Act
    const entries = performance.getEntriesByType("navigation");

    // Assert
    expect(entries.map((entry) => entry.entryType)).toEqual(["navigation"]);
  });

  it("answers a pseudo-element's style as running no animation, though its element runs one", () => {
    // Arrange
    installJsdomCapabilities();
    const el = document.createElement("span");
    el.style.animationName = "spin";
    document.body.append(el);

    // Act
    const read = [getComputedStyle(el).animationName, getComputedStyle(el, "::before").animationName];

    // Assert
    expect(read).toEqual(["spin", ""]);
    el.remove();
  });

  it("answers an animation a stylesheet declares, not only an element's own style", () => {
    // Arrange
    installJsdomCapabilities();
    const style = document.createElement("style");
    style.textContent = ".spinner { animation-name: spin }";
    const el = document.createElement("span");
    el.className = "spinner";
    document.head.append(style);
    onTestFinished(() => style.remove());
    document.body.append(el);

    // Act
    const read = getComputedStyle(el).animationName;

    // Assert
    expect(read).toBe("spin");
    el.remove();
  });

  it.each([
    { property: "animationName", initial: "none" },
    { property: "animationDuration", initial: "auto" },
    { property: "animationIterationCount", initial: "1" },
    { property: "animationDirection", initial: "normal" },
    { property: "animationDelay", initial: "0s" },
  ] as const)("answers $property's initial value where an element does not declare it, on a page with no stylesheet", ({ property, initial }) => {
    // Arrange
    installJsdomCapabilities();
    const el = document.createElement("span");
    document.body.append(el);

    // Act
    const read = getComputedStyle(el)[property];

    // Assert
    expect(read).toBe(initial);
    el.remove();
  });

  it("keeps no rule of the page as an initial value read in a document with no stylesheet", () => {
    // Arrange: a property no other test reads, so this is its first read.
    installJsdomCapabilities();
    const sheet = document.createElement("style");
    sheet.textContent = "div { animation-play-state: paused }";
    document.head.append(sheet);
    onTestFinished(() => sheet.remove());
    const el = document.implementation.createHTMLDocument().createElement("span");

    // Act
    const read = getComputedStyle(el).animationPlayState;

    // Assert
    expect(read).toBe("running");
  });

  it("resolves an animation an element declares by a keyword, on a page with no stylesheet", () => {
    // Arrange
    installJsdomCapabilities();
    const parent = document.createElement("div");
    parent.style.animationName = "spin";
    const el = document.createElement("span");
    el.style.animationName = "inherit";
    parent.append(el);
    document.body.append(parent);

    // Act
    const read = getComputedStyle(el).animationName;

    // Assert
    expect(read).toBe("spin");
    parent.remove();
  });

  it("answers every other property as jsdom computes it, by name and by getPropertyValue", () => {
    // Arrange: a div, which only the default sheet draws as a block.
    installJsdomCapabilities();
    const el = document.createElement("div");
    document.body.append(el);

    // Act
    const computed = getComputedStyle(el);
    const read = [computed.display, computed.getPropertyValue("display")];

    // Assert
    expect(read).toEqual(["block", "block"]);
    el.remove();
  });

  it("replaces a computed style a suite left standing with the substitution", () => {
    // Arrange: a suite's own getComputedStyle, as tree-layout.ts installs, left standing.
    installJsdomCapabilities();
    const substitution: unknown = Reflect.get(window, "getComputedStyle");
    const real = substitution as typeof window.getComputedStyle;
    window.getComputedStyle = (element: Element): CSSStyleDeclaration => real(element);
    const el = document.createElement("span");
    el.style.animationName = "spin";
    document.body.append(el);

    // Act
    installJsdomCapabilities();
    const read = getComputedStyle(el, "::before").animationName;

    // Assert: the substitution itself stands again, answering no pseudo style.
    expect([Reflect.get(window, "getComputedStyle") === substitution, read]).toEqual([true, ""]);
    el.remove();
  });

  it("stacks nothing over what files leave standing, however many files run", () => {
    // Arrange: 20000 files each leaving a wrapper over whatever stood, past
    // the depth that overflowed the stack when installs wrapped what stood.
    installJsdomCapabilities();
    const el = document.createElement("span");
    document.body.append(el);
    for (let file = 0; file < 20000; file += 1) {
      const standing: unknown = Reflect.get(window, "getComputedStyle");
      const beneath = standing as typeof window.getComputedStyle;
      window.getComputedStyle = (element: Element, pseudo?: string | null): CSSStyleDeclaration => beneath(element, pseudo);
      installJsdomCapabilities();
    }

    // Act: one read goes through whatever the installs left.
    const read = (): string => getComputedStyle(el).display;

    // Assert: a read of one frame's depth, no matter how many files ran.
    expect(read).not.toThrow();
    el.remove();
  });

  it("wraps the window's computed style once, however often it is installed", () => {
    // Arrange
    installJsdomCapabilities();
    const first: unknown = Reflect.get(window, "getComputedStyle");

    // Act
    installJsdomCapabilities();

    // Assert
    expect(Reflect.get(window, "getComputedStyle")).toBe(first);
  });

  it("answers no rects for a text range, since jsdom lays nothing out", () => {
    // Arrange
    installJsdomCapabilities();
    const range = document.createRange();
    range.selectNodeContents(document.createTextNode("hello"));

    // Act
    const rects = Array.from(range.getClientRects());

    // Assert
    expect(rects).toEqual([]);
  });
});
