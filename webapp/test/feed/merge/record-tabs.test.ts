import { describe, expect, it } from "vitest";
import {
  SHOWN_TABS,
  follow,
  following,
  pickStep,
  pickTab,
  standingOf,
  viewRecord,
} from "../../../src/feed/merge/record-tabs.js";
import { MalformedView } from "../../../src/rpc/malformed.js";
import { SPAN_ENDED_AT_MS, SPAN_STARTED_AT_MS, record, type RecordTabSpec, type SpanSpec } from "./record-fixtures.js";

const TABS: RecordTabSpec[] = [
  { kind: "updating", steps: [{ id: "u1", kind: "rebasing" }, { id: "u2", kind: "resolvingConflicts" }] },
  { kind: "testing", steps: [{ id: "s1", kind: "testRun" }, { id: "s2", kind: "fixing" }] },
];

const manyTabs = (count: number): RecordTabSpec[] =>
  Array.from({ length: count }, (_, i) => ({ kind: "testing" as const, steps: [{ id: `n${i + 1}`, kind: "testRun" as const }] }));

describe("viewRecord", () => {
  it("shows the last step of the last tab while following", () => {
    const seen = viewRecord(record(TABS), following());
    expect([seen.tab.id, seen.step.id, seen.pinned]).toEqual(["s1", "s2", false]);
  });

  it.each([
    { name: "draws every tab up to the limit", count: SHOWN_TABS, folded: 0, shown: SHOWN_TABS },
    { name: "folds all but one fewer than the limit past it", count: SHOWN_TABS + 1, folded: 2, shown: SHOWN_TABS - 1 },
  ])("$name", ({ count, folded, shown }) => {
    const seen = viewRecord(record(manyTabs(count)), following());
    expect([seen.folded, seen.tabs.length]).toEqual([folded, shown]);
  });

  it("refuses a record with no tabs", () => {
    expect(() => viewRecord(record([]), following())).toThrow(MalformedView);
  });
});

describe("picking", () => {
  it.each([
    { name: "an earlier tab is stayed on, at its last step", act: ["tab:u1"], want: ["u1", "u2", true] },
    { name: "the current tab follows again", act: ["tab:u1", "tab:s1"], want: ["s1", "s2", false] },
    { name: "an earlier step is stayed on", act: ["step:s1:s1"], want: ["s1", "s1", true] },
    { name: "the current step follows again", act: ["step:s1:s1", "step:s1:s2"], want: ["s1", "s2", false] },
    { name: "a tab remembers the step picked in it", act: ["step:u1:u1", "tab:s1", "tab:u1"], want: ["u1", "u1", true] },
    { name: "the control follows again", act: ["step:u1:u1", "follow"], want: ["s1", "s2", false] },
  ])("$name", ({ act, want }) => {
    const rec = record(TABS);
    const pick = following();
    for (const step of act) {
      const [verb, tab, id] = step.split(":");
      if (verb === "tab") pickTab(rec, pick, tab!);
      else if (verb === "follow") follow(rec, pick);
      else pickStep(rec, pick, rec.tabs.find((t) => t.id === tab)!, id!);
    }
    const seen = viewRecord(rec, pick);
    expect([seen.tab.id, seen.step.id, seen.pinned]).toEqual(want);
  });
});

describe("standingOf", () => {
  const span = (state: SpanSpec) => record([{ kind: "testing", span: state, steps: [{ id: "s1", kind: "testRun" }] }]).tabs[0]!.span;

  it.each([
    { name: "a live span", state: "live" as const, paused: false, want: { state: "live", startedMs: Number(SPAN_STARTED_AT_MS) } },
    { name: "a live span of a paused merge", state: "live" as const, paused: true, want: { state: "onHold", startedMs: Number(SPAN_STARTED_AT_MS) } },
    {
      name: "a passed span",
      state: "passed" as const,
      paused: false,
      want: { state: "settled", outcome: "succeeded", startedMs: Number(SPAN_STARTED_AT_MS), endedMs: Number(SPAN_ENDED_AT_MS) },
    },
    {
      name: "a failed span",
      state: "failed" as const,
      paused: false,
      want: { state: "settled", outcome: "failed", startedMs: Number(SPAN_STARTED_AT_MS), endedMs: Number(SPAN_ENDED_AT_MS) },
    },
  ])("reads $name", ({ state, paused, want }) => {
    expect(standingOf(span(state), paused, "MergeTab.span")).toEqual(want);
  });

  it("refuses a missing span", () => {
    expect(() => standingOf(undefined, false, "MergeTab.span")).toThrow(MalformedView);
  });
});
