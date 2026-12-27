/**
 * Merge-record fixtures: a record of tabs and steps, and a bubble head carrying
 * it. NOT A SUITE — vitest collects only `*.test.ts`.
 */
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { FeedMergeSchema, FeedRowSchema, type FeedRow } from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import {
  MergeRecordSchema,
  type MergeRecord,
  type MergeStepSchema,
  type MergeTabSchema,
} from "../../../../../proto/gen/ts/frontend/v1/merge_record_pb";
import { branchLineInit } from "../branch-line.js";
import { orderFor } from "../../feed-order.js";
import { id } from "./fixtures.js";

/** How a span stands. */
export type SpanSpec = "live" | "passed" | "failed";

/** When a fixture span began and, ended, when it ended. */
export const SPAN_STARTED_AT_MS = 1_000n;
export const SPAN_ENDED_AT_MS = 5_000n;

function span(state: SpanSpec) {
  return {
    startedAtMs: SPAN_STARTED_AT_MS,
    state: state === "live" ? { case: state, value: {} } : { case: state, value: { endedAtMs: SPAN_ENDED_AT_MS } },
  };
}

/** One step: its id, its kind arm, what its subtab reads, how it stands. */
export interface StepSpec {
  id: string;
  kind: NonNullable<MessageInitShape<typeof MergeStepSchema>["kind"]>["case"];
  label?: string;
  span?: SpanSpec;
  /** The workspace whose step this is alone. */
  workspace?: string;
}

/** One top tab: its kind arm and its steps, its id the first step's. */
export interface RecordTabSpec {
  kind: NonNullable<MessageInitShape<typeof MergeTabSchema>["kind"]>["case"];
  steps: StepSpec[];
  span?: SpanSpec;
}

/** How a fixture record stands beyond its tabs. */
export interface RecordSpec {
  standing?: "live" | "paused" | "merged";
  recordedFromMs?: bigint;
  members?: string[];
}

function workspace(name: string) {
  return { ref: { id: name, dir: `/w/${name}` }, name };
}

/** A merge record of TABS. */
export function record(tabs: RecordTabSpec[], spec: RecordSpec = {}): MergeRecord {
  const standing = spec.standing ?? "live";
  return create(MergeRecordSchema, {
    merge: { id: "merge-1" },
    revision: 1n,
    word: { text: "testing" },
    queuedAtMs: SPAN_STARTED_AT_MS,
    members: (spec.members ?? ["mine"]).map((name) => ({ workspace: workspace(name) })),
    historyMissing: spec.recordedFromMs === undefined ? undefined : { recordedFromMs: spec.recordedFromMs },
    standing:
      standing === "merged"
        ? { case: "merged", value: { endedAtMs: SPAN_ENDED_AT_MS } }
        : { case: "live", value: standing === "paused" ? { paused: {} } : {} },
    tabs: tabs.map((tab) => ({
      id: tab.steps[0]?.id ?? "",
      kind: { case: tab.kind, value: {} },
      word: { text: tab.kind },
      span: span(tab.span ?? "live"),
      steps: tab.steps.map((step) => ({
        id: step.id,
        kind: { case: step.kind, value: {} },
        word: { text: step.kind },
        label: { text: step.label ?? step.kind },
        span: span(step.span ?? "live"),
        workspace: step.workspace === undefined ? undefined : workspace(step.workspace),
      })),
    })),
  } as never);
}

/** A bubble's head row carrying MERGE_RECORD. */
export function headRow(mergeRecord: MergeRecord): FeedRow {
  return create(FeedRowSchema, {
    id: id("m1"),
    order: orderFor("m1"),
    row: {
      case: "activity",
      value: {
        unit: {
          case: "merge",
          value: create(FeedMergeSchema, {
            head: {
              glyph: { icon: "merge" },
              branchLine: branchLineInit("branch → master"),
              runtime: { startedAtMs: 0n },
              record: mergeRecord,
            },
            result: { case: "update", value: {} },
          }),
        },
      },
    },
  });
}

/** ROW, naming STEP as the step it is the detail of. */
export function ofStep(row: FeedRow, step: string): FeedRow {
  if (row.row.case !== "mergeTab") throw new Error("fixture is not a tab row");
  row.row.value.stepId = step;
  return row;
}
