/**
 * THE PAGE'S ONE CONNECTION, END TO END.
 *
 * `test/rpc/page-streams.test.ts` covers the mux against a scripted transport:
 * its routing, its ordering, its latch. This file covers what only the whole
 * page can show — that the SIX standing views plus every bubble tail the
 * conversation grows really do land on ONE stream, and that the properties a
 * dedicated stream apiece used to give away for free still hold once they all
 * share a socket.
 *
 * WHY THIS IS NOT A REPEAT OF `streams.integration.test.ts`. That file asserts
 * each view's own decode contract and passes identically through the mux,
 * which is the point: nothing about a component's stream contract changed. The
 * cases here are the ones the mux INTRODUCED — a shared connection whose loss
 * takes every view at once, a subscription set that can leak, and a refusal
 * that must stay local to the view that earned it.
 */
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { AdoptWebWorkspaceResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_adopt_web_workspace_pb";

import { actOnce, sharedMount, startHarness, type Harness } from "./harness";
import { DEFAULT_BACKOFF_INITIAL_MS } from "../../src/rpc/streams";
import { ROOT_FEED } from "./fake-daemon";
import {
  WORKSPACE_ID,
  activityRow,
  feedId,
  feedPageSuccess,
  footerView,
  subagentUnit,
  topbarView,
  userPromptRow,
} from "./fixtures";

let harness: Harness;

/**
 * THE FILE'S ONE MOUNTED APP, for the cases that leave the page as they found
 * it. A view whose stream a case ended reopens on its backoff, so a case's end
 * runs that backoff out. Losing the page's one stream and moving the workspace away are acts on
 * the whole page: each is done once, on its own page (`actOnce`).
 */
const shared = sharedMount({
  endCase: async (app) => {
    if (app.fake.liveStreams("watchDaemon") > 0 && app.fake.liveStreams("watchWorkspaceRoster") > 0) return;
    await app.tick(60_000);
    await app.fake.awaitStream("watchDaemon");
    await app.fake.awaitStream("watchWorkspaceRoster");
    await app.settle();
  },
});

/** The shared page with a subagent's bubble on it, folded, its sub-feed empty. */
async function withBubble(): Promise<Harness> {
  const app = await shared();
  app.fake.setPage(WORKSPACE_ID, "bubble", feedPageSuccess([]));
  app.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(subagentUnit("live"), { id: feedId("bubble") }));
  await app.settle();
  return app;
}

describe("the page's one connection", () => {
  it("holds a single stream for every view it watches", async () => {
    // Arrange / Act: an ordinary boot, which mounts every standing view.
    harness = await shared();
    await harness.fake.awaitStream("watchFooter");
    await harness.settle();

    // Assert: ONE page attached, and more subscriptions than the six
    // connections a browser would have allowed.
    expect(harness.fake.attachedPages()).toHaveLength(1);
    expect(harness.fake.pageSubscriptions().length).toBeGreaterThanOrEqual(6);
  });

  it("carries an expanded bubble's extra feed tail on that same stream", async () => {
    // Arrange: a subagent bubble, whose tail is the stream that used to make
    // the page's connection count grow with the conversation.
    harness = await withBubble();
    const before = harness.fake.pageSubscriptions();

    // Act.
    await harness.click('[data-feed-row="bubble"] [data-expand]');
    await harness.fake.awaitStream("watchFeed", 2);
    await harness.settle();

    // Assert: a SECOND feed tail, and still one connection. This is the case
    // no fixed connection budget could have contained, because the count grows
    // with how many bubbles a reader opens.
    expect(harness.fake.attachedPages()).toHaveLength(1);
    expect(harness.fake.pageSubscriptions().length).toBe(before.length + 1);
    expect(harness.fake.liveStreams("watchFeed")).toBe(2);
  });

  it("ends exactly the bubble's subscription when it collapses", async () => {
    // Arrange: the bubble is open and its tail is subscribed.
    harness = await withBubble();
    const before = harness.fake.pageSubscriptions();
    await harness.click('[data-feed-row="bubble"] [data-expand]');
    await harness.fake.awaitStream("watchFeed", 2);
    await harness.settle();

    // Act.
    await harness.click('[data-feed-row="bubble"] [data-expand]');
    await harness.fake.awaitStreamClosed("watchFeed", WORKSPACE_ID, "bubble");
    await harness.settle();

    // Assert: NOTHING LEAKS. The subscription set is exactly what it was
    // before the bubble opened — not one more, and not one fewer, so the root
    // feed's own tail was not taken down with it.
    expect(harness.fake.pageSubscriptions()).toEqual(before);
  });
});

/**
 * THE RECONNECT AND MOVE CASES TAKE THE INTEGRATION GLOBAL
 * (vitest.integration.config.ts, 3000ms). They once carried 1500ms of their
 * own, ~3x their slowest quiet run (516ms, 2026-10-06), to RAISE them above
 * the then-900ms global. The global has since been resized from the merge
 * gate's loaded runs (max 1475ms for single-attach pages, 2026-10-13), so the
 * old figure had turned into a bound TIGHTER than every single-attach page's,
 * on the cases that attach twice. In 29 gate passes the move case's slowest
 * was 68ms; one gate run (2026-10-25) stalled it past 1500ms, most likely on
 * the abort a garbage collection lost (`fetchFromDaemon`, harness.ts).
 */

describe("the page's stream dropping", () => {
  /** What the page said and held at each step of losing its one connection. */
  let subscribedBefore: string[] = [];
  let armsWhileDown: string[] = [];

  const dropped = actOnce(async () => {
    // Arrange: the footer says one thing while the page is connected.
    const app = await startHarness();
    await app.fake.awaitStream("watchFooter");
    app.fake.setFooter(
      WORKSPACE_ID,
      footerView({ status: "idle", substatus: "ready", tokensText: "before-the-drop" }),
    );
    await app.settle();
    subscribedBefore = app.fake.pageSubscriptions();

    // Act: the one connection dies, which is every view at once, and the
    // footer's view MOVES ON while nothing is watching. Nothing is pushed —
    // there is no live subscriber to push to — so the only way that text ever
    // reaches the page is the re-subscribe's own replay.
    app.fake.endPageStream();
    await app.settle();
    armsWhileDown = app.failureArms();
    app.fake.setFooter(
      WORKSPACE_ID,
      footerView({ status: "idle", substatus: "ready", tokensText: "while-it-was-down" }),
    );
    await app.tick(60_000);
    await app.fake.awaitStream("watchFooter");
    await app.settle();
    return app;
  });

  it("reports the degraded state the views share", () => {
    // Assert: a stream ending on its own is a transport failure, and the page
    // says so rather than sitting on views that will never update again.
    expect(armsWhileDown).toContain("daemonUnreachable");
  });

  it("re-subscribes every view once the stream is back", () => {
    // Assert: the page attached again and every view that ended with the old
    // stream is riding the new one. The ids are freshly minted, so it is the
    // COUNT that carries the guarantee, not the names.
    expect(dropped().fake.attachedPages()).toHaveLength(1);
    expect(dropped().fake.pageSubscriptions()).toHaveLength(subscribedBefore.length);
  });

  it("replays each view exactly as its own rpc replays it", () => {
    // Assert: THE SAME REPLAY THE DEDICATED RPC GAVE. A reopened subscription
    // that came back empty would leave the reader looking at a view frozen at
    // whatever the dead stream last said — which is indistinguishable from a
    // healthy page until the moment it matters.
    expect(dropped().$(".footer-tokens")?.textContent).toContain("while-it-was-down");
  });

  it("retracts the degraded state once the views are drawing again", () => {
    // Assert: the card is a statement about NOW, so a recovered page must not
    // keep wearing it.
    expect(dropped().failureArms()).not.toContain("daemonUnreachable");
  });
});

describe("a view's planned ending", () => {
  it.each(["watchDaemon", "watchWorkspaceRoster"] as const)(
    "files no daemonUnreachable when %s ends after the daemon's planned ending",
    async (rpc) => {
      // Arrange.
      harness = await shared();
      await harness.fake.awaitStream(rpc);
      await harness.settle();

      // Act: the planned-ending frame, then the clean end it announces.
      harness.fake.pushPlannedEnding(rpc);
      await harness.settle();
      harness.fake.endStream(rpc);
      await harness.settle();

      // Assert: the daemon said the end was planned, so it is not a fault.
      expect(harness.failureArms()).not.toContain("daemonUnreachable");
    },
  );

  it.each(["watchDaemon", "watchWorkspaceRoster"] as const)(
    "still files daemonUnreachable when %s ends WITHOUT the planned ending",
    async (rpc) => {
      // Arrange.
      harness = await shared();
      await harness.fake.awaitStream(rpc);
      await harness.settle();

      // Act.
      harness.fake.endStream(rpc);
      await harness.settle();

      // Assert.
      expect(harness.failureArms()).toContain("daemonUnreachable");
    },
  );
});

describe("one view's subscription refused", () => {
  let armsAtRefusal: string[] = [];
  let reopens = 0;

  const refused = actOnce(async () => {
    // Arrange: the footer's own open is refused, and nothing else is.
    const app = await startHarness();
    await app.fake.awaitStream("watchFooter");
    await app.settle();
    app.fake.setTopbar(WORKSPACE_ID, topbarView({ title: "still-here" }));
    await app.settle();

    // Act: the footer's subscription dies and its reopen, one backoff later,
    // is refused. The failure the END filed is retracted first, so what stands
    // afterwards is the refusal's own.
    // Several are scripted, as real time also runs the clock on a loaded host.
    for (let i = 0; i < 5; i += 1) app.fake.failNext("watchFooter", "this view is refused");
    app.fake.endStream("watchFooter");
    await app.settle();
    app.ctx.failures.retract("daemonUnreachable");
    const opens = app.fake.calls("watchFooter").length;
    // Past the second backoff too: on a loaded host the settle above can have
    // run the first one out already.
    await app.tick(3 * DEFAULT_BACKOFF_INITIAL_MS);
    reopens = app.fake.calls("watchFooter").length - opens;
    armsAtRefusal = app.failureArms();
    return app;
  });

  it("reports the refused view's own failure", () => {
    // Assert: a reopen was made and refused, and the refusal reaches the caller's own stream loop as an ordinary
    // open failure, so it is filed rather than swallowed by the mux.
    expect(reopens).toBeGreaterThanOrEqual(1);
    expect(armsAtRefusal).toEqual(["daemonUnreachable"]);
  });

  it("keeps the page's one stream up through it", () => {
    // Assert: one view's refusal is not the connection's death. Taking the
    // stream down would turn a single refused view into every view's outage.
    expect(refused().fake.attachedPages()).toHaveLength(1);
  });

  it("leaves every other view drawing", async () => {
    // Act.
    refused().fake.setTopbar(WORKSPACE_ID, topbarView({ title: "drawn-after" }));
    await refused().settle();

    // Assert: A REFUSAL IS ONE VIEW'S, NOT THE PAGE'S. The topbar shares the
    // socket the footer just failed on and keeps drawing on it.
    expect(refused().$(".topbar-title")?.textContent).toContain("drawn-after");
  });
});

describe("the workspace moving away", () => {
  /**
   * A PAGE ADOPTED ON ANOTHER WEBAPP BUILD GOES QUIET (lifecycle.ts
   * `adoptInPlace`): it draws the notice and stops until the host reloads it —
   * and under the mux "stops" is one connection to let go of rather than
   * seven, which is what these two assert.
   */
  const moved = actOnce(async () => {
    const harness = await startHarness();
    await harness.fake.awaitStream("watchWebWorkspace");
    harness.fake.answer(
      "adoptWebWorkspace",
      create(AdoptWebWorkspaceResponseSchema, {
        result: { case: "success", value: { page: { kind: { case: "agent", value: {} } }, webappBuild: "another-build" } },
      }),
    );
    const second = await harness.startSecondDaemon();
    harness.fake.transfer(WORKSPACE_ID, second.baseUrl);
    await harness.settle();
    return harness;
  });

  // The server-side close acknowledgement crosses the real Unix socket.
  it("lets go of the page's one stream", async () => {
    // Act.
    const [page] = moved().fake.attachedPages();
    if (page !== undefined) await moved().fake.awaitPageDetached(page);

    // Assert: the connection is released rather than left reopening on backoff
    // for a workspace this page can never get back.
    expect(moved().fake.attachedPages()).toEqual([]);
  });

  it("draws nothing the old workspace pushes afterwards", async () => {
    // Arrange.
    const drawnBefore = moved().$(".topbar-title")?.textContent;

    // Act: the daemon it left behind keeps talking.
    moved().fake.setTopbar(WORKSPACE_ID, topbarView({ title: "from-the-old-daemon" }));
    await moved().settle();

    // Assert: A PAGE THAT HAS GONE QUIET DOES NOT DRAW. A frame from the
    // workspace's old home would be a view of a workspace that has moved on.
    expect(moved().$(".topbar-title")?.textContent).toBe(drawnBefore);
    expect(moved().$(".topbar-title")?.textContent).not.toContain("from-the-old-daemon");
  });
});

describe("a live feed tail on the shared stream", () => {
  it("draws a row pushed after the page loaded", async () => {
    // Arrange: THE ORIGINAL DEFECT. The root feed's tail was the seventh
    // stream, so it queued forever and no row produced after the page loaded
    // was ever drawn.
    harness = await shared();

    // Act.
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, userPromptRow("live-after-load"));
    await harness.settle();

    // Assert.
    expect(harness.$('[data-feed-row="row-1"]')?.textContent).toContain("live-after-load");
  });
});
