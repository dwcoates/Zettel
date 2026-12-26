import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { MergeRecordSchema } from "../../proto/gen/ts/frontend/v1/merge_record_pb";
import { liveMerge, mergeRecordWord } from "../src/merge-record.js";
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
