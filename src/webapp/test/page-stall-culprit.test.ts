// The one kind of work a page's stall is reported under. See
// src/page-stall-culprit.ts.
import { describe, expect, it } from "vitest";

import { pageStallCulprit } from "../src/page-stall-culprit.js";
import type { Attribution, CauseShare, WorkSource } from "../src/work-ledger.js";

const share = (source: WorkSource, name: string, ms: number): CauseShare => ({ source, name, ms, count: 1, longestMs: ms });

/** An account of a window: CAUSES, longest first as the ledger answers them. */
const account = (causes: CauseShare[], unattributedMs = 0): Attribution => ({
  windowMs: causes.reduce((ms, cause) => ms + cause.ms, unattributedMs),
  causes,
  unattributedMs,
  truncated: false,
});

describe("pageStallCulprit", () => {
  it.each(["frame", "timer", "observer", "editor", "boot", "rendering"] as const)("names a %s stall by its kind alone", (source) => {
    expect(pageStallCulprit(account([share(source, "some-name", 80)])).work).toMatchObject({ case: source });
  });

  it.each(["stream", "unary"] as const)("names a %s stall by its rpc method", (source) => {
    const { work } = pageStallCulprit(account([share(source, "WatchPage", 80)]));
    expect(work).toMatchObject({ case: source, value: { rpcMethod: "WatchPage" } });
  });

  it("adds one kind's causes together before comparing kinds", () => {
    const causes = [share("rendering", "frame", 50), share("stream", "WatchPage", 40), share("stream", "WatchFeed", 30)];
    expect(pageStallCulprit(account(causes)).work).toMatchObject({ case: "stream", value: { rpcMethod: "WatchPage" } });
  });

  it("is unattributed when the untimed remainder outlasts every kind", () => {
    expect(pageStallCulprit(account([share("frame", "feed", 40)], 60)).work.case).toBe("unattributed");
  });

  it("names the kind that ties the untimed remainder", () => {
    expect(pageStallCulprit(account([share("frame", "feed", 50)], 50)).work.case).toBe("frame");
  });

  it("is unattributed when nothing was timed", () => {
    expect(pageStallCulprit(account([], 90)).work.case).toBe("unattributed");
  });
});
