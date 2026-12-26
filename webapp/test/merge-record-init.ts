import type { MessageInitShape } from "@bufbuild/protobuf";
import type { MergeRecordSchema } from "../../proto/gen/ts/frontend/v1/merge_record_pb";

/** How a fixture record stands. */
export interface RecordOpts {
  paused?: boolean;
  ended?: "merged" | "failed" | "abandoned";
  queuedAtMs?: bigint;
}

/** A merge record reading WORD, live unless ENDED. */
export function mergeRecordInit(word: string, opts: RecordOpts = {}): MessageInitShape<typeof MergeRecordSchema> {
  return {
    merge: { id: "merge-1" },
    revision: 1n,
    word: { text: word },
    queuedAtMs: opts.queuedAtMs ?? 1_000n,
    standing:
      opts.ended === undefined
        ? { case: "live", value: opts.paused === true ? { paused: {} } : {} }
        : { case: opts.ended, value: { endedAtMs: 9_000n } },
  };
}
