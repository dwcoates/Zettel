// @vitest-environment jsdom
/** What one waiting feed push may take the place of. See src/feed/feed-delivery.ts. */
import { clone, create, toBinary, type MessageInitShape } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  FeedResponseSchema,
  FeedRowSchema,
  type FeedResponseProseSchema,
  type FeedResponseRevealPaceSchema,
  type FeedRow,
} from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import type { ParsedProseSchema } from "../../../../proto/gen/ts/frontend/v1/prose_pb";
import { WatchFeedResponseSchema, type WatchFeedResponse } from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_feed_pb";
import { WatchPageResponseSchema, type WatchPageResponse } from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_page_pb";
import { Zettel } from "../../../../proto/gen/ts/zettel/v1/service_pb";
import { createTicker } from "../../src/clock.js";
import { pageDrawPace } from "../../src/draw-pace.js";
import { describeFeedPush, feedDelivery, relateFeedPushes } from "../../src/feed/feed-delivery.js";
import { mountFeed } from "../../src/feed/feed.js";
import { createRowRenderers } from "../../src/feed/row-renderers.js";
import { tearDownPage } from "../../src/page-teardown.js";
import { createZettelClient } from "../../src/rpc/client.js";
import { createAppContext } from "../../src/rpc/context.js";
import { orderFor, withOrder, withoutOrder } from "../feed-order.js";
import { captureLogRecords, forwardedRecords } from "../log-capture.js";
import { fakePageSeen } from "../page-seen-fake.js";
import { settle } from "../settled.js";
import { useTreeLayout } from "../tree-layout.js";
import {
  RecordingSink,
  WORKSPACE,
  agentPromptRow,
  arrivingRow,
  feedId,
  heldSection,
  openSuccess,
  page,
  push,
  pushHeld,
  pushScale,
  pushSelection,
  responseRow,
  scrollHost,
  separationRow,
  thinkingRow,
  toolCallRow,
  turnEndedRow,
  userPromptRow,
} from "./harness.js";

/** Row ID with its ARM in place of the response it otherwise is. */
function rowOf(id: string, arm: MessageInitShape<typeof FeedRowSchema>["row"]): FeedRow {
  return create(FeedRowSchema, { id: feedId(id), order: orderFor(id), row: arm });
}

/** The removal of row ID. */
const removal = (id: string): FeedRow => rowOf(id, { case: "removed", value: {} });

/** Row ID, a response whose state is RESULT. */
const responseIn = (id: string, result: MessageInitShape<typeof FeedResponseSchema>["result"]): FeedRow =>
  rowOf(id, { case: "activity", value: { unit: { case: "response", value: { result } } } });

/** Row ID, a response still arriving whose prose is served as PROSE, revealed at PACE. */
const arrivingAs = (
  id: string,
  prose: MessageInitShape<typeof FeedResponseProseSchema> | undefined,
  revealPace?: MessageInitShape<typeof FeedResponseRevealPaceSchema>,
): FeedRow => responseIn(id, { case: "update", value: { prose, revealPace } });

/** Row ID, a response still arriving whose parsed prose holds BLOCKS. */
const arrivingBlocks = (id: string, blocks: MessageInitShape<typeof ParsedProseSchema>["blocks"]): FeedRow =>
  arrivingAs(id, { prose: { source: { markdown: "served" }, blocks } });

/** Row ID, a response still arriving with HOVER as its stamp. */
function hovered(id: string, hover: MessageInitShape<typeof FeedRowSchema>["hover"]): FeedRow {
  const row = arrivingRow(id);
  return create(FeedRowSchema, { id: row.id, order: row.order, row: row.row, hover });
}

const ROOT_NODE = { id: { index: 0 }, place: { case: "root" as const, value: {} }, label: { text: "1" } };

/** What became of a refused push and the newer one behind it: the records in order, and what was reported. */
interface Refusal {
  /** From the proof that failed to the last draw (`STEPS`). */
  readonly steps: readonly string[];
  /** The failure cards the page filed. */
  readonly filed: readonly string[];
  /** How many errors reached the window's error event, where what a paint threw goes. */
  readonly thrown: number;
}

/** THE ROW IS REFUSED: a placeholder stands for it, the feed says so, and the newer push is drawn. */
const ROW_REFUSED: Refusal = { steps: ["feed.push-unproven", "feed.row-malformed", "feed.draw-response"], filed: ["frameUndecodable"], thrown: 0 };
/** THE STAMP ALONE IS REFUSED: the row is drawn all the same. */
const STAMP_REFUSED: Refusal = { ...ROW_REFUSED, steps: [...ROW_REFUSED.steps, "feed.draw-response"] };
/** THE DRAW THREW: the stream's run ends there and the feed is drawn afresh, the newer push with it. */
const RUN_ENDED: Refusal = { steps: ["feed.push-unproven", "rpc.stream-frame-undrawable"], filed: ["frameUndrawable"], thrown: 0 };
/** THE PAINT THREW as the bubble joined the page: the error is the window's, and the stream goes on. */
const PAINT_REFUSED: Refusal = { steps: ["feed.push-unproven", "feed.draw-response", "feed.draw-response"], filed: [], thrown: 1 };

/** EVERY WAY A WAITING RESPONSE IS REFUSED BY ITS DRAW: what is wrong, the row that is, what the refusal says and what became of it. */
const REFUSED: readonly { what: string; row: (id: string) => FeedRow; says: string; refusal: Refusal }[] = [
  { what: "no prose", row: (id) => arrivingAs(id, undefined), says: "update.prose", refusal: ROW_REFUSED },
  { what: "prose never parsed", row: (id) => arrivingAs(id, {}), says: "update.prose.prose", refusal: ROW_REFUSED },
  { what: "prose with no source", row: (id) => arrivingAs(id, { prose: { blocks: [] } }), says: "ParsedProse.source", refusal: ROW_REFUSED },
  {
    what: "a reveal pace of no speed",
    row: (id) => arrivingAs(id, { prose: { source: { markdown: "a" }, blocks: [] } }, { minCharsPerSecond: 0, maxCharsPerSecond: 55, bankLimitMs: 1500 }),
    says: "min_chars_per_second",
    refusal: ROW_REFUSED,
  },
  { what: "a hover stamp with no label", row: (id) => hovered(id, {}), says: "FeedRow.hover.label", refusal: STAMP_REFUSED },
  { what: "an answer with no prompt", row: (id) => arrivingRow(id, "a", { answers: [{ label: "1" }] }), says: "FeedResponseAnswer.prompt", refusal: ROW_REFUSED },
  {
    what: "an answer whose prompt is not one token",
    row: (id) => arrivingRow(id, "a", { answers: [{ label: "1", prompt: { value: "p 1" } }] }),
    says: "is not one token",
    refusal: RUN_ENDED,
  },
  { what: "a prose block with no arm", row: (id) => arrivingBlocks(id, [{}]), says: "a prose block has no arm", refusal: RUN_ENDED },
  {
    what: "a malformed tree",
    row: (id) => arrivingBlocks(id, [{ block: { case: "tree", value: { nodes: [ROOT_NODE] } } }]),
    says: "a node lacks its label or text",
    refusal: { ...PAINT_REFUSED, steps: ["feed.push-unproven", "feed.draw-response", "metaprompt-tree.malformed", "feed.draw-response"] },
  },
  {
    what: "a malformed run of entries",
    row: (id) => arrivingBlocks(id, [{ block: { case: "entries", value: { nodes: [ROOT_NODE] } } }]),
    says: "ProseEntryTree.nodes[0].kind",
    refusal: PAINT_REFUSED,
  },
];

/** A tree whose one line is a zero-width space, which the page may measure at no width. */
const widthless = (id: string): FeedRow =>
  arrivingBlocks(id, [{ block: { case: "tree", value: { nodes: [{ ...ROOT_NODE, text: { markdown: "\u200b" } }] } } }]);

describe("relateFeedPushes", () => {
  it.each<[string, FeedRow, FeedRow]>([
    ["an arriving response", arrivingRow("r1", "a"), arrivingRow("r1", "ab")],
    ["an arriving thought", arrivingRow("r1", "a", { thinking: true }), arrivingRow("r1", "ab", { thinking: true })],
    ["an arriving response that settled", arrivingRow("r1", "a"), responseRow("r1", "ab")],
    ["an arriving response that was cut short", arrivingRow("r1", "a"), responseIn("r1", { case: "error", value: {} })],
  ])("supersedes %s by its newer state", (_what, waiting, arriving) => {
    expect(relateFeedPushes(push(waiting), push(arriving))).toBe("supersedes");
  });

  it("passes another row's push", () => {
    expect(relateFeedPushes(push(arrivingRow("r1")), push(arrivingRow("r2")))).toBe("passes");
  });

  it.each<[string, FeedRow, FeedRow]>([
    ["moved to another place", withOrder(arrivingRow("r1"), "a"), withOrder(arrivingRow("r1"), "b")],
    ["became a tool call", arrivingRow("r1"), toolCallRow("r1", "running")],
    ["became a turn's end", arrivingRow("r1"), turnEndedRow("r1", "turn-1")],
    ["is a settled response", responseRow("r1", "a"), responseRow("r1", "ab")],
    ["is a response cut short", responseIn("r1", { case: "error", value: { prose: { prose: { source: {} } } } }), arrivingRow("r1")],
    ["is a response under revision", arrivingRow("r1", "a", { revision: { state: { case: "pending", value: {} } } }), arrivingRow("r1", "ab")],
    ["is a tool call", toolCallRow("t1", "running"), toolCallRow("t1", "returned")],
    ["is an agent's prompt", agentPromptRow("p1", "peer", "a"), agentPromptRow("p1", "peer", "a")],
    ["is a person's prompt", userPromptRow("p1", "a"), userPromptRow("p1", "a")],
    ["is a turn's end", turnEndedRow("e1", "turn-1"), turnEndedRow("e1", "turn-1")],
    ["is a separation", separationRow("s1"), separationRow("s1")],
  ])("draws every step of a row that %s", (_how, waiting, arriving) => {
    expect(relateFeedPushes(push(waiting), push(arriving))).toBe("barrier");
  });

  const upsert = push(arrivingRow("r1"));
  it.each<[string, WatchFeedResponse]>([
    ["a removal of the row", push(removal("r1"))],
    ["a removal of another row", push(removal("r2"))],
    ["a tool call", push(toolCallRow("t1", "running"))],
    ["an agent's prompt", push(agentPromptRow("p1", "peer", "a"))],
    ["a person's prompt", push(userPromptRow("p1", "hello"))],
    ["a turn's end", push(turnEndedRow("e1", "turn-1"))],
    ["a separation", push(separationRow("s1"))],
    ["a vendor's notice", push(arrivingRow("r1", "a", { notice: {} }))],
    ["a selection", pushSelection({ none: "stay" })],
    ["a text scale", pushScale(1.2)],
    ["a held change", pushHeld(heldSection([]))],
    ["a frame carrying nothing", create(WatchFeedResponseSchema, {})],
    ["a row with no place", push(withoutOrder(arrivingRow("r1")))],
    ["a row with an empty place", push(withOrder(arrivingRow("r1"), ""))],
    ["a row with no id", push(create(FeedRowSchema, { ...arrivingRow("r1"), id: undefined }))],
    ["a row with an empty id", push(create(FeedRowSchema, { ...arrivingRow("r1"), id: feedId("") }))],
    ["a row of no kind", push(rowOf("r1", { case: undefined }))],
    ["activity of no unit", push(rowOf("r1", { case: "activity", value: {} }))],
    ["a response in no state", push(responseIn("r1", { case: undefined }))],
  ])("lets nothing cross %s, in either direction", (_what, frame) => {
    expect([relateFeedPushes(frame, upsert), relateFeedPushes(upsert, frame)]).toEqual(["barrier", "barrier"]);
  });

  it.each(WatchFeedResponseSchema.fields.map((field) => field.localName).filter((name) => name !== "row"))(
    "lets nothing cross a push that carries %s beside its row, in either direction",
    (name) => {
      // Arrange
      const both = create(WatchFeedResponseSchema, { row: arrivingRow("r1"), [name]: {} });
      // Act / Assert
      expect([relateFeedPushes(both, upsert), relateFeedPushes(upsert, both)]).toEqual(["barrier", "barrier"]);
    },
  );

  it.each([...REFUSED, { what: "a tree that may draw no width", row: widthless, says: "may measure no width" }])(
    "keeps a waiting response with $what, noting why at debug",
    async ({ row, says }) => {
      // Arrange
      const capture = captureLogRecords("debug");
      // Act
      const relation = relateFeedPushes(push(row("r1")), push(arrivingRow("r1", "ab")));
      // Assert
      const records = await forwardedRecords(capture);
      expect(relation).toBe("barrier");
      expect(records.map((record) => [record.operation, record.level.case, record.context?.row])).toEqual([["feed.push-unproven", "debug", "r1"]]);
      expect(records[0].context).toMatchObject({ cause: expect.stringContaining(says) as string });
    },
  );

  it("keeps a waiting response its draw would refuse from another row's push too", () => {
    expect(relateFeedPushes(push(REFUSED[0].row("r1")), push(arrivingRow("r2")))).toBe("barrier");
  });

  it("replaces a good waiting response by a malformed newer one, which is then drawn and refused", () => {
    expect(relateFeedPushes(push(arrivingRow("r1")), push(REFUSED[0].row("r1")))).toBe("supersedes");
  });

  it("proves a waiting push once, however many newer ones ask", async () => {
    // Arrange
    const capture = captureLogRecords("debug");
    const waiting = push(REFUSED[0].row("r1"));
    // Act
    const relations = ["a", "ab", "abc"].map((text) => relateFeedPushes(waiting, push(arrivingRow("r1", text))));
    // Assert
    expect(relations).toEqual(["barrier", "barrier", "barrier"]);
    expect(await forwardedRecords(capture)).toHaveLength(1);
  });

  it("reads a proven push no second time", () => {
    // Arrange: a stamp that counts how often it is read.
    const waiting = push(hovered("r1", { label: { text: "Response" } }));
    const row = waiting.row as FeedRow;
    const { hover } = row;
    const read = vi.fn(() => hover);
    Object.defineProperty(row, "hover", { get: read });
    relateFeedPushes(waiting, push(arrivingRow("r1", "a")));
    const once = read.mock.calls.length;
    // Act
    const relation = relateFeedPushes(waiting, push(arrivingRow("r1", "ab")));
    // Assert
    expect([relation, once > 0, read.mock.calls.length]).toEqual(["supersedes", true, once]);
  });
});

/** A mounted root feed on the real page mux, with the pushes a test puts on its wire. */
async function mountedFeed() {
  const outbound: WatchPageResponse[] = [];
  let wake = (): void => undefined;
  let subscription = "";
  const transport = createRouterTransport(({ service }) => {
    service(Zettel, {
      watchPage: async function* () {
        yield create(WatchPageResponseSchema, {
          frame: { case: "attached", value: { webappBuild: "test", attachment: { instance: "daemon", sequence: 1n } } },
        });
        for (;;) {
          while (outbound.length > 0) yield outbound.shift() as WatchPageResponse;
          await new Promise<void>((resolve) => {
            wake = resolve;
          });
        }
      },
      subscribePage: (req) => {
        if (req.request.case === "feed") subscription = req.subscription;
        return { result: { case: "success" as const, value: { outcome: { case: "subscribed" as const, value: {} } } } };
      },
      openFeed: () => openSuccess(page([]), "tok:root"),
    });
  });
  const sink = new RecordingSink();
  const superseded = vi.fn();
  const ctx = createAppContext({
    webappBuild: "test",
    client: createZettelClient(transport),
    workspace: WORKSPACE,
    ticker: createTicker(1000),
    failures: sink,
    seen: fakePageSeen(),
    composerEnabled: false,
    page: "page",
    costs: { record: () => undefined, superseded, flush: () => undefined, dispose: () => undefined },
  });
  mountFeed(scrollHost().host, ctx, { renderers: createRowRenderers(ctx) });
  await settle();
  return {
    ctx,
    sink,
    superseded,
    /** Put ROWS on the wire at once, and let them reach the feed's queue. */
    async send(...rows: FeedRow[]): Promise<void> {
      for (const row of rows) {
        const value = clone(WatchFeedResponseSchema, push(row));
        outbound.push(create(WatchPageResponseSchema, { frame: { case: "push", value: { subscription, payload: { case: "feed", value } } } }));
      }
      wake();
      await settle();
    },
    /** Let the page's next frames come, so all that waits is drawn. */
    async frames(): Promise<void> {
      for (let i = 0; i < 5; i += 1) {
        vi.advanceTimersToNextFrame();
        await settle();
      }
    },
  };
}

describe("a push its draw refuses, with a newer one of its row waiting behind it", () => {
  useTreeLayout();
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    tearDownPage();
    vi.useRealTimers();
  });

  /** Every error that reached the window, kept from jsdom's own console. */
  let thrown: ErrorEvent[];
  const keep = (event: ErrorEvent): void => {
    event.preventDefault();
    thrown.push(event);
  };
  beforeEach(() => {
    thrown = [];
    window.addEventListener("error", keep);
  });
  afterEach(() => {
    window.removeEventListener("error", keep);
  });

  it.each(REFUSED)("is drawn and refused, reported once, before the newer one: $what", async ({ row, refusal }) => {
    // Arrange: the first push opens the turn, so the next two wait together.
    const feed = await mountedFeed();
    await feed.send(arrivingRow("opening"));
    const capture = captureLogRecords("debug");
    // Act
    await feed.send(row("r1"), arrivingRow("r1", "the newer text"));
    await feed.frames();
    // Assert
    const steps = (await forwardedRecords(capture)).map((record) => record.operation).filter((operation) => STEPS.has(operation));
    expect({ steps, filed: feed.sink.reported, thrown: thrown.length }).toEqual(refusal);
    expect(feed.superseded).not.toHaveBeenCalled();
    feed.ctx.quiesce();
  });

  it("is not kept from being replaced when its draw refuses nothing", async () => {
    // Arrange
    const feed = await mountedFeed();
    await feed.send(arrivingRow("opening"));
    // Act
    await feed.send(arrivingRow("r1", "older text"), arrivingRow("r1", "the newer text"));
    await feed.frames();
    // Assert
    expect(feed.superseded).toHaveBeenCalledTimes(1);
    expect([document.querySelector('[data-feed-row="r1"]')?.textContent, feed.sink.reported]).toEqual([expect.stringContaining("the newer text"), []]);
    feed.ctx.quiesce();
  });
});

/** The records that say what became of a push: kept, refused, or drawn. */
const STEPS: ReadonlySet<string> = new Set([
  "feed.push-unproven",
  "feed.row-malformed",
  "rpc.stream-frame-undrawable",
  "rpc.stream-frame-undecodable",
  "metaprompt-tree.malformed",
  "feed.draw-response",
]);

describe("feedDelivery", () => {
  it("counts a superseded push against the feed's stream", () => {
    // Arrange
    const noteStreamSuperseded = vi.fn();
    // Act
    feedDelivery({ noteStreamSuperseded }).superseded();
    // Assert
    expect(noteStreamSuperseded).toHaveBeenCalledExactlyOnceWith("WatchFeed");
  });

  it("counts nothing on a page with no meter", () => {
    expect(() => feedDelivery({}).superseded()).not.toThrow();
  });

  it.each<[string, WatchFeedResponse, boolean]>([
    ["a person's prompt", push(userPromptRow("p1", "hello")), true],
    ["the end of a turn", push(turnEndedRow("e1", "t1")), true],
    ["a response", push(responseRow("r1")), false],
    ["a frame carrying no row", pushScale(1), true],
  ])("says whether %s ends an unshown page's rest", (_what, frame, urgent) => {
    expect(feedDelivery({}).urgent(frame)).toBe(urgent);
  });

  it("draws on the page's own pace", () => {
    expect(feedDelivery({}).pace).toBe(pageDrawPace());
  });
});

describe("describeFeedPush", () => {
  it.each<[string, WatchFeedResponse, string]>([
    ["an answer", push(responseRow("r1")), "activity.response"],
    ["a thought, which the wire carries as a response", push(thinkingRow("k1")), "activity.thinking"],
    ["a tool call", push(toolCallRow("c1", "running")), "activity.simpleToolCall"],
    ["an activity of no kind", push(rowOf("a1", { case: "activity", value: {} })), "activity.unset"],
    ["a row that is no activity", push(userPromptRow("p1", "hello")), "userPrompt"],
    ["a row of no kind", push(rowOf("n1", { case: undefined })), "unset"],
    ["a frame carrying no row", pushScale(1), "feedTextScale"],
    ["a frame carrying nothing", create(WatchFeedResponseSchema, {}), "none"],
  ])("names %s by its kind", (_what, frame, kind) => {
    expect(describeFeedPush(frame).kind).toBe(kind);
  });

  it("says how large the push was on the wire, and none of its text", () => {
    const frame = push(responseRow("r1", "a word nobody may read"));
    expect(describeFeedPush(frame)).toEqual({ kind: "activity.response", bytes: toBinary(WatchFeedResponseSchema, frame).byteLength });
  });
});
