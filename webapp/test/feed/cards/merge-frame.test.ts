// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MalformedView } from "../../../src/rpc/malformed.js";
import { drawMergeFrame, type MergeFrameState } from "../../../src/feed/cards/merge-frame.js";
import { mergeBadge } from "../../../src/feed/merge/merge.js";
import { HEAD_CLOCK_CLASS } from "../../../src/feed/cards/tool-head.js";
import { harness, mergeRow, rowContext } from "../harness.js";

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(1_000_000);
});
afterEach(() => {
  vi.useRealTimers();
});

/** Draw a frame in STATE. */
function draw(state: MergeFrameState): HTMLElement {
  return drawMergeFrame({ kind: "probe", label: "probing", badge: "the word" }, state, rowContext(harness().ctx, mergeRow("p1")), "Probe.state");
}

describe("drawMergeFrame: the head line", () => {
  it("draws the merge glyph, then the label", () => {
    const el = draw({ case: "live", value: { startedAtMs: 940_000n } as never });
    const props = el.querySelector(".merge-head-props");
    expect([...(props?.children ?? [])].map((c) => c.className)).toEqual(["merge-glyph", "merge-label"]);
    expect(el.querySelector(".merge-label")?.textContent).toBe("probing");
  });

  it("classes the card and its head by the card's kind", () => {
    const el = draw({ case: "live", value: { startedAtMs: 940_000n } as never });
    expect([el.className, el.firstElementChild?.className]).toEqual(["tool-card probe", "merge-head probe-head"]);
  });
});

describe("drawMergeFrame: every state", () => {
  it("says the daemon's word in the live tone and counts up from the start", () => {
    const el = draw({ case: "live", value: { startedAtMs: 940_000n } as never });
    expect([el.getAttribute("data-state"), el.querySelector(".merge-badge")?.outerHTML]).toEqual([
      "live",
      mergeBadge("the word", "is-live").outerHTML,
    ]);
    expect(el.querySelector(`.${HEAD_CLOCK_CLASS}`)?.textContent).toBe("1m");
  });

  it("stamps success and holds the span that ran", () => {
    const el = draw({
      case: "settled",
      value: { startedAtMs: 0n, endedAtMs: 125_000n, outcome: { case: "succeeded", value: {} } } as never,
    });
    expect([el.getAttribute("data-state"), el.querySelector(".merge-badge")?.outerHTML]).toEqual(["succeeded", mergeBadge("the word", "is-succeeded").outerHTML]);
    expect(el.querySelector(`.${HEAD_CLOCK_CLASS}`)?.textContent).toBe("2m 5s");
  });

  it("stamps failure with the daemon's account", () => {
    const el = draw({
      case: "settled",
      value: { startedAtMs: 0n, endedAtMs: 5_000n, outcome: { case: "failed", value: { summary: "it broke" } } } as never,
    });
    expect([el.getAttribute("data-state"), el.querySelector(".probe-summary")?.textContent]).toEqual(["failed", "it broke"]);
  });

  it("draws no account for a failure that carries none", () => {
    const el = draw({
      case: "settled",
      value: { startedAtMs: 0n, endedAtMs: 5_000n, outcome: { case: "failed", value: { summary: "" } } } as never,
    });
    expect(el.querySelector(".probe-summary")).toBeNull();
  });

  it("refuses an unset state", () => {
    expect(() => draw({ case: undefined })).toThrow(MalformedView);
  });

  it("refuses a settled state with no outcome", () => {
    expect(() =>
      draw({ case: "settled", value: { startedAtMs: 0n, endedAtMs: 1n, outcome: { case: undefined } } as never }),
    ).toThrow(MalformedView);
  });
});
