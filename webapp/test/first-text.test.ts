// How long a turn's first text took from the shim to this page. See src/first-text.ts.
import { describe, expect, it } from "vitest";

import { ReportedLatencyKind } from "../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import { createFirstTextTiming, firstTextDrawn, installFirstTextTiming } from "../src/first-text.js";
import { captureLogRecords, forwardedRecord } from "./log-capture.js";

type Recorded = [ReportedLatencyKind, number];

/** A timing on a page SEEN or not, whose wall clock reads NOW. */
function timing(seen: boolean, now: number): { recorded: Recorded[]; drawn: ReturnType<typeof createFirstTextTiming> } {
  const recorded: Recorded[] = [];
  const drawn = createFirstTextTiming(
    { seen: () => seen },
    () => now,
    (kind, seconds) => recorded.push([kind, seconds]),
  );
  return { recorded, drawn };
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
    const told: number[] = [];
    const uninstall = installFirstTextTiming((at) => told.push(at));

    // Act
    firstTextDrawn(1);
    uninstall();
    firstTextDrawn(2);

    // Assert
    expect(told).toEqual([1]);
  });
});
