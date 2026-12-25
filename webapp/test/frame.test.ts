// The one way a page module waits for the next animation frame. See
// src/frame.ts.
import { afterEach, describe, expect, it, vi } from "vitest";

import { oncePerFrame, pageFrame, viewFrame } from "../src/frame.js";
import { frameQueue } from "./frame-queue.js";
import { notedWork } from "./noted-work.js";

/** Stub the page's frame scheduler; answers the callbacks it was handed. */
function stubFrames(): FrameRequestCallback[] {
  const queued: FrameRequestCallback[] = [];
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
    queued.push(callback);
    return queued.length;
  });
  return queued;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("pageFrame", () => {
  it("runs nothing before the frame", () => {
    // Arrange
    stubFrames();
    let ran = false;

    // Act
    pageFrame("a test's")(() => {
      ran = true;
    });

    // Assert
    expect(ran).toBe(false);
  });

  it("runs the callback at the next frame", () => {
    // Arrange
    const queued = stubFrames();
    let ran = 0;
    pageFrame("a test's")(() => {
      ran += 1;
    });

    // Act
    queued[0](16);

    // Assert
    expect(ran).toBe(1);
  });

  it("hands the callback nothing, not the frame's timestamp", () => {
    // Arrange
    const queued = stubFrames();
    let handed: unknown[] = [];
    pageFrame("a test's")((...args: unknown[]) => {
      handed = args;
    });

    // Act
    queued[0](16);

    // Assert
    expect(handed).toEqual([]);
  });

  it("notes the callback under the frame's name", () => {
    // Arrange
    const queued = stubFrames();
    pageFrame("a test's")(() => undefined);

    // Act
    const noted = notedWork(() => queued[0](16));

    // Assert
    expect(noted).toEqual(["frame:a test's"]);
  });
});

describe("viewFrame", () => {
  it("answers nothing for a view that has no frames", () => {
    expect(viewFrame({}, "a test's")).toBeUndefined();
  });

  it("runs the callback at the view's own frame, handed nothing and noted under its name", () => {
    // Arrange
    const queued: FrameRequestCallback[] = [];
    const fn = vi.fn();
    viewFrame({ requestAnimationFrame: (callback) => queued.push(callback) }, "a test's")?.(fn);

    // Act
    const noted = notedWork(() => queued[0](16));

    // Assert
    expect(fn.mock.calls).toEqual([[]]);
    expect(noted).toEqual(["frame:a test's"]);
  });
});

describe("oncePerFrame", () => {
  it("runs nothing before the frame", () => {
    // Arrange
    const frames = frameQueue();
    const fn = vi.fn();
    const ask = oncePerFrame(frames.frame, fn);
    // Act
    ask();
    // Assert
    expect(fn).not.toHaveBeenCalled();
  });

  it("runs once at the next frame however many times it was asked", () => {
    // Arrange
    const frames = frameQueue();
    const fn = vi.fn();
    const ask = oncePerFrame(frames.frame, fn);
    // Act
    ask();
    ask();
    ask();
    frames.run();
    // Assert
    expect([frames.asked(), fn.mock.calls.length]).toEqual([1, 1]);
  });

  it("runs again at a later frame when asked after the last one ran", () => {
    // Arrange
    const frames = frameQueue();
    const fn = vi.fn();
    const ask = oncePerFrame(frames.frame, fn);
    ask();
    frames.run();
    // Act
    ask();
    frames.run();
    // Assert
    expect(fn.mock.calls.length).toBe(2);
  });

  it("puts an ask made while it runs on the next frame", () => {
    // Arrange
    const frames = frameQueue();
    let runs = 0;
    const ask = oncePerFrame(frames.frame, () => {
      runs += 1;
      if (runs === 1) ask();
    });
    ask();
    // Act
    frames.run();
    const afterFirst = runs;
    frames.run();
    // Assert
    expect([afterFirst, runs]).toEqual([1, 2]);
  });
});
