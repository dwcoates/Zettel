import { describe, expect, it } from "vitest";
import {
  discardMergeRefusal,
  requeueMergeRefusal,
  updateMergeQueueRefusal,
} from "../../src/rpc/merge-queue-refusal.js";
import { MalformedView } from "../../src/rpc/malformed.js";

describe("updateMergeQueueRefusal", () => {
  it.each([
    { arm: "noSuchQueuedMerge", want: "this merge is no longer waiting on the queue" },
    { arm: "notPaused", want: "the queue is no longer paused" },
    { arm: "unknownRepository", want: "the daemon no longer has that repository" },
  ])("words $arm", ({ arm, want }) => {
    expect(updateMergeQueueRefusal({ case: arm, value: {} })).toBe(want);
  });

  it("refuses an arm this build has no sentence for as a malformed view", () => {
    expect(() => updateMergeQueueRefusal({ case: "aNewerArm", value: {} })).toThrow(MalformedView);
  });
});

describe("requeueMergeRefusal", () => {
  it.each([
    { arm: "unknownMerge", value: {}, want: "this merge no longer holds a request" },
    { arm: "stillQueued", value: {}, want: "this merge is back in line already" },
    { arm: "branchGone", value: { branch: "fix" }, want: "its branch fix is gone; discard it" },
    { arm: "alreadyLanded", value: {}, want: "this merge has landed" },
    { arm: "versionIncrementRequired", value: {}, want: "this merge needs a changelog line; finish its workspace again with -changelog-line" },
    { arm: "versionIncrementUnexpected", value: {}, want: "this merge gives a changelog line or major version it does not need" },
    { arm: "versionAlreadyRecorded", value: {}, want: "this merge keeps the version increment it was asked for" },
    { arm: "placementBehindNotInLine", value: {}, want: "the merge it was placed behind is not in line" },
    { arm: "workspaceFinished", value: {}, want: "this merge's workspace is finished" },
    { arm: "notInCatalog", value: {}, want: "that model is not in this login's catalog" },
    { arm: "coldGated", value: {}, want: "this merge's workspace is parked at its cold gate; answer the gate first" },
    { arm: "ambiguousName", value: { merges: 2 }, want: "2 merges off the queues share this name" },
  ])("words $arm", ({ arm, value, want }) => {
    expect(requeueMergeRefusal({ case: arm, value })).toBe(want);
  });

  it("refuses an arm this build has no sentence for as a malformed view", () => {
    expect(() => requeueMergeRefusal({ case: "aNewerArm", value: {} })).toThrow(MalformedView);
  });
});

describe("discardMergeRefusal", () => {
  it.each([
    { arm: "unknownMerge", value: {}, want: "this merge no longer holds a request" },
    { arm: "stillQueued", value: {}, want: "this merge is back in line; take it off the queue first" },
    { arm: "ambiguousName", value: { merges: 2 }, want: "2 merges off the queues share this name" },
  ])("words $arm", ({ arm, value, want }) => {
    expect(discardMergeRefusal({ case: arm, value })).toBe(want);
  });

  it("refuses an arm this build has no sentence for as a malformed view", () => {
    expect(() => discardMergeRefusal({ case: "aNewerArm", value: {} })).toThrow(MalformedView);
  });
});
