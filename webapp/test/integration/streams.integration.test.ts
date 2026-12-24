/**
 * STREAMS — the per-endpoint decode contract, once per Watch* stream.
 *
 * Three things must hold for every stream, and they are the same three every
 * time, so this file is one table over the seven streams rather than seven
 * near-identical files:
 *
 *   1. a push decodes into the DOM VERBATIM (the daemon composed the words;
 *      the client draws them and derives nothing),
 *   2. an unknown field is REFUSED — the frame is skipped, `frameUndecodable`
 *      is reported, and the NEXT frame still renders, because one bad frame
 *      must not take the component down,
 *   3. a stream dying with no terminal frame is a TRANSPORT FAILURE: it
 *      reports `daemonUnreachable`, reopens, and retracts on the next push.
 */
import { afterEach, describe, expect, it } from "vitest";

import { actOnce, sharedMount, startHarness, type Harness, type HarnessOptions } from "./harness";
import { pageDrawPace } from "../../src/draw-pace";
import type { FakeDaemon, RpcName } from "./fake-daemon";
import { ROOT_FEED } from "./fake-daemon";
import {
  WORKSPACE_ID,
  drainReason,
  feedId,
  feedPageSuccess,
  footerView,
  heldSection,
  heldPromptItem,
  responseRow,
  roster,
  rosterRow,
  topbarView,
  userPromptRow,
} from "./fixtures";

let harness: Harness;

/** The file's one mounted app, for the frames that leave nothing on the page to undo but a drain. */
const shared = sharedMount({
  endCase: async (app) => {
    app.fake.cancelDrain();
    await app.settle();
  },
});

afterEach(async () => {
  if (harness !== undefined && !shared.owns(harness)) await harness.stop();
});

/** Boot a page and wait until its RPC stream stands. */
async function pageWatching(rpc: RpcName, options?: HarnessOptions): Promise<Harness> {
  const h = await startHarness(options);
  await h.fake.awaitStream(rpc);
  return h;
}

/** Boot a page, kill its RPC stream, and give the reopen its time. */
async function pageAfterDeathOf(rpc: RpcName): Promise<{ page: Harness; callsBefore: number }> {
  const page = await pageWatching(rpc);
  const callsBefore = page.fake.calls(rpc).length;
  page.fake.endStream(rpc);
  await page.tick(5_000);
  return { page, callsBefore };
}

/**
 * One case per stream: how to push a frame, and the text that frame must put
 * on screen. The verbatim string is the whole point — if the client composed
 * it, the assertion would pass for a value the daemon never sent.
 */
interface StreamCase {
  name: string;
  rpc: RpcName;
  /** Push a frame whose drawn text is `expect`. */
  push(fake: FakeDaemon, marker: string): void;
  /** The selector the text lands in. */
  selector: string;
  /** The text `push` puts on screen for a given marker. */
  drawn(marker: string): string;
  /** Feed streams need their tail opened before anything can be pushed. */
  needsOpenFeed?: boolean;
  /**
   * Whether the fake can serve this stream a frame with a REQUIRED FIELD
   * UNSET (see `injectUnsetField`). Only three of the streams have a stripper,
   * because those three are the three shapes the contract names — an unset
   * oneof on a row, an unset message field on a whole view, an unset oneof on
   * a repeated element — and a fourth would be a fourth copy of the same case.
   */
  unsettable?: boolean;
}

const STREAM_CASES: StreamCase[] = [
  {
    name: "WatchFooter",
    rpc: "watchFooter",
    unsettable: true,
    push: (fake, marker) =>
      fake.setFooter(WORKSPACE_ID, footerView({ status: "idle", substatus: "ready", tokensText: marker })),
    selector: ".footer-tokens",
    drawn: (marker) => marker,
  },
  {
    name: "WatchTopbar",
    rpc: "watchTopbar",
    push: (fake, marker) => fake.setTopbar(WORKSPACE_ID, topbarView({ title: marker })),
    selector: ".topbar-title",
    drawn: (marker) => marker,
  },
  {
    name: "WatchWorkspaceRoster",
    rpc: "watchWorkspaceRoster",
    unsettable: true,
    push: (fake, marker) => fake.setRoster(roster({ rows: [rosterRow({ name: marker })] })),
    selector: `[data-roster-row="${WORKSPACE_ID}"]`,
    drawn: (marker) => marker,
  },
  {
    // The root feed's held section rides the feed's own tail: its frame is a
    // WatchFeed frame, and the marker rides the held prompt's own words.
    name: "WatchFeed (the held section)",
    rpc: "watchFeed",
    needsOpenFeed: true,
    push: (fake, marker) =>
      fake.setHeld(WORKSPACE_ID, heldSection({ items: [heldPromptItem({ text: marker })] })),
    selector: '[data-component="hold-tray"]',
    drawn: (marker) => marker,
  },
  {
    name: "WatchFeed",
    rpc: "watchFeed",
    unsettable: true,
    needsOpenFeed: true,
    push: (fake, marker) => fake.pushRow(WORKSPACE_ID, ROOT_FEED, userPromptRow(marker)),
    selector: '[data-feed-row="row-1"]',
    drawn: (marker) => marker,
  },
];

describe.each(STREAM_CASES)("$name", (streamCase) => {
  it("decodes a push into the DOM verbatim", async () => {
    // Arrange
    harness = await shared();
    // Act
    streamCase.push(harness.fake, "verbatim-one");
    await harness.settle();
    // Assert
    expect(harness.$(streamCase.selector)?.textContent).toContain(streamCase.drawn("verbatim-one"));
  });

  describe("a frame carrying an unknown field", () => {
    const poisoned = actOnce(async () => {
      const h = await pageWatching(streamCase.rpc);
      h.fake.injectUnknown(streamCase.rpc);
      streamCase.push(h.fake, "poisoned");
      await h.settle();
      return h;
    });

    it("is refused", () => {
      // Assert
      expect(poisoned().failureArms()).toContain("frameUndecodable");
    });

    it("is skipped rather than drawn", () => {
      // Assert
      expect(poisoned().$(streamCase.selector)?.textContent ?? "").not.toContain("poisoned");
    });

    it("leaves the next frame drawn", async () => {
      // Arrange
      const page = poisoned();
      // Act
      streamCase.push(page.fake, "recovered");
      await page.settle();
      // Assert
      expect(page.$(streamCase.selector)?.textContent).toContain(streamCase.drawn("recovered"));
    });
  });

  it("reports the daemon unreachable when the stream dies with no terminal frame", async () => {
    // Arrange: the reopens fail too, so the link is DOWN rather than flapping.
    // A stream that comes straight back retracts its own card on the reopen's
    // first frame (streams.ts: "retracted on the first successful push"), which
    // is the app behaving correctly — the standing card is the link staying
    // gone, and that is what this asserts.
    harness = await pageWatching(streamCase.rpc);
    for (let i = 0; i < 20; i += 1) harness.fake.failNext(streamCase.rpc, "the daemon is down");
    // Act
    harness.fake.endStream(streamCase.rpc);
    await harness.tick(5_000);
    // Assert
    expect(harness.failureArms()).toContain("daemonUnreachable");
  });

  describe("a transport death", () => {
    let callsBefore = 0;
    const died = actOnce(async () => {
      const after = await pageAfterDeathOf(streamCase.rpc);
      callsBefore = after.callsBefore;
      return after.page;
    });

    it("reopens the stream", () => {
      // Assert: a SECOND call of the same rpc reached the daemon.
      expect(died().fake.calls(streamCase.rpc).length).toBeGreaterThan(callsBefore);
    });

    it("has its unreachable report retracted on the next successful push", async () => {
      // Arrange
      const page = died();
      // Act
      streamCase.push(page.fake, "back-again");
      await page.settle();
      // Assert
      expect(page.failureArms()).not.toContain("daemonUnreachable");
    });
  });
});

/**
 * THE OTHER MALFORMED SHAPE: a frame whose REQUIRED FIELD IS UNSET.
 *
 * The table above poisons frames with an unknown field — a NEWER daemon saying
 * something extra. This one serves a frame the daemon composed WRONG: a
 * `FeedRow` with no `row` arm, a `FooterStrip` with no `status`, a roster row
 * with no `status`. The contract refuses both ("TYPED ARMS, NO FALLBACKS: an
 * unset oneof, an unset non-optional message field ... is a MalformedView"),
 * but through different code, so both need their own frame.
 *
 * Only the streams the fake has a stripper for appear here (`unsettable`):
 * those three are the three shapes the contract names, and a fourth would be a
 * fourth copy of one of them.
 */
describe.each(STREAM_CASES.filter((c) => c.unsettable === true))("$name's incomplete frame", (streamCase) => {
  // An unset oneof or message field is the OTHER malformed shape — a daemon
  // that composed the view wrong rather than one that said more than this
  // build reads.
  const incomplete = actOnce(async () => {
    const h = await pageWatching(streamCase.rpc);
    h.fake.injectUnsetField(streamCase.rpc);
    streamCase.push(h.fake, "incomplete");
    await h.settle();
    return h;
  });

  it("is refused", () => {
    // Assert
    expect(incomplete().failureArms()).toContain("frameUndecodable");
  });

  it("is skipped rather than drawn", () => {
    // Assert
    expect(incomplete().$(streamCase.selector)?.textContent ?? "").not.toContain("incomplete");
  });

  it("leaves the next frame drawn", async () => {
    // Arrange
    const page = incomplete();
    // Act
    streamCase.push(page.fake, "recovered-whole");
    await page.settle();
    // Assert
    expect(page.$(streamCase.selector)?.textContent).toContain(streamCase.drawn("recovered-whole"));
  });
});

describe("WatchWebWorkspace", () => {
  describe("a transport death", () => {
    let callsBefore = 0;
    const died = actOnce(async () => {
      const after = await pageAfterDeathOf("watchWebWorkspace");
      callsBefore = after.callsBefore;
      return after.page;
    });

    it("reports the daemon unreachable, with no terminal frame", () => {
      // Assert
      expect(died().failureArms()).toContain("daemonUnreachable");
    });

    it("reopens the stream", () => {
      // Assert
      expect(died().fake.calls("watchWebWorkspace").length).toBeGreaterThan(callsBefore);
    });
  });

  // The web-link stream pushes nothing a component draws, so its decode
  // contract is asserted through the ONE effect its push has.
  describe("a transfer push carrying an unknown field", () => {
    const poisoned = actOnce(async () => {
      const h = await pageWatching("watchWebWorkspace");
      h.fake.injectUnknown("watchWebWorkspace");
      h.fake.transfer(WORKSPACE_ID, "http://127.0.0.1:9999");
      await h.settle();
      return h;
    });

    it("is refused", () => {
      // Assert
      expect(poisoned().failureArms()).toContain("frameUndecodable");
    });

    it("raises no moved notice", () => {
      // Assert: a frame this build cannot read is never acted on.
      expect(poisoned().$('[data-moved="http://127.0.0.1:9999"]')).toBeNull();
    });

    it("does not quiesce the page", () => {
      // Assert
      expect(poisoned().ctx.isQuiesced()).toBe(false);
    });

    it("leaves the next transfer push acted on", async () => {
      // Arrange
      const page = poisoned();
      // Act
      page.fake.transfer(WORKSPACE_ID, "http://127.0.0.1:9998");
      await page.settle();
      // Assert: the readable push starts the in-place adoption, after the one at
      // boot; the undecodable one started none.
      expect(page.fake.calls("adoptWebWorkspace")).toHaveLength(2);
    });
  });
});

describe("WatchDaemon", () => {
  const restartCause = (page: Harness): string | undefined =>
    page.$('.footer-activity[data-arm="restartScheduled"]')?.dataset.restartCause;

  it("decodes a drain push into the footer's restart line", async () => {
    // Arrange
    harness = await shared();
    // Act
    harness.fake.scheduleDrain(60_000n, drainReason("maintenance"));
    await harness.settle();
    // Assert
    expect(restartCause(harness)).toBe("maintenance");
  });

  describe("a push carrying an unknown field", () => {
    const poisoned = actOnce(async () => {
      const h = await pageWatching("watchDaemon");
      h.fake.injectUnknown("watchDaemon");
      h.fake.scheduleDrain(60_000n, drainReason("deploy"));
      await h.settle();
      return h;
    });

    it("is refused", () => {
      // Assert
      expect(poisoned().failureArms()).toContain("frameUndecodable");
    });

    it("leaves the next push drawn", async () => {
      // Arrange
      const page = poisoned();
      // Act
      page.fake.scheduleDrain(60_000n, drainReason("maintenance"));
      await page.settle();
      // Assert
      expect(restartCause(page)).toBe("maintenance");
    });
  });

  it("reopens after a transport death", async () => {
    // Arrange / Act
    const after = await pageAfterDeathOf("watchDaemon");
    harness = after.page;
    // Assert
    expect(harness.fake.calls("watchDaemon").length).toBeGreaterThan(after.callsBefore);
  });
});

describe("the feed's own tail", () => {
  describe("a reconnect whose fresh page omits a row the tail brought", () => {
    // One row from the cold page, one that arrived on the tail; the reconnect
    // re-opens the feed, and the fresh page no longer carries the tail row.
    const reconnected = actOnce(async () => {
      const h = await pageWatching("watchFeed", {
        arrange: (fake) =>
          fake.setPage(WORKSPACE_ID, ROOT_FEED, feedPageSuccess([userPromptRow("cold", { id: feedId("cold") })])),
      });
      h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, responseRow("success", "live", { id: feedId("live") }));
      await h.settle();
      h.fake.endStream("watchFeed");
      await h.tick(5_000);
      return h;
    });

    it("replaces the rows with the fresh page", () => {
      // Assert: a whole-view page REPLACES its unit; nothing accumulates.
      expect(reconnected().rowIds()).toEqual(["cold"]);
    });

    it("drops the omitted row", () => {
      // Assert
      expect(reconnected().row("live")).toBeNull();
    });
  });

  it("re-opens the feed after a transport death rather than reusing the dead token", async () => {
    // Arrange
    harness = await startHarness();
    await harness.fake.awaitStream("watchFeed");
    // Act
    harness.fake.endStream("watchFeed");
    await harness.tick(5_000);
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, responseRow("success", "after the death"));
    await harness.settle();
    // Assert
    expect(harness.$('[data-feed="root"]')?.textContent).toContain("after the death");
  });
});

/** Every stream a booted page holds open: the drawn ones, the web link and the daemon's own. */
const STANDING_RPCS: readonly RpcName[] = [
  ...new Set([...STREAM_CASES.map((c) => c.rpc), "watchWebWorkspace" as const, "watchDaemon" as const]),
];

/**
 * ACCEPTANCE AND CANCELLATION.
 *
 * A standing stream never ends on its own, so the two observable events in its
 * life are the daemon ACCEPTING it (the head flushes before any frame, so the
 * client can tell it is open while nothing has been pushed) and the client
 * ABORTING it. Anything else ending the stream is a transport failure, which
 * the tables above cover.
 */
describe("watch acceptance", () => {
  // Nothing is pushed here at all.
  const opened = actOnce(async () => {
    const h = await startHarness();
    for (const rpc of STANDING_RPCS) await h.fake.awaitStream(rpc);
    return h;
  });

  it.each(STREAM_CASES)("registers $name before any frame is pushed", (streamCase) => {
    // Assert
    expect(opened().fake.liveStreams(streamCase.rpc)).toBeGreaterThan(0);
  });

  it("registers this workspace's web-link watch before any frame", () => {
    // Assert: it is never drawn, so its presence is the whole assertion.
    expect(opened().fake.liveStreams("watchWebWorkspace", WORKSPACE_ID)).toBe(1);
  });

  it("registers one web-link watch in all", () => {
    // Assert
    expect(opened().fake.liveStreams("watchWebWorkspace")).toBe(1);
  });

  it("registers the daemon watch before any frame", () => {
    // Assert
    expect(opened().fake.liveStreams("watchDaemon")).toBe(1);
  });

  it("opens the root feed through OpenFeed before watching it", () => {
    // Assert: the token WatchFeed echoed is the one OpenFeed minted.
    const page = opened();
    const [request] = page.fake.calls<{ watch?: { value: string } }>("watchFeed");
    expect(request.watch?.value).toBe(page.fake.mintedTokens(WORKSPACE_ID, ROOT_FEED)[0]);
  });

  it("reports no failure for a watch that has pushed nothing", async () => {
    // Arrange
    const page = opened();
    // Act: silence on a standing stream is not a fault.
    await page.tick(30_000);
    // Assert
    expect(page.failureArms()).toEqual([]);
  });
});

describe("watch cancellation", () => {
  // The app cancels by aborting its requests, never by waiting for an end.
  const disposed = actOnce(async () => {
    const h = await startHarness();
    for (const rpc of STANDING_RPCS) await h.fake.awaitStream(rpc);
    await h.disposeMounts();
    // Wait for the fake to see each aborted request drop off.
    for (let i = 0; i < 50 && STANDING_RPCS.some((rpc) => h.fake.liveStreams(rpc) > 0); i += 1) {
      await h.tick(10);
    }
    return h;
  });

  it.each(STREAM_CASES)("drops $name when the app disposes its mount", (streamCase) => {
    // Assert
    expect(disposed().fake.liveStreams(streamCase.rpc)).toBe(0);
  });

  it("drops the web-link watch on dispose", () => {
    // Assert
    expect(disposed().fake.liveStreams("watchWebWorkspace")).toBe(0);
  });

  it("drops the daemon watch on dispose", () => {
    // Assert
    expect(disposed().fake.liveStreams("watchDaemon")).toBe(0);
  });

  it("does not reopen a stream the app cancelled", async () => {
    // Arrange
    const page = disposed();
    const after = page.fake.calls("watchFooter").length;
    // Act: a cancellation is deliberate, so no backoff reopen may follow it.
    await page.tick(10_000);
    // Assert
    expect(page.fake.calls("watchFooter").length).toBe(after);
  });

  it("reports no failure for a stream the app cancelled", async () => {
    // Arrange
    const page = disposed();
    // Act
    await page.tick(10_000);
    // Assert: the client ended it, so it is not a transport failure.
    expect(page.failureArms()).not.toContain("daemonUnreachable");
  });
});

describe("a burst of pushes of one feed row", () => {
  it("ends in the newest state, with no push left waiting", async () => {
    // Arrange
    harness = await shared();
    const id = feedId("burst");
    // Act
    for (let i = 0; i < 50; i += 1) {
      harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, responseRow("success", `state ${i}.`, { id, order: { key: "burst" } }));
    }
    await harness.settle();
    // Assert
    expect(harness.row("burst")?.textContent).toContain("state 49.");
    expect(pageDrawPace().behind()).toBe(false);
  });
});
