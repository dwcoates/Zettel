/**
 * THE PAGE THE WEBKIT FEED-BURST TEST DRIVES (feed-burst.webkit.test.ts).
 *
 * Bundled by that test into one script and run in headless WebKit, over the
 * REAL stylesheet, the REAL page stream mux, the REAL feed and its real cards.
 * Only the daemon is scripted: it serves an empty root feed, then sends one
 * response growing by a fragment a push, every push already on the wire, or a
 * turn's rows while the page is not shown.
 *
 * WHAT IT MEASURES: how long the page's main thread went without starting a
 * new task, which is how long it could neither paint nor take input.
 */
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { FeedHeldSchema } from "../../../../proto/gen/ts/frontend/v1/feed_held_pb";
import { FeedPageSchema, FeedRowSchema, type FeedPage, type FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { WorkspaceRefSchema } from "../../../../proto/gen/ts/workspace/v1/workspace_pb";
import { WatchPageResponseSchema, type WatchPageResponse } from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_page_pb";
import { Zettel } from "../../../../proto/gen/ts/zettel/v1/service_pb";
import { unparsedProse } from "../../src/bubble/body.js";
import { createTicker } from "../../src/clock.js";
import { FRAME_FALLBACK_MS, nextTask, pageDrawPace } from "../../src/draw-pace.js";
import { mountFeed } from "../../src/feed/feed.js";
import { createRowRenderers } from "../../src/feed/row-renderers.js";
import { pagePresence } from "../../src/presence.js";
import { createZettelClient } from "../../src/rpc/client.js";
import { createAppContext } from "../../src/rpc/context.js";
import { fakePageSeen } from "../page-seen-fake";
import { installPageLogger } from "./page-log";

/** What one burst cost the page. */
export interface BurstResult {
  /** How many pushes were drawn, and how many were replaced by a newer one undrawn. */
  draws: number;
  superseded: number;
  /** The drawing's whole main-thread time, in ms. */
  drawMs: number;
  /** The longest the main thread went without starting a task, in ms. */
  longestBlockMs: number;
  /** Whether the row ended in the newest state. */
  endsNewest: boolean;
}

/** What showing a page that missed part of a turn cost. */
export interface ShowResult {
  /** From the show to its first frame painted, and the turn's rows drawn by then. */
  firstFrameMs: number;
  firstFrameDraws: number;
  /** From the show to the last missed row drawn, and every row of the turn drawn. */
  caughtUpMs: number;
  draws: number;
  /** All of the page's drawing, in ms. */
  drawMs: number;
  /** The longest the main thread went without starting a task, in ms. */
  longestBlockMs: number;
  /** Every record the page wrote. */
  records: string[];
}

/** Where the view stood at the first frame of a show, and some frames later. */
export interface EndedShowResult {
  first: number;
  later: number;
  /** Whether the feed is longer than its view, so it could have moved. */
  scrolled: boolean;
  records: string[];
}

declare global {
  interface Window {
    feedBurst: {
      /** PUSHES pushes of one growing response, on a shown page. */
      run(pushes: number): Promise<BurstResult>;
      /** Show a page on which ROWS rows of a running turn wait. */
      show(rows: number): Promise<ShowResult>;
      /** Show a page that missed a turn of ROWS rows, now over. */
      showEnded(rows: number): Promise<EndedShowResult>;
    };
  }
}

const written = installPageLogger("feed-burst", "info");
document.body.innerHTML = `
  <div id="main-col" style="height:100vh">
    <div id="feed-scroll" class="scroll-zone"><main id="feed"></main></div>
  </div>`;

let subscription = "";
let feedTailed: () => void = () => undefined;
const tailed = new Promise<void>((resolve) => {
  feedTailed = resolve;
});
const outbound: WatchPageResponse[] = [];
let wake: () => void = () => undefined;

/** The feed's one daemon page, which holds no row: every row here is pushed. */
const emptyPage = (): FeedPage =>
  create(FeedPageSchema, { result: { case: "success", value: { edge: { case: "atStart", value: {} }, breadcrumbs: {} } } });

const transport = createRouterTransport(({ service }) => {
  service(Zettel, {
    watchPage: async function* () {
      yield create(WatchPageResponseSchema, {
        frame: { case: "attached", value: { webappBuild: "webkit", attachment: { instance: "daemon", sequence: 1n } } },
      });
      for (;;) {
        while (outbound.length > 0) yield outbound.shift() as WatchPageResponse;
        await new Promise<void>((resolve) => {
          wake = resolve;
        });
      }
    },
    subscribePage: (req) => {
      if (req.request.case === "feed") {
        subscription = req.subscription;
        feedTailed();
      }
      return { result: { case: "success" as const, value: { outcome: { case: "subscribed" as const, value: {} } } } };
    },
    // A page asks for its newest page again when it is hidden (feed-view.ts, freeBelowNewestPage).
    getFeedPage: () => ({ result: { case: "success" as const, value: emptyPage() } }),
    openFeed: () => ({
      result: {
        case: "success" as const,
        value: {
          page: emptyPage(),
          watch: { value: "tok" },
          held: create(FeedHeldSchema, {}),
        },
      },
    }),
  });
});

let draws = 0;
let superseded = 0;
let drawMs = 0;
const ctx = createAppContext({
  webappBuild: "webkit",
  client: createZettelClient(transport),
  workspace: create(WorkspaceRefSchema, { id: "ws", dir: "/w" }),
  ticker: createTicker(1000),
  failures: {
    report: (kind) => {
      throw new Error(`the page filed ${kind.kind.case ?? "a failure"}`);
    },
    retract: () => undefined,
  },
  seen: fakePageSeen(),
  composerEnabled: false,
  page: "page",
  costs: {
    record: (stream, ms) => {
      if (stream !== "WatchFeed") return;
      draws += 1;
      drawMs += ms;
    },
    superseded: () => {
      superseded += 1;
    },
    flush: () => undefined,
    dispose: () => undefined,
  },
});
mountFeed(document.getElementById("feed") as HTMLElement, ctx, { renderers: createRowRenderers(ctx) });

/** The response after N fragments: a paragraph of prose every tenth. */
function grown(n: number): string {
  let text = "";
  for (let i = 0; i < n; i += 1) text += i % 10 === 9 ? `fragment ${i} ends here.\n\n` : `fragment ${i} says **something** more, `;
  return text;
}

/** The first LENGTH fragments of a response still arriving, on row ID at ORDER. */
function response(id: string, order: string, length: number): FeedRow {
  const prose = { prose: unparsedProse(grown(length)) };
  return create(FeedRowSchema, {
    id: { value: id },
    order: { key: order },
    row: { case: "activity", value: { unit: { case: "response", value: { result: { case: "update", value: { prose } } } } } },
  });
}

/** The end of the turn, on its row at ORDER. */
function turnEnded(order: string): FeedRow {
  return create(FeedRowSchema, {
    id: { value: "turn-end" },
    order: { key: order },
    row: { case: "turnEnded", value: { endedAtMs: 0n, outcome: { case: "concluded", value: {} } } },
  });
}

/** Put ROWS on the wire all at once. */
function send(rows: readonly FeedRow[]): void {
  for (const row of rows) {
    outbound.push(create(WatchPageResponseSchema, { frame: { case: "push", value: { subscription, payload: { case: "feed", value: { row } } } } }));
  }
  wake();
}

const animationFrame = (): Promise<void> => new Promise((resolve) => requestAnimationFrame(() => resolve()));
const task = (): Promise<void> => new Promise((resolve) => nextTask(resolve));
/** Resolve once the next frame has painted. */
const framePainted = async (): Promise<void> => {
  await animationFrame();
  await task();
};

/** Watch the main thread; answers how long it went without starting a task, in ms. */
function watchBlocks(): () => number {
  let longest = 0;
  let last = performance.now();
  let watching = true;
  const beat = (): void => {
    const now = performance.now();
    longest = Math.max(longest, now - last);
    last = now;
    if (watching) nextTask(beat);
  };
  nextTask(beat);
  return () => {
    watching = false;
    return longest;
  };
}

/**
 * Send TURN to the page while it is not shown, and wait until all of it is
 * there. Answers how many rows had been drawn before it: a turn of many rows
 * does not rest (src/draw-pace.ts), so some of it may be drawn already.
 */
async function missed(turn: readonly FeedRow[]): Promise<number> {
  await tailed;
  // THE REST NEVER ENDS BY ITSELF HERE, however slowly a loaded host gets the
  // turn to the page, so nothing here waits on a clock.
  const setTimer = globalThis.setTimeout.bind(globalThis);
  globalThis.setTimeout = ((fn: () => void, ms = 0) => (ms > FRAME_FALLBACK_MS ? 0 : setTimer(fn, ms))) as typeof setTimeout;
  pagePresence().setShown(false);
  // The first push is drawn at once, so the rest of the turn waits.
  send([response("before", "a", 1)]);
  while (draws < 1) await task();
  const before = draws;
  // THE LAST ROW TWICE: replacing the first of the two says every row is there.
  send([...turn, turn[turn.length - 1]]);
  while (superseded < 1) await task();
  return before;
}

/** COUNT responses, each a row of its own, in feed order. */
const responses = (count: number): FeedRow[] =>
  Array.from({ length: count }, (_, i) => response(`r${i}`, `b${String(i).padStart(4, "0")}`, 10));

window.feedBurst = {
  async run(pushes) {
    await tailed;
    const rows = Array.from({ length: pushes }, (_, i) => response("r1", "a", i + 1));
    const blocked = watchBlocks();
    send(rows);
    while (draws + superseded < pushes) await animationFrame();
    // One more task, so the block the last draw made is counted.
    await task();
    const text = document.querySelector('[data-feed-row="r1"]')?.textContent ?? "";
    return { draws, superseded, drawMs, longestBlockMs: blocked(), endsNewest: text.includes(`fragment ${pushes - 1} `) };
  },
  async show(rows) {
    const before = await missed(responses(rows));
    const blocked = watchBlocks();
    const shownAt = performance.now();
    pagePresence().setShown(true);
    await framePainted();
    const firstFrame = { firstFrameMs: performance.now() - shownAt, firstFrameDraws: draws - before };
    await pageDrawPace().caughtUp();
    const caughtUpMs = performance.now() - shownAt;
    await task();
    return { ...firstFrame, caughtUpMs, draws: draws - before, drawMs, longestBlockMs: blocked(), records: written() };
  },
  async showEnded(rows) {
    await missed(responses(rows));
    send([turnEnded("c")]);
    while (pageDrawPace().behind() || document.querySelector('[data-feed-row="turn-end"]') === null) await task();
    const scroll = document.getElementById("feed-scroll") as HTMLElement;
    pagePresence().setShown(true);
    await framePainted();
    const first = scroll.scrollTop;
    for (let i = 0; i < 5; i += 1) await framePainted();
    return { first, later: scroll.scrollTop, scrolled: scroll.scrollHeight > scroll.clientHeight, records: written() };
  },
};
