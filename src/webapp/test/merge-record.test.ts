// @vitest-environment jsdom
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { MergeRecordSchema } from "../../../proto/gen/ts/frontend/v1/merge_record_pb";
import { MERGE_STALE_ATTRIBUTE, liveMerge, markMergeStatusStale, mergeRecordWord } from "../src/merge-record.js";
import { clearClientFailures, reportClientFailure } from "../src/rpc/link.js";
import { MalformedView } from "../src/rpc/malformed.js";
import { mergeRecordInit } from "./merge-record-init.js";

const record = (...args: Parameters<typeof mergeRecordInit>) => create(MergeRecordSchema, mergeRecordInit(...args));

describe("liveMerge", () => {
  it.each([
    ["a live merge's word", record("testing"), { word: "testing", paused: false }],
    ["a paused one keeps its word, marked", record("fixing tests", { paused: true }), { word: "fixing tests", paused: true }],
    ["an ended merge is not live", record("merged", { ended: "merged" }), undefined],
    ["no record is no merge", undefined, undefined],
  ])("%s", (_name, r, want) => {
    expect(liveMerge(r, "R")).toEqual(want);
  });
});

describe("mergeRecordWord", () => {
  it("refuses a record with no word", () => {
    expect(() => mergeRecordWord(create(MergeRecordSchema, {}), "R")).toThrow(MalformedView);
  });
});

describe("markMergeStatusStale", () => {
  it("marks the root while a call to the daemon stands failed, and no longer once one succeeds", () => {
    // Arrange
    const root = document.createElement("div");
    const dispose = markMergeStatusStale(root);
    const before = root.hasAttribute(MERGE_STALE_ATTRIBUTE);

    // Act
    reportClientFailure("unsubscribe_failed", "lost");
    const during = root.hasAttribute(MERGE_STALE_ATTRIBUTE);
    clearClientFailures();
    dispose();

    // Assert
    expect([before, during, root.hasAttribute(MERGE_STALE_ATTRIBUTE)]).toEqual([false, true, false]);
  });
});
