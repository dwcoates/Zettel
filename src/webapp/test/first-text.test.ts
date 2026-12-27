// How long a turn's first text took from the shim to this page. See src/first-text.ts.
import { describe, expect, it } from "vitest";

import { ReportedLatencyKind } from "../../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import { createFirstTextTiming, firstTextDrawn, installFirstTextTiming } from "../src/first-text.js";
import { createListeners } from "../src/listeners.js";
import type { PresenceCause } from "../src/presence.js";
import { captureLogRecords, forwardedRecord } from "./log-capture.js";

type Recorded = [ReportedLatencyKind, number];

/** A timing on a page SEEN or not, whose wall clock reads what `at` last set, NOW at first. */
function timing(seen: boolean, now: number): {
  recorded: Recorded[];
  drawn: (receivedAtMs: number) => void;
  dispose: () => void;
  shown: (seen: boolean, atMs: number) => void;
  at: (atMs: number) => void;
} {
  const recorded: Recorded[] = [];
  const listeners = createListeners<[boolean, PresenceCause]>();
  let clock = now;
  const { drawn, dispose } = createFirstTextTiming(
    { seen: () => seen, onChange: (listener) => listeners.add(listener) },
    () => clock,
    (kind, seconds) => recorded.push([kind, seconds]),
  );
  return {
    recorded,
    drawn,
    dispose,
    shown(nowSeen, atMs) {
      clock = atMs;
      listeners.notify(nowSeen, "host");
    },
    at(atMs) {
      clock = atMs;
    },
  };
}

describe("createFirstTextTiming", () => {
  it.each<[string, boolean, number, Recorded[]]>([
    ["measures from the shim's receipt to the draw on a page being seen", true, 1_040, [[ReportedLatencyKind.FIRST_TEXT_DRAWN, 0.04]]],
    ["measures nothing on a page nobody sees", false, 1_040, []],
    ["measures nothing when the wall clock stepped back meanwhile", true, 900, []],
  ])("%s", (_name, seen, now, want) => {
    // Arrange
    const { recorded, drawn } = timing(seen, now);

    // Act
    drawn(1_000);

    // Assert
    expect(recorded).toEqual(want);
  });

  it("measures nothing for a text that came while the page was hidden and is drawn once it shows", () => {
    // Arrange: received at 1000, hidden from 900 to 1500.
    const page = timing(true, 800);
    page.shown(false, 900);
    page.shown(true, 1_500);

    // Act
    page.drawn(1_000);

    // Assert
    expect(page.recorded).toEqual([]);
  });

  it("measures a text received after the page showed, a repeated show included", () => {
    // Arrange: a second "seen" says nothing new and moves no start.
    const page = timing(false, 800);
    page.shown(true, 900);
    page.shown(true, 1_020);
    page.at(1_040);

    // Act
    page.drawn(1_000);

    // Assert
    expect(page.recorded).toEqual([[ReportedLatencyKind.FIRST_TEXT_DRAWN, 0.04]]);
  });

  it("follows the page's presence no more once disposed", () => {
    // Arrange
    const page = timing(true, 1_040);
    page.dispose();
    page.shown(false, 1_040);

    // Act
    page.drawn(1_000);

    // Assert
    expect(page.recorded).toHaveLength(1);
  });

  it.each([
    ["a timed text", true, "latency.first-text"],
    ["a text drawn unseen", false, "latency.first-text-unseen"],
  ])("records %s", async (_name, seen, operation) => {
    // Arrange
    const capture = captureLogRecords("debug");
    const { drawn } = timing(seen, 1_040);

    // Act
    drawn(1_000);

    // Assert
    const record = await forwardedRecord(capture, operation);
    expect(record.level.case).toBe("debug");
  });
});

describe("firstTextDrawn", () => {
  it("reaches the installed timing, and nothing once it is uninstalled", () => {
    // Arrange
    const told: (number | "disposed")[] = [];
    const uninstall = installFirstTextTiming({ drawn: (at) => told.push(at), dispose: () => told.push("disposed") });

    // Act
    firstTextDrawn(1);
    uninstall();
    firstTextDrawn(2);

    // Assert
    expect(told).toEqual([1, "disposed"]);
  });
});
