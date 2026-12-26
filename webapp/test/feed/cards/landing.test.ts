// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import {
  FeedLandingSchema,
  FeedLandingTabSchema,
  type FeedLanding,
} from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { MalformedView } from "../../../src/rpc/malformed.js";
import { PICKED_TAB_ATTRIBUTE, TAB_ATTRIBUTE, drawFeedLanding } from "../../../src/feed/cards/landing.js";
import { keepScrolled } from "../../../src/feed/keep-scroll.js";
import { TAB_DURATION_CLASS } from "../../../src/feed/merge/tab-strip.js";
import { harness, mergeRow, rowContext } from "../harness.js";
import { oneofArms } from "../../arms.js";

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(1_000_000);
});
afterEach(() => {
  vi.useRealTimers();
});

type TabInit = MessageInitShape<typeof FeedLandingTabSchema>;

const live = { case: "live", value: { startedAtMs: 940_000n } } as const;
const passed = {
  case: "settled",
  value: { startedAtMs: 100_000n, endedAtMs: 225_000n, outcome: { case: "succeeded", value: {} } },
} as const;
const failed = {
  case: "settled",
  value: { startedAtMs: 0n, endedAtMs: 5_000n, outcome: { case: "failed", value: { summary: "2 suites failed" } } },
} as const;

/** Gate attempt N in STATE. */
const testing = (n: number, state: typeof live | typeof passed | typeof failed): TabInit => ({
  id: { value: `testing-${n}` },
  phase: {
    case: "testing",
    value: {
      head: { label: { text: n === 1 ? "testing" : `testing ${n}` }, attempt: n, maxAttempts: 3 },
      state,
      output: { suites: [{ name: "go", state: { case: "running", value: { soFar: { case: "unreported", value: {} } } }, output: [] }] },
    },
  },
});

/** The deploy's hot reload in STATE, listing a store and a shim. */
const reloading = (state: typeof live | typeof passed): TabInit => ({
  id: { value: "reloading-9" },
  phase: {
    case: "reloading",
    value: {
      head: { label: { text: "reloading" } },
      state,
      services: ["store", "shim"].map((name) => ({
        name: { text: name },
        about: { text: `what ${name} does` },
        state: { state: { case: "scheduled" as const, value: { words: { text: "scheduled" } } } },
      })),
    },
  },
});

/** A landing of TABS, badged BADGE. */
function landing(tabs: TabInit[], badge = "testing"): FeedLanding {
  return create(FeedLandingSchema, { head: { label: { text: "landing" }, badge: { text: badge } }, state: live, tabs });
}

/** Draw MSG, as a redraw of PREVIOUS when given. */
function draw(msg: FeedLanding, previous?: HTMLElement): HTMLElement {
  const rc = rowContext(harness().ctx, mergeRow("l1"));
  return drawFeedLanding(msg, previous === undefined ? rc : { ...rc, previous });
}

/** The strip's button for tab ID in EL. */
function button(el: HTMLElement, id: string): HTMLElement {
  const found = el.querySelector<HTMLElement>(`.merge-tab[${TAB_ATTRIBUTE}="${id}"]`);
  if (found === null) throw new Error(`no tab ${id}`);
  return found;
}

/** The tab EL shows: its active button and its panel, which must agree. */
function shown(el: HTMLElement): string {
  const active = [...el.querySelectorAll(".merge-tab.is-active")].map((b) => b.getAttribute(TAB_ATTRIBUTE));
  expect(active).toEqual([el.querySelector(".landing-panel")?.getAttribute(TAB_ATTRIBUTE)]);
  return active[0] ?? "";
}

describe("drawFeedLanding: the head and the strip", () => {
  it("draws the daemon's label and badge in the merge head", () => {
    const el = draw(landing([testing(1, failed)], "fixing"));
    expect(el.className).toBe("tool-card landing");
    expect([".merge-label", ".merge-badge"].map((q) => el.querySelector(q)?.textContent)).toEqual(["landing", "fixing"]);
  });

  it("draws one tab per phase, oldest first, each with its label, clock and glyph", () => {
    const el = draw(landing([testing(1, failed), testing(2, passed), reloading(live)], "reloading"));
    const read = [...el.querySelectorAll(".merge-strip > .merge-tab")].map((tab) =>
      [".merge-tab-label", `.${TAB_DURATION_CLASS}`, ".merge-tab-glyph"].map((q) => tab.querySelector(q)?.textContent),
    );
    expect(read).toEqual([
      ["testing", "5s", "✗"],
      ["testing 2", "2m 5s", "✓"],
      ["reloading", "1m", "●"],
    ]);
  });

  it("holds to the schema: every phase is drawn", () => {
    expect([...oneofArms(FeedLandingTabSchema, "phase")].sort()).toEqual(["reloading", "testing"]);
  });
});

describe("drawFeedLanding: which tab is shown", () => {
  it("shows the newest tab's panel alone", () => {
    const el = draw(landing([testing(1, passed), reloading(live)]));
    expect(shown(el)).toBe("reloading-9");
    expect(el.querySelector(".hot-reload-body")).not.toBeNull();
    expect(el.querySelector(".fix-gate-run")).toBeNull();
  });

  it("shows the tab the reader picks", () => {
    const el = draw(landing([testing(1, passed), reloading(live)]));
    button(el, "testing-1").click();
    expect(shown(el)).toBe("testing-1");
    expect(el.querySelector(".fix-gate-run .merge-suites")).not.toBeNull();
  });

  it("keeps the pick across a push that moves no tab's state", () => {
    const first = draw(landing([testing(1, passed), reloading(live)]));
    button(first, "testing-1").click();
    expect(shown(draw(landing([testing(1, passed), reloading(live)]), first))).toBe("testing-1");
  });

  it.each([
    ["a tab appears", [testing(1, failed), testing(2, live)], [testing(1, failed), testing(2, live), reloading(live)], "reloading-9"],
    ["a tab changes state", [testing(1, failed), testing(2, live)], [testing(1, failed), testing(2, passed)], "testing-2"],
  ])("lets the pick go once %s", (_name, before, after, want) => {
    const first = draw(landing(before));
    button(first, "testing-1").click();
    const next = draw(landing(after), first);
    expect(shown(next)).toBe(want);
    expect(next.hasAttribute(PICKED_TAB_ATTRIBUTE)).toBe(false);
  });

  it("keeps the hot reload's selected service across a push", () => {
    const first = draw(landing([reloading(live)]));
    first.querySelector<HTMLElement>('[data-service="shim"]')?.click();
    const next = draw(landing([reloading(live)]), first);
    expect(next.querySelector(".hot-reload-about")?.textContent).toBe("what shim does");
  });

  it("answers its controls after a push moved them into a card the reader scrolled", () => {
    const stood = draw(landing([testing(1, passed), reloading(live)]));
    const panel = stood.querySelector<HTMLElement>(".landing-panel");
    if (panel === null) throw new Error("no panel");
    panel.scrollTop = 10;
    expect(keepScrolled(stood, draw(landing([testing(1, passed), reloading(live)]), stood))).toBe(true);
    stood.querySelector<HTMLElement>('[data-service="shim"]')?.click();
    expect(stood.querySelector(".hot-reload-about")?.textContent).toBe("what shim does");
    button(stood, "testing-1").click();
    expect(shown(stood)).toBe("testing-1");
  });
});

describe("drawFeedLanding: a malformed landing is refused", () => {
  it.each<[string, (msg: FeedLanding) => void]>([
    ["no head", (msg) => (msg.head = undefined)],
    ["no badge", (msg) => (msg.head!.badge = undefined)],
    ["no state", (msg) => (msg.state = { case: undefined })],
    ["no tab", (msg) => (msg.tabs = [])],
    ["a tab with no id", (msg) => (msg.tabs[0].id = undefined)],
    ["a tab with no phase", (msg) => (msg.tabs[0].phase = { case: undefined })],
  ])("%s", (_name, spoil) => {
    const msg = landing([testing(1, live)]);
    spoil(msg);
    expect(() => draw(msg)).toThrow(MalformedView);
  });

  it.each(["testing", "reloading"])("a %s phase whose state is unset", (phase) => {
    const msg = landing([phase === "testing" ? testing(1, live) : reloading(live)]);
    msg.tabs[0].phase.value!.state = { case: undefined };
    expect(() => draw(msg)).toThrow(MalformedView);
  });
});
