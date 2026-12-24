// @vitest-environment jsdom
/** What one waiting feed push may take the place of. See src/feed/feed-delivery.ts. */
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { describe, expect, it, vi } from "vitest";
import { FeedRowSchema, type FeedRow } from "../../../proto/gen/ts/frontend/v1/feed_pb";
import { WatchFeedResponseSchema, type WatchFeedResponse } from "../../../proto/gen/ts/zettel/v1/endpoint_watch_feed_pb";
import { pageDrawPace } from "../../src/draw-pace.js";
import { feedDelivery, relateFeedPushes } from "../../src/feed/feed-delivery.js";
import { orderFor, withOrder, withoutOrder } from "../feed-order.js";
import {
  agentPromptRow,
  feedId,
  heldSection,
  push,
  pushHeld,
  pushScale,
  pushSelection,
  responseRow,
  separationRow,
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

describe("relateFeedPushes", () => {
  it.each<[string, WatchFeedResponse, WatchFeedResponse]>([
    ["a growing response", push(responseRow("r1", "a")), push(responseRow("r1", "ab"))],
    ["a tool call", push(toolCallRow("t1", "running")), push(toolCallRow("t1", "returned"))],
    ["an agent's prompt", push(agentPromptRow("p1", "peer", "a")), push(agentPromptRow("p1", "peer", "a"))],
    ["a turn's end", push(turnEndedRow("e1", "turn-1")), push(turnEndedRow("e1", "turn-1"))],
  ])("supersedes %s by its newer state", (_what, waiting, arriving) => {
    expect(relateFeedPushes(waiting, arriving)).toBe("supersedes");
  });

  it("passes another row's push", () => {
    expect(relateFeedPushes(push(responseRow("r1")), push(responseRow("r2")))).toBe("passes");
  });

  it.each<[string, FeedRow, FeedRow]>([
    ["moved to another place", withOrder(responseRow("r1"), "a"), withOrder(responseRow("r1"), "b")],
    ["changed its unit", responseRow("r1"), toolCallRow("r1", "running")],
    ["changed its arm", responseRow("r1"), turnEndedRow("r1", "turn-1")],
  ])("draws every step of a row that %s", (_how, waiting, arriving) => {
    expect(relateFeedPushes(push(waiting), push(arriving))).toBe("barrier");
  });

  const upsert = push(responseRow("r1"));
  it.each<[string, WatchFeedResponse]>([
    ["a removal of the row", push(removal("r1"))],
    ["a removal of another row", push(removal("r2"))],
    ["a person's prompt", push(userPromptRow("p1", "hello"))],
    ["a separation", push(separationRow("s1"))],
    ["a selection", pushSelection({ none: "stay" })],
    ["a text scale", pushScale(1.2)],
    ["a held change", pushHeld(heldSection([]))],
    ["an image overlay", create(WatchFeedResponseSchema, { imageOverlay: {} })],
    ["a composer entry", create(WatchFeedResponseSchema, { composerEntry: {} })],
    ["a response question", create(WatchFeedResponseSchema, { responseQuestion: {} })],
    ["a response highlight", create(WatchFeedResponseSchema, { responseHighlight: {} })],
    ["a frame carrying nothing", create(WatchFeedResponseSchema, {})],
    ["a row with no place", push(withoutOrder(responseRow("r1")))],
    ["a row with an empty place", push(withOrder(responseRow("r1"), ""))],
    ["a row with no id", push(create(FeedRowSchema, { ...responseRow("r1"), id: undefined }))],
    ["a row with an empty id", push(create(FeedRowSchema, { ...responseRow("r1"), id: feedId("") }))],
    ["a row of no kind", push(rowOf("r1", { case: undefined }))],
    ["activity of no unit", push(rowOf("r1", { case: "activity", value: {} }))],
  ])("lets nothing cross %s, in either direction", (_what, frame) => {
    expect([relateFeedPushes(frame, upsert), relateFeedPushes(upsert, frame)]).toEqual(["barrier", "barrier"]);
  });
});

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
