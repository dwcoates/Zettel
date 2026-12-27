/**
 * merge-record — what the footer, the sidebar row and the merge bubble's head
 * read off a merge's record (frontend.v1.MergeRecord). The daemon projects
 * every word and standing; nothing here words a merge.
 */
import type { MergeRecord } from "../../../proto/gen/ts/frontend/v1/merge_record_pb";
import { onClientVerdict } from "./rpc/link.js";
import { MalformedView } from "./rpc/malformed.js";

/** The page root's mark while what it shows of a merge is out of date. */
export const MERGE_STALE_ATTRIBUTE = "data-merge-stale";

/**
 * Mark ROOT while the page cannot complete its calls to the daemon: what it
 * shows of a merge is then the last it was told. Returns the unsubscriber.
 */
export function markMergeStatusStale(root: Element): () => void {
  return onClientVerdict((verdict) => root.toggleAttribute(MERGE_STALE_ATTRIBUTE, verdict !== null));
}

/** The mark a paused merge draws beside its word. */
export const PAUSED_WORD = "paused";

/** A live merge as a surface draws it. */
export interface LiveMerge {
  word: string;
  paused: boolean;
}

/** The record's word, which every surface draws as it stands. */
export function mergeRecordWord(record: MergeRecord, path: string): string {
  if (record.word === undefined) throw new MalformedView(`${path}.word`, "a merge record carries no word");
  return record.word.text;
}

/** RECORD's word and paused mark while the merge is live; undefined once it ended, and for no record. */
export function liveMerge(record: MergeRecord | undefined, path: string): LiveMerge | undefined {
  if (record?.standing.case !== "live") return undefined;
  return { word: mergeRecordWord(record, path), paused: record.standing.value.paused !== undefined };
}
