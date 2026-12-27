// @vitest-environment jsdom
// A page the webhost is not showing runs no animations, and a page it shows
// again has every animation where it would have been. See
// src/host/unshown-animations.ts; the engine's side of it is
// test/webkit/unshown-animations.webkit.test.ts.
import { afterEach, describe, expect, it } from "vitest";

import {
  PAGE_SKIPPED_ATTRIBUTE,
  PAGE_UNSHOWN_ATTRIBUTE,
  SKIP_AFTER_MS,
  animatedElements,
  insertedElements,
  liveUnshownAnimationsEnv,
  pauseAnimationsWhileUnshown,
  type AnimatedElement,
  type UnshownAnimationsEnv,
} from "../../src/host/unshown-animations.js";
import { PSEUDO_DELAY } from "../../src/animation-delays.js";
import { createPresence, type PresenceSource } from "../../src/presence.js";
import { createKeptLayers, type KeptLayersSource } from "../../src/host/kept-layers.js";
import { frameQueue } from "../frame-queue.js";
import { captureLogRecords, forwardedRecord } from "../log-capture.js";

/** One animated element, recording each move and whether the pause stood then. */
class FakeAnimated implements AnimatedElement {
  readonly element = document.createElement("div");
  readonly moves: { by: number; underPause: boolean; flushedBefore: boolean }[] = [];

  constructor(private readonly page: { flushes: number }) {}

  advance(byMs: number): void {
    this.moves.push({
      by: byMs,
      underPause: document.documentElement.hasAttribute(PAGE_UNSHOWN_ATTRIBUTE),
      flushedBefore: this.page.flushes > 0,
    });
  }
}

/** A page whose clock, animated elements and insertions the test drives. */
interface Page {
  presence: PresenceSource;
  /** Whether the page keeps its layers while hidden: it does, until a test says otherwise. */
  layers: KeptLayersSource;
  /** How many follow whether the page keeps its layers. */
  layerFollowers(): number;
  clock: { ms: number };
  animated: FakeAnimated[];
  flushes: number;
  /** Render COUNT frames at the clock's time, running what each was asked to run. */
  render(count: number): void;
  /** Let the time a page stays hidden before it is skipped pass. */
  stayHidden(): void;
  /** How long each wait asked for and not cancelled is, in ms. */
  waits(): number[];
  /** A fresh animated element, not yet in the page. */
  make(): FakeAnimated;
  /** Report ELEMENTS inserted, as the observer would. */
  insert(...elements: FakeAnimated[]): void;
  /** Whether the page watches insertions now. */
  watching(): boolean;
  stop: () => void;
}

let page: Page | null = null;

afterEach(() => {
  page?.stop();
  page?.presence.dispose();
  page = null;
});

/** Start the pause over a page shown or not, with COUNT animated elements in it. */
function start(shown: boolean, count = 0): Page {
  const presence = createPresence(document, true);
  if (shown) presence.setShown(true);
  const layers = createKeptLayers();
  layers.set(true);
  let observer: ((inserted: Iterable<Element>) => void) | null = null;
  let layerFollowers = 0;
  const queue = frameQueue();
  const waiting = new Set<{ fn: () => void; ms: number }>();
  const p: Page = {
    stayHidden: () => {
      for (const wait of [...waiting]) {
        waiting.delete(wait);
        wait.fn();
      }
    },
    waits: () => [...waiting].map((wait) => wait.ms),
    render: (times) => {
      for (let i = 0; i < times; i++) queue.run();
    },
    presence,
    layers,
    layerFollowers: () => layerFollowers,
    clock: { ms: 1000 },
    animated: [],
    flushes: 0,
    make: () => new FakeAnimated(p),
    insert: (...elements) => {
      p.animated.push(...elements);
      observer?.(elements.map((e) => e.element));
    },
    watching: () => observer !== null,
    stop: () => {},
  };
  for (let i = 0; i < count; i++) p.animated.push(p.make());
  const env: UnshownAnimationsEnv = {
    doc: document,
    presence,
    layers: {
      kept: () => layers.kept(),
      onChange: (listener) => {
        layerFollowers++;
        const stop = layers.onChange(listener);
        return () => {
          layerFollowers--;
          stop();
        };
      },
    },
    now: () => p.clock.ms,
    frameTime: () => p.clock.ms,
    animated: () => [...p.animated],
    flush: () => {
      p.flushes += 1;
    },
    frame: queue.frame,
    after: (fn, ms) => {
      const wait = { fn, ms };
      waiting.add(wait);
      return () => waiting.delete(wait);
    },
    observe: (fn) => {
      observer = fn;
      return () => {
        observer = null;
      };
    },
  };
  p.stop = pauseAnimationsWhileUnshown(env);
  page = p;
  return p;
}

/** Hide P, and render the frame its pause lands at. */
function hide(p: Page): void {
  p.presence.setShown(false);
  p.render(1);
}

/** Show P, and render the frame its resume lands at. */
function show(p: Page): void {
  p.presence.setShown(true);
  p.render(1);
}

const paused = (): boolean => document.documentElement.hasAttribute(PAGE_UNSHOWN_ATTRIBUTE);

describe("pausing a page the webhost does not show", () => {
  it("pauses a page that boots not shown", () => {
    // Arrange / Act
    start(false);

    // Assert
    expect(paused()).toBe(true);
  });

  it("leaves a page that boots shown running", () => {
    // Arrange / Act
    start(true);

    // Assert
    expect(paused()).toBe(false);
  });

  it("pauses when the webhost hides the page", () => {
    // Arrange
    const p = start(true);

    // Act
    p.presence.setShown(false);

    // Assert
    expect(paused()).toBe(true);
  });

  it("lifts the pause when the webhost shows the page", () => {
    // Arrange
    const p = start(false);

    // Act
    p.presence.setShown(true);

    // Assert
    expect(paused()).toBe(false);
  });

  it("ignores a change that leaves the page shown", () => {
    // Arrange
    const p = start(true, 1);

    // Act
    document.dispatchEvent(new Event("visibilitychange"));

    // Assert
    expect([paused(), p.animated[0].moves]).toEqual([false, []]);
  });
});

const skipped = (): boolean => document.documentElement.hasAttribute(PAGE_SKIPPED_ATTRIBUTE);

describe("skipping a page the webhost does not show", () => {
  it("waits for nothing before a frame has rendered under the pause", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);

    // Act
    p.render(1);

    // Assert
    expect(p.waits()).toEqual([]);
  });

  it("keeps the body rendered when a page has just been left, so a switch back paints at once", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);

    // Act
    p.render(2);

    // Assert
    expect([skipped(), p.waits()]).toEqual([false, [SKIP_AFTER_MS]]);
  });

  it("skips at once the body of a page that keeps no layers", () => {
    // Arrange
    const p = start(true);
    p.layers.set(false);
    p.presence.setShown(false);

    // Act
    p.render(2);

    // Assert
    expect([skipped(), p.waits()]).toEqual([true, []]);
  });

  it("skips the body no sooner than a frame has rendered under the pause, though it keeps no layers", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.render(1);

    // Act
    p.layers.set(false);
    const before = skipped();
    p.render(1);

    // Assert: the frame that lands the pause skips it, with nothing waited for.
    expect([before, skipped(), p.waits()]).toEqual([false, true, []]);
  });

  it("skips the body, and waits for nothing more, the moment the page may keep its layers no longer", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.render(2);

    // Act
    p.layers.set(false);

    // Assert
    expect([skipped(), p.waits()]).toEqual([true, []]);
  });

  it("leaves a shown page's body rendered, whatever is said of its layers", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.render(2);
    p.presence.setShown(true);

    // Act
    p.layers.set(false);

    // Assert
    expect(skipped()).toBe(false);
  });

  it("follows its layers no longer once stopped", () => {
    // Arrange
    const p = start(true);
    const before = p.layerFollowers();

    // Act
    p.stop();

    // Assert
    expect([before, p.layerFollowers()]).toEqual([1, 0]);
  });

  it("skips the body's rendering once the page has stayed hidden", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.render(2);

    // Act
    p.stayHidden();

    // Assert
    expect(skipped()).toBe(true);
  });

  it("renders the body again when the webhost shows the page", () => {
    // Arrange
    const p = start(false);
    p.render(2);
    p.stayHidden();

    // Act
    p.presence.setShown(true);

    // Assert
    expect(skipped()).toBe(false);
  });

  it("waits for nothing on a page shown before its frame rendered", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.presence.setShown(true);

    // Act
    p.render(2);

    // Assert
    expect(p.waits()).toEqual([]);
  });

  it("drops the skip of a page shown while it waits", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.render(2);

    // Act
    p.presence.setShown(true);

    // Assert
    expect(p.waits()).toEqual([]);
  });

  it("waits for its own frame when hidden again before an earlier hide's arrived", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    p.render(1);
    p.presence.setShown(true);
    p.presence.setShown(false);

    // Act
    p.render(1);

    // Assert
    expect(p.waits()).toEqual([]);
  });

  it("renders the body again when stopped", () => {
    // Arrange
    const p = start(false);
    p.render(2);
    p.stayHidden();

    // Act
    p.stop();

    // Assert
    expect(skipped()).toBe(false);
  });
});

describe("resuming a page the webhost shows again", () => {
  it("moves an element animated at the hide on by how long the page was hidden", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 700;

    // Act
    show(p);

    // Assert
    expect(p.animated[0].moves.map((m) => m.by)).toEqual([700]);
  });

  it("dates the freeze from the frame the pause landed at, however late", () => {
    // Arrange
    const p = start(true, 1);
    p.presence.setShown(false);
    p.clock.ms += 120;
    p.render(1);
    p.clock.ms += 700;

    // Act
    show(p);

    // Assert
    expect(p.animated[0].moves.map((m) => m.by)).toEqual([700]);
  });

  it("dates the freeze to the frame the resume lands at, however late", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 700;
    p.presence.setShown(true);
    p.clock.ms += 120;

    // Act
    p.render(1);

    // Assert
    expect(p.animated[0].moves.map((m) => m.by)).toEqual([820]);
  });

  it("counts a freeze whose pause landed at the very time of the show", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.presence.setShown(true);
    p.clock.ms += 120;

    // Act
    p.render(1);

    // Assert
    expect(p.animated[0].moves.map((m) => m.by)).toEqual([120]);
  });

  it("moves nothing on a page hidden and shown again before a frame rendered", () => {
    // Arrange
    const p = start(true, 1);
    p.presence.setShown(false);
    p.clock.ms += 60;

    // Act
    show(p);

    // Assert
    expect(p.animated[0].moves).toEqual([]);
  });

  it("moves an element inserted while hidden though no frame rendered under the pause", () => {
    // Arrange
    const p = start(true);
    p.presence.setShown(false);
    const made = p.make();
    p.insert(made);
    p.clock.ms += 900;

    // Act
    show(p);

    // Assert
    expect(made.moves.map((m) => m.by)).toEqual([900]);
  });

  it("keeps the first freeze of a page hidden again before its resume landed", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 300;
    p.presence.setShown(true);
    hide(p);
    p.clock.ms += 400;

    // Act
    show(p);

    // Assert
    expect(p.animated[0].moves.map((m) => m.by)).toEqual([700]);
  });

  it("moves nothing before the frame the resume lands at", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 700;

    // Act
    p.presence.setShown(true);

    // Assert
    expect(p.animated[0].moves).toEqual([]);
  });

  it("leaves an element inserted again between the show and its frame where it starts", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 700;
    p.presence.setShown(true);
    p.insert(p.animated[0]);

    // Act
    p.render(1);

    // Assert
    expect(p.animated[0].moves).toEqual([]);
  });

  it("moves an element inserted while hidden on by how long since it was inserted", () => {
    // Arrange
    const p = start(false);
    p.render(1);
    p.clock.ms += 300;
    const made = p.make();
    p.insert(made);
    p.clock.ms += 500;

    // Act
    show(p);

    // Assert
    expect(made.moves.map((m) => m.by)).toEqual([500]);
  });

  it("moves an element inserted while hidden on to the frame the resume lands at, however late", () => {
    // Arrange
    const p = start(false);
    p.render(1);
    const made = p.make();
    p.insert(made);
    p.clock.ms += 500;
    p.presence.setShown(true);
    p.clock.ms += 120;

    // Act
    p.render(1);

    // Assert
    expect(made.moves.map((m) => m.by)).toEqual([620]);
  });

  it("dates an element inserted again by its latest insertion", () => {
    // Arrange
    const p = start(false);
    const made = p.make();
    p.insert(made);
    p.clock.ms += 200;
    p.insert(made);
    p.animated.pop();
    p.clock.ms += 100;

    // Act
    show(p);

    // Assert
    expect(made.moves.map((m) => m.by)).toEqual([100]);
  });

  it("moves every element after the pause is lifted and flushed, so a one-shot past its end stays ended", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 100;

    // Act
    show(p);

    // Assert
    expect(p.animated[0].moves.map((m) => [m.underPause, m.flushedBefore])).toEqual([[false, true]]);
  });

  it("dates an element inserted during an earlier hide from the later hide", () => {
    // Arrange
    const p = start(false);
    const made = p.make();
    p.insert(made);
    p.clock.ms += 100;
    show(p);
    p.clock.ms += 50;
    hide(p);
    p.clock.ms += 400;

    // Act
    show(p);

    // Assert
    expect(made.moves.map((m) => m.by)).toEqual([100, 400]);
  });

  it("stops watching insertions once the resume has landed", () => {
    // Arrange
    const p = start(false);

    // Act
    show(p);

    // Assert
    expect(p.watching()).toBe(false);
  });
});

describe("what the pause and the resume record", () => {
  it("records the resume at info with how many elements, how long hidden and how long it took", async () => {
    // Arrange
    const capture = captureLogRecords();
    const p = start(true, 2);
    hide(p);
    p.clock.ms += 1234;

    // Act
    show(p);

    // Assert
    const record = await forwardedRecord(capture, "page.animations-resumed");
    expect({
      level: record.level.case,
      animated: record.context?.["animated_elements"],
      hiddenMs: record.context?.["hidden_ms"],
      took: typeof record.context?.["took_ms"],
    }).toEqual({ level: "info", animated: 2, hiddenMs: 1234, took: "number" });
  });

  it.each([
    ["a page skipped while hidden", true],
    ["a page shown before it was skipped", false],
  ])("records whether the show found the body skipped: %s", async (_label, stayed) => {
    // Arrange
    const capture = captureLogRecords();
    const p = start(false);
    p.render(2);
    if (stayed) p.stayHidden();

    // Act
    show(p);

    // Assert
    const record = await forwardedRecord(capture, "page.animations-resumed");
    expect(record.context?.["skipped"]).toBe(stayed);
  });

  it("records the skip at debug", async () => {
    // Arrange
    const capture = captureLogRecords("debug");
    const p = start(false);
    p.render(2);

    // Act
    p.stayHidden();

    // Assert
    const record = await forwardedRecord(capture, "page.rendering-skipped");
    expect(record.level.case).toBe("debug");
  });

  it("records the pause at debug", async () => {
    // Arrange
    const capture = captureLogRecords("debug");
    const p = start(true);

    // Act
    p.presence.setShown(false);

    // Assert
    const record = await forwardedRecord(capture, "page.animations-paused");
    expect(record.level.case).toBe("debug");
  });
});

describe("stopping", () => {
  it("lifts the pause and stops following the webhost", () => {
    // Arrange
    const p = start(false);

    // Act
    p.stop();
    p.presence.setShown(true);
    p.presence.setShown(false);

    // Assert
    expect(paused()).toBe(false);
  });

  it("moves nothing at the frame of a show it was stopped before", () => {
    // Arrange
    const p = start(true, 1);
    hide(p);
    p.clock.ms += 100;
    p.presence.setShown(true);
    p.stop();

    // Act
    p.render(1);

    // Assert
    expect([p.animated[0].moves, p.watching()]).toEqual([[], false]);
  });
});

describe("the live page's frame time", () => {
  /** The live environment over a page whose timeline reads TIME. */
  const envAt = (time: number | null) => {
    const doc = document.implementation.createHTMLDocument();
    Object.defineProperty(doc, "defaultView", { value: window });
    Object.defineProperty(doc, "timeline", { value: { currentTime: time } });
    const presence = createPresence(document, false);
    presence.dispose();
    return liveUnshownAnimationsEnv(doc, presence, createKeptLayers());
  };

  it("is the document timeline's", () => {
    expect(envAt(812.5).frameTime()).toBe(812.5);
  });

  it("refuses a frame whose timeline has no time", () => {
    expect(() => envAt(null).frameTime()).toThrow("no timeline time (null)");
  });
});

describe("reading the page's elements", () => {
  afterEach(() => {
    document.body.replaceChildren();
  });

  it("names every element a batch inserted, with everything under it", () => {
    // Arrange
    const outer = document.createElement("div");
    const inner = document.createElement("span");
    outer.append(inner);
    const records = [{ addedNodes: [outer, document.createTextNode("x")] }] as unknown as MutationRecord[];

    // Act
    const found = insertedElements(records);

    // Assert
    expect(found).toEqual([outer, inner]);
  });

  it("finds an element whose style runs an animation, and passes over one that runs none", () => {
    // Arrange
    const running = document.createElement("div");
    running.style.animationName = "spin";
    running.style.animationDelay = "0s";
    const still = document.createElement("div");
    document.body.append(running, still);

    // Act
    const found = animatedElements(document, window).map((a) => a.element);

    // Assert
    expect([found.includes(running), found.includes(still)]).toEqual([true, false]);
  });

  it("moves each of an element's animations' delays, repeating a shorter delay list as CSS does", () => {
    // Arrange
    const el = document.createElement("div");
    el.style.animationName = "a, b";
    el.style.animationDelay = "-200ms";
    document.body.append(el);
    const animated = animatedElements(document, window).find((a) => a.element === el)!;

    // Act
    animated.advance(300);

    // Assert
    expect(el.style.animationDelay).toBe("-500ms, -500ms");
  });

  it("moves a pseudo-element's delays through its element", () => {
    // Arrange: a view whose ::after runs a loop, as WebKit computes one.
    const el = document.createElement("div");
    document.body.append(el);
    const loop = { animationName: "shimmer", animationDuration: "1s", animationIterationCount: "infinite", animationDirection: "normal", animationDelay: "-100ms" };
    const view = new Proxy(window, {
      get: (target, key) =>
        key === "getComputedStyle"
          ? (element: Element, pseudo?: string | null) =>
              element === el && pseudo === "::after" ? (loop as unknown as CSSStyleDeclaration) : target.getComputedStyle(element, pseudo)
          : (Reflect.get(target, key) as unknown),
    });
    const animated = animatedElements(document, view).find((a) => a.element === el)!;

    // Act
    animated.advance(400);

    // Assert
    expect(el.style.getPropertyValue(PSEUDO_DELAY["::after"].property)).toBe("-500ms");
  });
});
