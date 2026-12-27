import { describe, expect, it } from "vitest";
import type { PageRecord } from "../retention/serve";
import { FIRST_PHASES, formatIdleSpares, formatPhases, formatTimes, idleSparesOf, phaseTimes, REPEAT_PHASES, switchesOf, type IdleSpare, type SwitchMark } from "./phases";

/** WS's record of OPERATION at AT. */
function record(ws: string, operation: string, at: number): PageRecord {
  return { ws, operation, at, level: "info", ctx: {} };
}

/** A first switch to WS at AT, its page booting, placing and painting 200, 250 and 400 ms later. */
function firstSwitch(ws: string, at: number): { mark: SwitchMark; records: PageRecord[] } {
  return {
    mark: { switch: "first", id: ws, at_ms: at },
    records: [record(ws, "main.boot", at + 200), record(ws, "feed.page-placed", at + 250), record(ws, "feed.page-painted", at + 400)],
  };
}

describe("phaseTimes", () => {
  it("splits a first switch at the edges its own page recorded", () => {
    // Arrange -- the other page's records lie between this one's.
    const a = firstSwitch("sb0", 1_000);
    const b = firstSwitch("sb1", 1_100);
    const records = [...a.records, ...b.records].sort((x, y) => x.at - y.at);

    // Act
    const times = phaseTimes("first", FIRST_PHASES, [a.mark], records);

    // Assert
    expect([...times]).toEqual([
      ["switch to main.boot", [200]],
      ["main.boot to rows placed", [50]],
      ["rows placed to painted", [150]],
      ["whole first switch", [400]],
    ]);
  });

  it("reads each repeated switch from its own instant, not an earlier switch's records", () => {
    // Arrange
    const marks: SwitchMark[] = [1_000, 2_000].map((at_ms) => ({ switch: "repeat", id: "sb0", at_ms }));
    const records = [
      record("sb0", "page.switched-to", 1_002),
      record("sb0", "page.shown-frame", 1_050),
      record("sb0", "page.switched-to", 2_001),
      record("sb0", "page.shown-frame", 2_081),
    ];

    // Act
    const times = phaseTimes("repeat", REPEAT_PHASES, marks, records);

    // Assert
    expect(times.get("whole repeated switch")).toEqual([50, 81]);
    expect(times.get("page told to first frame")).toEqual([48, 80]);
  });

  it("takes an edge the page's clock rounded to just before the switch", () => {
    // Arrange
    const marks: SwitchMark[] = [{ switch: "repeat", id: "sb0", at_ms: 1_000.4 }];
    const records = [record("sb0", "page.switched-to", 1_000), record("sb0", "page.shown-frame", 1_050)];

    // Act
    const times = phaseTimes("repeat", REPEAT_PHASES, marks, records);

    // Assert
    expect(times.get("switch to page told")?.[0]).toBeCloseTo(-0.4);
  });

  it("leaves the other kind of switch out", () => {
    // Arrange
    const { mark, records } = firstSwitch("sb0", 1_000);

    // Act
    const times = phaseTimes("repeat", REPEAT_PHASES, [mark], records);

    // Assert
    expect(times.get("whole repeated switch")).toEqual([]);
  });

  it("refuses a switch whose page never recorded an edge, naming both", () => {
    // Arrange
    const { mark, records } = firstSwitch("sb0", 1_000);
    const measure = (): unknown => phaseTimes("first", FIRST_PHASES, [mark], records.slice(0, 2));

    // Act / Assert
    expect(measure).toThrow("switch bench: sb0 recorded no feed.page-painted after its first switch");
  });
});

describe("formatTimes", () => {
  it.each([
    ["no value", [], "-"],
    ["one value", [41.6], "42 / - / 42 (1)"],
    ["an odd count, out of order", [90, 10, 50], "50 / - / 90 (3)"],
    ["an even count, by the lower middle", [40, 10, 30, 20], "20 / - / 40 (4)"],
    ["no 95th percentile one value short of it", Array.from({ length: 19 }, (_, i) => i + 1), "10 / - / 19 (19)"],
    ["the 95th percentile from the fewest values that hold one", Array.from({ length: 20 }, (_, i) => i + 1), "10 / 19 / 20 (20)"],
    ["the 95th percentile below the largest", Array.from({ length: 40 }, (_, i) => i + 1), "20 / 38 / 40 (40)"],
  ])("states %s", (_, values, said) => {
    // Act / Assert
    expect(formatTimes(values)).toBe(said);
  });
});

describe("formatPhases", () => {
  it("gives every bundle a column and every phase a row, a phase one lacks as a dash", () => {
    // Act
    const table = formatPhases([
      { name: "before", times: new Map([["boot", [200]], ["draw", [300]]]) },
      { name: "after", times: new Map([["boot", [100]]]) },
    ]);

    // Assert
    expect(table.split("\n")).toEqual([
      "| p50 / p95 / max (n), ms | before | after |",
      "| --- | --- | --- |",
      "| boot | 200 / - / 200 (1) | 100 / - / 100 (1) |",
      "| draw | 300 / - / 300 (1) | - |",
    ]);
  });
});

describe("the lines of a bench with a spare", () => {
  const idle: IdleSpare = { spare: "idle", footprint_bytes: 60 * 1024 * 1024, cpu_ms: 5, watched_ms: 10_000 };
  const { mark } = firstSwitch("sb0", 1_000);

  it("are told apart as switches and idle spares", () => {
    // Act / Assert
    expect(switchesOf([idle, mark])).toEqual([mark]);
    expect(idleSparesOf([idle, mark])).toEqual([idle]);
  });

  it("state an idle spare's memory and its processor time a second", () => {
    // Act / Assert
    expect(formatIdleSpares("spare ready", [idle])).toBe("spare ready, idle: 60 MB, 0.5 ms of processor time a second");
  });
});
