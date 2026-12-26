// @vitest-environment jsdom
// When the page the app's startup lands on was painted. See
// src/host/first-paint.ts.
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { PAINT_BOUND_MS, reportFirstPaint } from "../../src/host/first-paint.js";
import { createPresence, type PresenceSource } from "../../src/presence.js";
import { FakeLatencyEnv } from "../fake-latency-env.js";
import { captureLogRecords, type LogCapture } from "../log-capture.js";

let presence: PresenceSource;
let env: FakeLatencyEnv;
let painted: number[];
let capture: LogCapture;

beforeEach(() => {
  capture = captureLogRecords("debug");
  presence = createPresence(document, true);
  env = new FakeLatencyEnv();
  painted = [];
});

afterEach(() => {
  presence.dispose();
});

/** Two animation frames, the second starting at AT. */
function twoFrames(at: number): void {
  env.runFrames();
  env.wall = at;
  env.runFrames();
}

async function operations(): Promise<string[]> {
  capture.logger.flush();
  await Promise.resolve();
  return capture.sent.map((record) => record.operation);
}

describe("reportFirstPaint", () => {
  it("answers the instant of the frame after the one that shows the page", async () => {
    // Arrange
    presence.setShown(true);

    // Act
    reportFirstPaint(presence, env, (atMs) => painted.push(atMs));
    twoFrames(1_700_000_000_123);

    // Assert
    expect(painted).toEqual([1_700_000_000_123]);
    expect(await operations()).not.toContain("page.first-paint-unseen");
  });

  it.each([
    { name: "as late as the bound", waitedMs: PAINT_BOUND_MS, answers: [5] },
    { name: "later than the bound", waitedMs: PAINT_BOUND_MS + 1, answers: [] },
  ])("times a paint whose frames came $name", async ({ waitedMs, answers }) => {
    // Arrange
    presence.setShown(true);
    env.mono = 1_000;

    // Act
    reportFirstPaint(presence, env, (atMs) => painted.push(atMs));
    env.mono += waitedMs;
    twoFrames(5);

    // Assert
    expect(painted).toEqual(answers);
    const said = await operations();
    expect(said.filter((operation) => operation === "page.first-paint-held-back")).toHaveLength(1 - answers.length);
  });

  it("answers nothing before that frame", () => {
    // Arrange
    presence.setShown(true);

    // Act
    reportFirstPaint(presence, env, (atMs) => painted.push(atMs));
    env.runFrames();

    // Assert
    expect(painted).toEqual([]);
  });

  it("answers nothing, and says so, for a page not on screen", async () => {
    // Act
    reportFirstPaint(presence, env, (atMs) => painted.push(atMs));
    presence.setShown(true);
    twoFrames(1);

    // Assert
    expect(painted).toEqual([]);
    expect(await operations()).toContain("page.first-paint-unseen");
  });

  it("answers nothing, and says so, for a page left before its paint, though shown again", async () => {
    // Arrange
    presence.setShown(true);

    // Act
    reportFirstPaint(presence, env, (atMs) => painted.push(atMs));
    presence.setShown(false);
    presence.setShown(true);
    twoFrames(1);

    // Assert
    expect(painted).toEqual([]);
    expect(await operations()).toContain("page.first-paint-unseen");
  });
});
