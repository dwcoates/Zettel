/** What a response's bubble is drawn from. See src/feed/response-read.ts. */
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { FeedResponseRevisionSchema, FeedResponseSchema } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { readFeedResponse, readResponseRevision } from "../../src/feed/response-read.js";
import { MalformedView } from "../../src/rpc/malformed.js";
import { plainProse } from "../prose.js";
import { captureLogRecords, forwardedRecords } from "../log-capture.js";

type Result = MessageInitShape<typeof FeedResponseSchema>["result"];

const PROSE = plainProse("said");
const PACE = { minCharsPerSecond: 45, maxCharsPerSecond: 55, bankLimitMs: 1500 };

/** A response in state RESULT, read at path "R". */
const read = (result: Result, fields: Omit<MessageInitShape<typeof FeedResponseSchema>, "$typeName"> = {}) =>
  readFeedResponse(create(FeedResponseSchema, { ...fields, result }), "R");

describe("readFeedResponse", () => {
  it.each<["update" | "success"]>([["update"], ["success"]])("reads the prose of the %s arm and the pace it is revealed at", (arm) => {
    // Act
    const { prose, pace } = read({ case: arm, value: { prose: { prose: PROSE }, revealPace: PACE } });
    // Assert
    expect([prose.source?.markdown, pace]).toEqual(["said", { minCps: 45, maxCps: 55, bankLimitSeconds: 1.5 }]);
  });

  it("reads a response with no pace as drawn whole", () => {
    expect(read({ case: "update", value: { prose: { prose: PROSE } } }).pace).toBeUndefined();
  });

  it("reads the prose of a response cut short, drawn whole", () => {
    // Act
    const { prose, pace } = read({ case: "error", value: { prose: { prose: PROSE } } });
    // Assert
    expect([prose.source?.markdown, pace]).toEqual(["said", undefined]);
  });

  it("reads where its revision stands", () => {
    // Act
    const { revision } = read({ case: "success", value: { prose: { prose: PROSE } } }, { revision: { state: { case: "pending", value: {} } } });
    // Assert
    expect(revision).toEqual({ pending: true });
  });

  it.each<[string, Result, string]>([
    ["no state", { case: undefined }, "R.result"],
    ["no prose", { case: "update", value: {} }, "R.update.prose"],
    ["prose never parsed", { case: "success", value: { prose: {} } }, "R.success.prose.prose"],
    ["prose with no source", { case: "error", value: { prose: { prose: {} } } }, "ParsedProse.source"],
    ["a pace of no speed", { case: "update", value: { prose: { prose: PROSE }, revealPace: { ...PACE, minCharsPerSecond: 0 } } }, "R.update.reveal_pace.min_chars_per_second"],
  ])("refuses a response with %s, naming the field", (_what, result, path) => {
    expect(() => read(result)).toThrow(expect.objectContaining({ path }) as Error);
  });

  it("refuses a state only a newer daemon sets, naming it", () => {
    // Arrange
    const response = create(FeedResponseSchema, {});
    response.result = { case: "novel", value: {} } as unknown as typeof response.result;
    // Act / Assert
    expect(() => readFeedResponse(response, "R")).toThrow(/novel/);
  });

  it("records nothing, whether it reads or refuses", async () => {
    // Arrange
    const capture = captureLogRecords("debug");
    // Act
    read({ case: "update", value: { prose: { prose: PROSE } } });
    expect(() => read({ case: "update", value: {} })).toThrow(MalformedView);
    // Assert
    expect(await forwardedRecords(capture)).toEqual([]);
  });
});

describe("readResponseRevision", () => {
  it.each<[string, MessageInitShape<typeof FeedResponseRevisionSchema> | undefined, object]>([
    ["no revision", undefined, { pending: false }],
    ["a pending one", { state: { case: "pending", value: {} } }, { pending: true }],
    ["a failed one", { state: { case: "failed", value: { text: "overloaded" } } }, { pending: false, failed: "overloaded" }],
  ])("reads %s", (_what, init, expected) => {
    expect(readResponseRevision(init === undefined ? undefined : create(FeedResponseRevisionSchema, init), "R.revision")).toEqual(expected);
  });

  it("refuses one in no state", () => {
    expect(() => readResponseRevision(create(FeedResponseRevisionSchema, {}), "R.revision")).toThrow(MalformedView);
  });

  it("refuses a state only a newer daemon sets, naming it", () => {
    // Arrange
    const revision = create(FeedResponseRevisionSchema, {});
    revision.state = { case: "novel", value: {} } as unknown as typeof revision.state;
    // Act / Assert
    expect(() => readResponseRevision(revision, "R.revision")).toThrow(/novel/);
  });
});
