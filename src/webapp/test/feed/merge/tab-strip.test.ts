// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import {
  FeedMergeTabLabelSchema,
  FeedMergeTabSchema,
  FeedMergeTabSettledSchema,
  FeedRowSchema,
  type FeedRow,
} from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import { createTicker } from "../../../src/clock.js";
import { MalformedView } from "../../../src/rpc/malformed.js";
import {
  AGENTIC_KINDS,
  NARRATED_KINDS,
  PARENT_KINDS,
  RESOLVED_KINDS,
  drawFeedMergeTab,
  drawFeedMergeTabLabel,
  drawTabDuration,
  readMergeTab,
  roundSuffix,
} from "../../../src/feed/merge/tab-strip.js";
import { oneofArms } from "../../arms.js";
import { TAB_STARTED_AT_MS, id, tabRow } from "./fixtures.js";
import { orderFor } from "../../feed-order.js";
import { cascadedValue, installStylesheet } from "../../stylesheet.js";

/** Each row read as the tab it is. */
function tabsOf(rows: readonly FeedRow[]) {
  return rows.map((row) => {
    if (row.row.case !== "mergeTab") throw new Error("the fixture is not a tab row");
    return readMergeTab(row, row.row.value);
  }) as [ReturnType<typeof readMergeTab>, ...ReturnType<typeof readMergeTab>[]];
}

/** The shared clock the badges tick on, stepped by each test's fake timers. */
let TICKER = createTicker(1000);

beforeEach(() => {
  vi.useFakeTimers();
  TICKER = createTicker(1000);
  // Four seconds after every fixture tab's work began.
  vi.setSystemTime(Number(TAB_STARTED_AT_MS) + 4_000);
});
afterEach(() => {
  vi.useRealTimers();
});

describe("readMergeTab: the arms are read from the contract", () => {
  it("holds to the schema: every kind is resolved, agentic, a parent, or narrated", () => {
    expect([...RESOLVED_KINDS, ...AGENTIC_KINDS, ...PARENT_KINDS, ...NARRATED_KINDS].sort()).toEqual(
      [...oneofArms(FeedMergeTabSchema, "kind")].sort(),
    );
  });

  it.each(FeedMergeTabSchema.oneofs.find((o) => o.name === "kind")?.fields.map((f) => [f.localName, f]) ?? [])(
    "holds to the schema: the %s tab is live, on hold or settled, since nothing parks, a tab an asking agent works in can wait on the user, and a commit can be pending",
    (kind, field) => {
      const message = field.fieldKind === "message" ? field.message : undefined;
      const waits = [
        "rebasing",
        "resolvingConflicts",
        "conflictResolution",
        "tests",
        "fixingTests",
        "testsRunFixing",
      ].includes(kind);
      // EVERY KIND CAN BE ON HOLD: its merge is suspended at it, or its queue
      // holds every merge in it (frontend.v1.FeedMergeTabHeld).
      const want =
        kind === "rebaseCommit"
          ? ["live", "onHold", "pending", "settled", "waitingOnUser"]
          : waits
              ? ["live", "onHold", "settled", "waitingOnUser"]
              : ["live", "onHold", "settled"];
      expect(message === undefined ? [] : [...oneofArms(message, "state")].sort()).toEqual(want);
    },
  );

  it("holds to the schema: a settled tab's outcome arms are succeeded and failed", () => {
    expect([...oneofArms(FeedMergeTabSettledSchema, "outcome")].sort()).toEqual([
      "failed",
      "succeeded",
    ]);
  });

  it("refuses a tab whose kind oneof is unset", () => {
    const row = create(FeedRowSchema, {
      id: id("t1"),
      order: orderFor("t1"),
      row: { case: "mergeTab", value: create(FeedMergeTabSchema, { label: { words: { case: "text", value: "x" } } }) },
    });
    expect(() => tabsOf([row])).toThrow(MalformedView);
  });

  it("refuses a tab whose state oneof is unset", () => {
    const row = create(FeedRowSchema, {
      id: id("t1"),
      order: orderFor("t1"),
      row: {
        case: "mergeTab",
        value: create(FeedMergeTabSchema, {
          label: { words: { case: "text", value: "x" } },
          kind: { case: "tests", value: {} },
        }),
      },
    });
    expect(() => tabsOf([row])).toThrow(MalformedView);
  });

  it("refuses a settled tab whose outcome oneof is unset", () => {
    const row = create(FeedRowSchema, {
      id: id("t1"),
      order: orderFor("t1"),
      row: {
        case: "mergeTab",
        value: create(FeedMergeTabSchema, {
          label: { words: { case: "text", value: "x" } },
          kind: { case: "tests", value: { state: { case: "settled", value: {} } } },
        }),
      },
    });
    expect(() => tabsOf([row])).toThrow(MalformedView);
  });
});

describe("drawFeedMergeTabLabel: rounds beyond the first", () => {
  it("decorates a second round with its number", () => {
    const el = drawFeedMergeTabLabel(create(FeedMergeTabLabelSchema, { words: { case: "text", value: "tests" }, round: 2 }));
    expect(el.textContent).toBe("tests (2)");
  });

  it("draws round 1 undecorated, so an ordinary run never reads as a retry", () => {
    const el = drawFeedMergeTabLabel(create(FeedMergeTabLabelSchema, { words: { case: "text", value: "tests" }, round: 1 }));
    expect(el.textContent).toBe("tests");
  });
});

describe("roundSuffix: the words a round adds after its label", () => {
  it.each([
    { name: "adds nothing for round 1", round: 1, want: "" },
    { name: "adds nothing for an unset round", round: 0, want: "" },
    { name: "adds the number for round 2", round: 2, want: " (2)" },
    { name: "adds the number for a later round", round: 7, want: " (7)" },
  ])("$name", ({ round, want }) => {
    expect(roundSuffix(round)).toBe(want);
  });

  it("is the suffix every tab label draws", () => {
    const el = drawFeedMergeTabLabel(create(FeedMergeTabLabelSchema, { words: { case: "text", value: "committing" }, round: 3 }));
    expect(el.textContent).toBe(`committing${roundSuffix(3)}`);
  });
});

describe("drawFeedMergeTabLabel: a replayed commit", () => {
  const commitLabel = (round: number) =>
    drawFeedMergeTabLabel(
      create(FeedMergeTabLabelSchema, {
        words: { case: "commit", value: { shortSha: "a1b2c3d4e5f6", subject: "fix the loop" } },
        round,
      }),
    );

  it("draws the short hash and the subject as two parts", () => {
    const el = commitLabel(1);
    expect([el.querySelector(".merge-tab-sha")?.textContent, el.querySelector(".merge-tab-subject")?.textContent]).toEqual([
      "a1b2c3d4e5f6",
      "fix the loop",
    ]);
  });

  it("reads as the hash, the subject and a later replay's round", () => {
    expect(commitLabel(2).textContent).toBe("a1b2c3d4e5f6 fix the loop (2)");
  });

  it("refuses a label with no words", () => {
    expect(() => drawFeedMergeTabLabel(create(FeedMergeTabLabelSchema, { round: 1 }))).toThrow(MalformedView);
  });
});

describe("the badge's paint", () => {
  /** A drawn tab of SPEC, in the page with the stylesheet. */
  function painted(spec: Parameters<typeof tabRow>[1]) {
    const teardownCss = installStylesheet();
    const [tab] = tabsOf([tabRow("t1", spec)]);
    const el = drawFeedMergeTab(tab, { active: false, ticker: createTicker(1000) });
    document.body.append(el);
    return {
      el,
      teardown: () => {
        el.remove();
        teardownCss();
      },
    };
  }

  it("draws a commit's short hash at the duration's size, in a grey darker than the muted text", () => {
    const { el, teardown } = painted({ kind: "rebaseCommit", state: "live" });
    try {
      const sha = el.querySelector<HTMLElement>(".merge-tab-sha")!;
      expect([cascadedValue(sha, "font-size"), cascadedValue(sha, "color")]).toEqual([
        cascadedValue(el.querySelector<HTMLElement>(".merge-tab-duration")!, "font-size"),
        "color-mix(in srgb, var(--muted) 80%, black)",
      ]);
    } finally {
      teardown();
    }
  });

  it("leaves a commit's subject in the badge's own color", () => {
    const { el, teardown } = painted({ kind: "rebaseCommit", state: "live" });
    try {
      expect(cascadedValue(el.querySelector<HTMLElement>(".merge-tab-subject")!, "color")).toBe(cascadedValue(el, "color"));
    } finally {
      teardown();
    }
  });

  it("draws a tab on hold with the live dot, grey and still", () => {
    const { el, teardown } = painted({ kind: "tests", state: "onHold" });
    try {
      const glyph = el.querySelector<HTMLElement>(".merge-tab-glyph")!;
      expect([glyph.className, glyph.textContent, cascadedValue(glyph, "color"), cascadedValue(glyph, "animation")]).toEqual([
        "merge-tab-glyph is-held",
        "●",
        "var(--muted)",
        "none",
      ]);
    } finally {
      teardown();
    }
  });

  it.each([
    { name: "shows how long it ran before it was held", heldSinceMs: TAB_STARTED_AT_MS + 3_000n, want: "3s" },
    { name: "shows no time when its queue's hold holds it", heldSinceMs: 0n, want: "" },
  ])("a tab on hold $name", ({ heldSinceMs, want }) => {
    const [tab] = tabsOf([tabRow("t1", { kind: "tests", state: "onHold", heldSinceMs })]);
    expect(drawTabDuration(tab, TICKER).textContent).toBe(want);
  });

  it.each([
    ["live", { kind: "tests", state: "live" }],
    ["held", { kind: "tests", state: "onHold" }],
  ] as const)("draws a %s tab's dot at 70%% of the badge's size", (_name, spec) => {
    const { el, teardown } = painted(spec);
    try {
      expect(cascadedValue(el.querySelector<HTMLElement>(".merge-tab-glyph")!, "font-size")).toBe("0.7em");
    } finally {
      teardown();
    }
  });

  it.each([
    ["succeeded", { kind: "tests", state: "settled", outcome: "succeeded" }],
    ["failed", { kind: "tests", state: "settled", outcome: "failed" }],
  ] as const)("keeps a %s tab's mark at the badge's size", (_name, spec) => {
    const { el, teardown } = painted(spec);
    try {
      expect(cascadedValue(el.querySelector<HTMLElement>(".merge-tab-glyph")!, "font-size")).toBe(cascadedValue(el, "font-size"));
    } finally {
      teardown();
    }
  });
});

describe("drawFeedMergeTab: the badge says label, round and state — no counts but a run's tally", () => {
  it("marks the kind as the hook the suite targets", () => {
    const row = tabRow("t1", { kind: "updatingMain", state: "live" });
    const tab = readMergeTab(row, row.row.value as never);
    expect(drawFeedMergeTab(tab, { active: true, ticker: TICKER }).getAttribute("data-merge-tab")).toBe("updatingMain");
  });

  it("marks the state as the hook the suite targets", () => {
    const row = tabRow("t1", { kind: "committing", state: "live" });
    const tab = readMergeTab(row, row.row.value as never);
    expect(drawFeedMergeTab(tab, { active: true, ticker: TICKER }).getAttribute("data-tab-state")).toBe("live");
  });

  it("carries no count of any kind in its text", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "tests", state: "live", label: "tests" })]);
    const el = drawFeedMergeTab(tab, { active: false, ticker: TICKER });
    expect(el.textContent).toBe("tests4s●");
  });

  it("marks a settled tab with its outcome", () => {
    const [tab] = tabsOf([
      tabRow("t1", { kind: "tests", state: "settled", outcome: "failed" }),
    ]);
    const el = drawFeedMergeTab(tab, { active: false, ticker: TICKER });
    expect(el.getAttribute("data-tab-outcome")).toBe("failed");
    expect(el.querySelector(".merge-tab-glyph")?.textContent).toBe("✗");
  });

  it("marks the active tab so the strip shows where the reader is", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "queue", state: "live" })]);
    expect(drawFeedMergeTab(tab, { active: true, ticker: TICKER }).getAttribute("aria-selected")).toBe("true");
  });
});

describe("a run tab's tally", () => {
  const SUITES = (passed: number) => [
    { name: "unit", state: { case: "failed", value: {} }, counts: { passed, failed: 1, total: 7 } },
  ];
  const run = (passed: number) => {
    const [tab] = tabsOf([tabRow("t-run", { kind: "testsRun", state: "live", payload: { output: { suites: SUITES(passed) } } })]);
    return tab;
  };

  it("sits between the run's duration and its state glyph", () => {
    const el = drawFeedMergeTab(run(3), { active: false, ticker: TICKER });
    expect([...el.children].map((c) => c.className.split(" ")[0])).toEqual([
      "merge-tab-label",
      "merge-tab-duration",
      "merge-run-tally",
      "merge-tab-glyph",
    ]);
  });

  it("sums the run's suite counts", () => {
    expect(drawFeedMergeTab(run(3), { active: false, ticker: TICKER }).querySelector(".merge-run-tally")?.textContent).toBe(
      "3/1/7",
    );
  });

  it("is drawn on no other kind of tab", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "tests", state: "live" })]);
    expect(drawFeedMergeTab(tab, { active: false, ticker: TICKER }).querySelector(".merge-run-tally")).toBeNull();
  });
});

describe("readMergeTab: the instants the tab's duration reads", () => {
  it("reads a live tab's start", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "tests", state: "live", startedAtMs: 2_000n })]);
    expect([tab.startedMs, tab.endedMs]).toEqual([2_000, undefined]);
  });

  it("reads a settled tab's start and end", () => {
    const [tab] = tabsOf([
      tabRow("t1", { kind: "tests", state: "settled", startedAtMs: 2_000n, endedAtMs: 9_000n }),
    ]);
    expect([tab.startedMs, tab.endedMs]).toEqual([2_000, 9_000]);
  });
});

describe("drawTabDuration: how long the tab has been in its state", () => {
  it("ticks a live tab from when its work began", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "tests", state: "live" })]);
    const el = drawTabDuration(tab, TICKER);
    vi.advanceTimersByTime(2_000);
    expect(el.textContent).toBe("6s");
  });

  it("shows a settled tab's run time, ended less started, and never ticks it", () => {
    const [tab] = tabsOf([
      tabRow("t1", { kind: "tests", state: "settled", startedAtMs: 1_000n, endedAtMs: 91_000n }),
    ]);
    const el = drawTabDuration(tab, TICKER);
    vi.advanceTimersByTime(5_000);
    expect(el.textContent).toBe("1m 30s");
  });

  it("sits beside the tab's label, ahead of its state glyph", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "tests", state: "live" })]);
    const el = drawFeedMergeTab(tab, { active: false, ticker: TICKER });
    expect([...el.children].map((c) => c.className)).toEqual([
      "merge-tab-label",
      "merge-tab-duration reserved-clock",
      "merge-tab-glyph is-live",
    ]);
  });
});

// A MERGE WAITING ON THE USER (owner request, 2026-10-08): the agentic tab
// whose agent has an ask open wears a question mark emoji while it stands.
describe("a tab waiting on the user", () => {
  it.each(["rebasing", "rebaseCommit", "tests", "testsRunFixing"] as const)("draws the %s tab's glyph as ❓", (kind) => {
    const [tab] = tabsOf([tabRow("t1", { kind, state: "waitingOnUser" })]);
    const glyph = drawFeedMergeTab(tab, { active: false, ticker: TICKER }).querySelector(".merge-tab-glyph");
    expect(glyph?.textContent).toBe("❓");
  });

  it("marks the state as the hook the suite targets", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "rebaseCommit", state: "waitingOnUser" })]);
    expect(drawFeedMergeTab(tab, { active: false, ticker: TICKER }).getAttribute("data-tab-state")).toBe(
      "waitingOnUser",
    );
  });

  it("keeps ticking from when the tab's work began", () => {
    const [tab] = tabsOf([tabRow("t1", { kind: "rebaseCommit", state: "waitingOnUser" })]);
    expect(drawTabDuration(tab, TICKER).textContent).toBe("4s");
  });

});

describe("a commit the replay has not reached", () => {
  it("draws no clock", () => {
    const [tab] = tabsOf([tabRow("c1", { kind: "rebaseCommit", state: "pending" })]);
    expect([tab?.startedMs, drawTabDuration(tab, TICKER).textContent]).toEqual([undefined, ""]);
  });

  it("draws no glyph", () => {
    const [tab] = tabsOf([tabRow("c1", { kind: "rebaseCommit", state: "pending" })]);
    const glyph = drawFeedMergeTab(tab, { active: false, ticker: TICKER }).querySelector(".merge-tab-glyph");
    expect([glyph?.textContent, glyph?.classList.contains("is-pending")]).toEqual(["", true]);
  });
});

describe("drawTabStateGlyph: a state this build has no glyph for", () => {
  it("draws the badge with an empty glyph rather than inventing one", () => {
    // `readMergeTab` validates the arm, so this shape only arrives from a
    // daemon newer than this bundle; the tab is built directly to reach it.
    const row = tabRow("t1", { kind: "tests", state: "live" });
    const tab = { ...readMergeTab(row, row.row.value as never), state: "rewinding" };

    const el = drawFeedMergeTab(tab, { active: false, ticker: TICKER });

    const glyph = el.querySelector(".merge-tab-glyph");
    expect(el.getAttribute("data-tab-state")).toBe("rewinding");
    expect(glyph?.textContent).toBe("");
    expect(glyph?.className).toBe("merge-tab-glyph");
  });
});

