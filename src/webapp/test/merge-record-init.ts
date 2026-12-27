import type { MessageInitShape } from "@bufbuild/protobuf";
import type { MergeRecordSchema } from "../../../proto/gen/ts/frontend/v1/merge_record_pb";

/** How a fixture record stands. */
export interface RecordOpts {
  paused?: boolean;
  ended?: "merged" | "failed" | "abandoned";
  queuedAtMs?: bigint;
}

/** The one tab and step every record has at least. */
const ONE_TAB = {
  id: "step-1",
  kind: { case: "testing" as const, value: {} },
  word: { text: "testing" },
  span: { startedAtMs: 1_000n, state: { case: "live" as const, value: {} } },
  steps: [
    {
      id: "step-1",
      kind: { case: "testRun" as const, value: {} },
      word: { text: "testing" },
      label: { text: "running" },
      span: { startedAtMs: 1_000n, state: { case: "live" as const, value: {} } },
    },
  ],
};

/** A merge record reading WORD, live unless ENDED. */
export function mergeRecordInit(word: string, opts: RecordOpts = {}): MessageInitShape<typeof MergeRecordSchema> {
  return {
    merge: { id: "merge-1" },
    revision: 1n,
    word: { text: word },
    tabs: [ONE_TAB],
    queuedAtMs: opts.queuedAtMs ?? 1_000n,
    standing:
      opts.ended === undefined
        ? { case: "live", value: opts.paused === true ? { paused: {} } : {} }
        : { case: opts.ended, value: { endedAtMs: 9_000n } },
  };
}
