/**
 * THE PAGE THE WEBKIT STAYS-AT-BOTTOM TEST DRIVES (stays-at-bottom.webkit.test.ts).
 *
 * The REAL stylesheet, page stream mux, feed, cards and scroll owner; only the
 * daemon is scripted. A new kind of content joins `REDRAWS`, and the test reads
 * the table from here, so it is held to the same rule as every other.
 */
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { FeedHeldSchema } from "../../../../proto/gen/ts/frontend/v1/feed_held_pb";
import { FeedPageSchema, FeedRowSchema, type FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { WorkspaceRefSchema } from "../../../../proto/gen/ts/workspace/v1/workspace_pb";
import { WatchPageResponseSchema, type WatchPageResponse } from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_page_pb";
import { Zettel } from "../../../../proto/gen/ts/zettel/v1/service_pb";
import { unparsedProse } from "../../src/bubble/body.js";
import { createTicker } from "../../src/clock.js";
import { mountFeed } from "../../src/feed/feed.js";
import { createRowRenderers } from "../../src/feed/row-renderers.js";
import { createZettelClient } from "../../src/rpc/client.js";
import { createAppContext } from "../../src/rpc/context.js";
import { fakePageSeen } from "../page-seen-fake";
import { installPageLogger } from "./page-log";

const moves: string[] = [];
installPageLogger("stays-at-bottom", "info", (r) => {
  if (r.operation === "scroll.feed-moved-uncaused" || r.operation === "scroll.follow-ended") moves.push(r.operation);
});
document.body.innerHTML = `
  <div id="main-col" style="height:100vh">
    <div id="feed-scroll" class="scroll-zone"><main id="feed"></main></div>
  </div>`;
const box = document.getElementById("feed-scroll") as HTMLElement;
let subscription = "";
let tailedResolve: () => void = () => undefined;
const tailed = new Promise<void>((r) => (tailedResolve = r));
const outbound: WatchPageResponse[] = [];
let wake: () => void = () => undefined;

const long = (n: number) => `$ cd /some/really/long/path && grep -n something ${"x".repeat(200)} ${n}`;
/** The daemon retiring the row ID. */
function removed(id: string): FeedRow {
  return create(FeedRowSchema, { id: { value: id }, order: { key: `a${id.slice(1).padStart(4, "0")}` }, row: { case: "removed", value: {} } });
}
function bash(i: number, state: "running" | "returned", beat = 0): FeedRow {
  return create(FeedRowSchema, {
    id: { value: `t${i}` },
    order: { key: `b${String(i).padStart(4, "0")}` },
    turn: { value: "turn1" },
    row: { case: "activity", value: { unit: { case: "simpleToolCall", value: {
      name: { text: "Bash" }, input: { text: long(i) },
      clock: { startedAtMs: BigInt(Date.now() - 1000), span: state === "running" ? { case: "running", value: {} } : { case: "stopped", value: { endedAtMs: BigInt(Date.now()) } } },
      outcome: state === "running" ? { case: "running", value: { lastProgress: { atMs: BigInt(beat) } } }
        : { case: "returned", value: { verdict: { case: "succeeded", value: {} }, form: { case: "text", value: { text: "ok\n".repeat(30) } } } },
    } } } },
  });
}
function response(i: number, text: string): FeedRow {
  return create(FeedRowSchema, {
    id: { value: `r${i}` }, order: { key: `a${String(i).padStart(4, "0")}` },
    row: { case: "activity", value: { unit: { case: "response", value: { result: { case: "update", value: { prose: { prose: unparsedProse(text) } } } } } } },
  });
}
const initial = [...Array.from({ length: 30 }, (_, i) => response(i, `paragraph ${i} ${"word ".repeat(60)}`)), bash(0, "returned"), bash(1, "returned"), bash(2, "running")];

const transport = createRouterTransport(({ service }) => {
  service(Zettel, {
    watchPage: async function* () {
      yield create(WatchPageResponseSchema, { frame: { case: "attached", value: { webappBuild: "webkit", attachment: { instance: "daemon", sequence: 1n } } } });
      for (;;) {
        while (outbound.length > 0) yield outbound.shift() as WatchPageResponse;
        await new Promise<void>((r) => (wake = r));
      }
    },
    subscribePage: (req) => {
      if (req.request.case === "feed") { subscription = req.subscription; tailedResolve(); }
      return { result: { case: "success" as const, value: { outcome: { case: "subscribed" as const, value: {} } } } };
    },
    openFeed: () => ({ result: { case: "success" as const, value: {
      page: create(FeedPageSchema, { result: { case: "success", value: { rows: initial, edge: { case: "atStart", value: {} }, breadcrumbs: {} } } }),
      watch: { value: "tok" }, held: create(FeedHeldSchema, {}),
    } } }),
  });
});
const ctx = createAppContext({
  webappBuild: "webkit", client: createZettelClient(transport),
  workspace: create(WorkspaceRefSchema, { id: "ws", dir: "/w" }), ticker: createTicker(1000),
  failures: { report: (k) => { throw new Error(`filed ${k.kind.case}`); }, retract: () => undefined },
  seen: fakePageSeen(), composerEnabled: false, page: "page",
  costs: { record: () => undefined, superseded: () => undefined, flush: () => undefined, dispose: () => undefined },
});
mountFeed(document.getElementById("feed") as HTMLElement, ctx, { renderers: createRowRenderers(ctx) });

/**
 * Every way content at the feed's bottom redraws, growing and shrinking, in the
 * order they are driven: each builds on the rows the ones before it left.
 */
const REDRAWS: Array<[string, () => void]> = [
  ["a running tool call beats", () => push(bash(2, "running", 5))],
  ["a tool call returns", () => push(bash(2, "returned"))],
  ["a tool group gains a member", () => push(bash(3, "running", 1))],
  ["a tool group gains another", () => push(bash(4, "running", 1))],
  ["a response arrives", () => push(response(40, "a longer answer ".repeat(40)))],
  ["a response shrinks", () => push(response(40, "short"))],
  ["a lone tool card arrives", () => push(bash(50, "running", 1))],
  ["a lone tool card becomes a group", () => push(bash(51, "running", 1))],
  ["a row leaves", () => push(removed("r40"))],
  [
    "content is taken away, read and given back",
    () => {
      const rows = box.querySelector(".feed-rows") as HTMLElement;
      const last = rows.lastElementChild as HTMLElement;
      last.remove();
      // The read that clamps a box with nothing holding it.
      void box.scrollTop;
      rows.append(last);
    },
  ],
];

/** Old input that moved nothing, as left behind by a click, a key or a wheel. */
const OLD_INPUTS: Record<string, () => void> = {
  click: () => {
    box.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    box.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
  },
  key: () => void box.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true })),
  // Down at the bottom, where it has nowhere to go.
  wheel: () => void box.dispatchEvent(new WheelEvent("wheel", { deltaY: 40, bubbles: true })),
};

function push(row: FeedRow): void {
  outbound.push(create(WatchPageResponseSchema, { frame: { case: "push", value: { subscription, payload: { case: "feed", value: { row } } } } }));
  wake();
}

const frame = () => new Promise<void>((r) => requestAnimationFrame(() => setTimeout(r, 0)));
const settle = async () => {
  for (let i = 0; i < 6; i++) await frame();
};
const gap = (): number => Math.round(box.scrollHeight - box.scrollTop - box.clientHeight);

/** What one redraw did to the view. */
export interface Redrawn {
  name: string;
  /** How far the view stood above the bottom once it settled. */
  gap: number;
  /** Where the box stood before and after. */
  before: number;
  after: number;
  /** The uncaused moves and ended follows it recorded. */
  moves: string[];
}

export interface StaysAtBottomPage {
  ready(): Promise<void>;
  /** Drive every redraw, each after the old input KIND, or none. */
  redrawAll(kind: string | null): Promise<Redrawn[]>;
  view(): { gap: number; top: number };
  /** Resolve once the box has stood at one position for several frames: a smooth scroll is over. */
  still(): Promise<void>;
}

declare global {
  interface Window {
    staysAtBottom: StaysAtBottomPage;
  }
}

window.staysAtBottom = {
  async ready() {
    await tailed;
    await settle();
    box.tabIndex = 0;
  },
  async redrawAll(kind) {
    const out: Redrawn[] = [];
    for (const [name, redraw] of REDRAWS) {
      if (kind !== null) OLD_INPUTS[kind]();
      await settle();
      moves.length = 0;
      const before = box.scrollTop;
      redraw();
      await settle();
      out.push({ name, gap: gap(), before, after: box.scrollTop, moves: [...moves] });
    }
    return out;
  },
  view: () => ({ gap: gap(), top: box.scrollTop }),
  async still() {
    let held = 0;
    for (let last = box.scrollTop; held < 10; last = box.scrollTop) {
      await frame();
      held = box.scrollTop === last ? held + 1 : 0;
    }
  },
};
