// @vitest-environment jsdom
/**
 * THE PAGE'S OBSERVER OF WHAT THE READER CAN SEE (src/sight-observer.ts), over
 * a native observer that records what it was asked and reports what the test
 * tells it to.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createPresence, type PresenceSource } from "../src/presence.js";
import { pageSightObserver } from "../src/sight-observer.js";

/** What the native observer was asked, in order. */
let asked: string[];
/** The options the native observer was built with. */
let builtWith: IntersectionObserverInit | undefined;
/** Report ENTRIES as the browser does. */
let report: (...entries: IntersectionObserverEntry[]) => void;
let presence: PresenceSource;

/** The native observer, recording every call. */
class RecordingObserver {
  constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
    builtWith = options;
    report = (...entries) => callback(entries, this as unknown as IntersectionObserver);
  }
  observe(target: Element): void {
    asked.push(`observe ${target.id}`);
  }
  unobserve(target: Element): void {
    asked.push(`unobserve ${target.id}`);
  }
  disconnect(): void {
    asked.push("disconnect");
  }
  takeRecords(): IntersectionObserverEntry[] {
    asked.push("takeRecords");
    return [];
  }
}

/** An element known by ID. */
function element(id: string): Element {
  return Object.assign(document.createElement("div"), { id });
}

/** An entry saying TARGET is in view. */
function inView(target: Element): IntersectionObserverEntry {
  return { target, isIntersecting: true } as IntersectionObserverEntry;
}

/** A sight observer over the page's presence, and the ids it reported. */
function watching(options?: IntersectionObserverInit): { observer: IntersectionObserver; heard: string[] } {
  const Observer = pageSightObserver(presence);
  if (Observer === null) throw new Error("the page has an IntersectionObserver");
  const heard: string[] = [];
  const observer = new Observer((entries) => heard.push(...entries.map((entry) => entry.target.id)), options);
  return { observer, heard };
}

beforeEach(() => {
  asked = [];
  builtWith = undefined;
  vi.stubGlobal("IntersectionObserver", RecordingObserver);
  presence = createPresence(document, true);
  presence.setShown(true);
});

afterEach(() => {
  presence.dispose();
  vi.unstubAllGlobals();
});

describe("pageSightObserver", () => {
  it("is absent (null) on a page with no IntersectionObserver", () => {
    // Arrange
    vi.stubGlobal("IntersectionObserver", undefined);
    // Act / Assert
    expect(pageSightObserver(presence)).toBeNull();
  });

  it("hands the browser's observer the options it was built with", () => {
    // Act
    watching({ threshold: 1, rootMargin: "4px" });
    // Assert
    expect(builtWith).toEqual({ threshold: 1, rootMargin: "4px" });
  });

  it("reports what the browser reports on a shown page", () => {
    // Arrange
    const w = watching();
    const a = element("a");
    w.observer.observe(a);
    // Act
    report(inView(a));
    // Assert
    expect(w.heard).toEqual(["a"]);
  });

  it("reports nothing while the page is not shown", () => {
    // Arrange
    const w = watching();
    const a = element("a");
    w.observer.observe(a);
    presence.setShown(false);
    // Act
    report(inView(a));
    // Assert
    expect(w.heard).toEqual([]);
  });

  it("asks the browser nothing when the page is hidden", () => {
    // Arrange
    const w = watching();
    w.observer.observe(element("a"));
    asked = [];
    // Act
    presence.setShown(false);
    // Assert
    expect(asked).toEqual([]);
  });

  it("drops what was gathered and looks at every element afresh when the page is shown", () => {
    // Arrange
    const w = watching();
    w.observer.observe(element("a"));
    w.observer.observe(element("b"));
    presence.setShown(false);
    asked = [];
    // Act
    presence.setShown(true);
    // Assert
    expect(asked).toEqual(["takeRecords", "disconnect", "observe a", "observe b"]);
  });

  it("looks at an element first watched while the page was hidden", () => {
    // Arrange
    presence.setShown(false);
    const w = watching();
    w.observer.observe(element("a"));
    asked = [];
    // Act
    presence.setShown(true);
    // Assert
    expect(asked).toEqual(["takeRecords", "disconnect", "observe a"]);
  });

  it("does not look afresh at a change that is no show", () => {
    // Arrange
    const w = watching();
    w.observer.observe(element("a"));
    asked = [];
    // Act: the document's visibility is told of, the page still shown.
    document.dispatchEvent(new Event("visibilitychange"));
    // Assert
    expect(asked).toEqual([]);
  });

  it("does not look again at an element it was told to stop watching", () => {
    // Arrange
    const w = watching();
    const a = element("a");
    w.observer.observe(a);
    w.observer.observe(element("b"));
    w.observer.unobserve(a);
    presence.setShown(false);
    asked = [];
    // Act
    presence.setShown(true);
    // Assert
    expect(asked).toEqual(["takeRecords", "disconnect", "observe b"]);
  });

  it.each([
    { name: "its last element is no longer watched", stop: (o: IntersectionObserver, a: Element) => o.unobserve(a) },
    { name: "it is disconnected", stop: (o: IntersectionObserver) => o.disconnect() },
  ])("stops following the page's presence once $name", ({ stop }) => {
    // Arrange: a presence that counts who follows it.
    let followers = 0;
    const counted = {
      shown: () => presence.shown(),
      onChange: () => {
        followers++;
        return () => followers--;
      },
    };
    const Observer = pageSightObserver(counted);
    if (Observer === null) throw new Error("the page has an IntersectionObserver");
    const observer = new Observer(() => undefined);
    const a = element("a");
    observer.observe(a);
    const before = followers;
    // Act
    stop(observer, a);
    // Assert
    expect([before, followers]).toEqual([1, 0]);
  });

  it("follows the page's presence again when it watches again after a disconnect", () => {
    // Arrange
    const w = watching();
    w.observer.observe(element("a"));
    w.observer.disconnect();
    w.observer.observe(element("b"));
    presence.setShown(false);
    asked = [];
    // Act
    presence.setShown(true);
    // Assert
    expect(asked).toEqual(["takeRecords", "disconnect", "observe b"]);
  });
});
