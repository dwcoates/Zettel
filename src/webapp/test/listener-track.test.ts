// @vitest-environment jsdom
/** test/listener-track.ts: it answers exactly the page-wide listeners left standing. */
import { describe, expect, it, onTestFinished } from "vitest";
import { trackPageListeners } from "./listener-track.js";

const listener = (): void => undefined;

describe("trackPageListeners", () => {
  it.each([
    { name: "window", target: (): EventTarget => window },
    { name: "document", target: (): EventTarget => document },
  ])("answers a listener left on the $name", ({ name, target }) => {
    // Arrange
    const track = trackPageListeners();
    onTestFinished(() => target().removeEventListener("blur", listener));

    // Act
    target().addEventListener("blur", listener);

    // Assert
    expect(track.stop()).toEqual([`${name} blur:0`]);
  });

  it("answers none that was removed again", () => {
    // Arrange
    const track = trackPageListeners();

    // Act
    document.addEventListener("click", listener);
    document.removeEventListener("click", listener);

    // Assert
    expect(track.stop()).toEqual([]);
  });

  it("answers a capturing listener removed without its capture flag", () => {
    // Arrange
    const track = trackPageListeners();
    onTestFinished(() => document.removeEventListener("click", listener, { capture: true }));

    // Act
    document.addEventListener("click", listener, { capture: true });
    document.removeEventListener("click", listener);

    // Assert
    expect(track.stop()).toEqual(["document click:0 capture"]);
  });

  it("records nothing once stopped", () => {
    // Arrange
    const real: unknown = Reflect.get(document, "addEventListener");
    const track = trackPageListeners();

    // Act
    track.stop();

    // Assert
    expect(Reflect.get(document, "addEventListener")).toBe(real);
  });
});
