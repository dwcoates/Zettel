/**
 * stored-output — A SETTLED RUN'S OUTPUT, ASKED FOR AS ITS TAB IS DRAWN.
 *
 * One run's output is megabytes, so its row says only which suites have some
 * (`FeedMergeTestSuite.output_stored`), and a feed that is loaded, pushed and
 * paged carries none of it. The run's panel is drawn only when its tab is
 * shown; it asks the daemon for the whole run's output then
 * (`ReadMergeTestsRunOutput`) and fills each suite's box where it has always
 * stood. The page keeps the output in those boxes alone, so a tab shown again
 * asks again.
 *
 * ONE READ PER SETTLING. A run can settle more than once in the same row: a
 * merge whose gate starts over without a failure (a restart, a target that
 * moved) takes its settled run live again, and the output it settles with next
 * replaces the last. So a read answers for one settling, told apart by when the
 * run ended and which suites have output. The next settling asks again, and an
 * answer still on its way for an earlier one is dropped. A read that FAILS once
 * the run has moved on is still logged and still files its chip, since the call
 * failed all the same; only the panel says nothing of it.
 *
 * A SETTLING DRAWN FROM ITS ROW IS NOT ASKED FOR. A row can carry its output
 * inline: an older daemon could still read the row, or the output could not be
 * stored apart. A later push of the same settling can then mark it; its boxes
 * hold that output already and stand.
 *
 * THE FILL IS PART OF THE OPENING: a tab opens at its newest page, so output
 * that arrives a moment later is brought to its newest page too, unless the
 * reader scrolled in between (`finishOpeningAtNewest`). Output a PUSH brought,
 * a run settling under an open tab, moves nothing, as no push does, and neither
 * does a panel nobody opened (a tab drawn as a row of its own, `tab-row.ts`).
 *
 * NEVER AN EMPTY BOX, NOR AN EARLIER SETTLING'S. No box is drawn before the
 * output is here, and output that could not be read says so under the suites,
 * which then draw no box. The shared call (`controlCall`) logs the failure and
 * files its warning chip, except for a planned refusal (a deploy handover's
 * quiet window), which it files nowhere: the line under the suites is then all
 * that says it. A click on the tab, shown as it is, asks again (`retry`); a
 * push that restates the run never does, or a run whose output is truly missing
 * would file a chip per push.
 */
import { create } from "@bufbuild/protobuf";
import {
  ReadMergeTestsRunOutputRequestSchema,
  ReadMergeTestsRunOutputResponseSchema,
} from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_tests_run_output_pb";
import type {
  FeedId,
  FeedMergeTestsRunOutput,
  FeedMergeTestsRunPaintedOutput,
} from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import { createLogger } from "../../log.js";
import type { AppContext } from "../../rpc/context.js";
import { controlCall } from "../../rpc/control-call.js";
import { guardMalformed } from "../../rpc/guard.js";
import { requireMessage } from "../../rpc/strict.js";
import { finishOpeningAtNewest } from "../../scroll.js";
import { clearSuiteOutputs, fillSuiteOutputs, suitesOf } from "./tests-tab.js";

const log = createLogger("webapp.feed.merge.stored-output");

/** The chip's `request` evidence for a run's output that could not be read. */
export const READ_RUN_OUTPUT_REQUEST = "show a merge test run's output";

/** What stands under the suites while their output could not be read. */
export const RUN_OUTPUT_UNREAD = "This run's output could not be loaded. Click the run's tab to try again.";

/** ReadMergeTestsRunOutput's own refusal arm, in the reader's words. */
const READ_RUN_OUTPUT_REFUSALS = {
  noStoredOutput: (value: { row?: { value: string } }) =>
    `the daemon holds no output for that run (${value.row?.value ?? "no row named"})`,
};

/** A run panel's stored output. */
export interface StoredOutput {
  /**
   * Hold the panel to OUTPUT, the run as its row now says it, which ended at
   * ENDED_MS: ask for the stored output of a settling not asked for yet, and
   * let go of an earlier one's.
   */
  offer(output: FeedMergeTestsRunOutput, endedMs: number | undefined): void;
  /** The reader opened the panel just drawn: the read its draw began finishes that opening. */
  opened(): void;
  /** Ask again when the last read failed; nothing otherwise. */
  retry(): void;
}

/** One read of a run's stored output. */
interface Read {
  /** The settling it answers for (`settlingOf` MARKED). */
  readonly settling: string;
  /** The suites that settling says have output. */
  readonly marked: readonly string[];
  /** Whether its fill finishes the reader's opening of the panel. */
  opening: boolean;
  /** The line saying it failed, once it did. */
  note: HTMLElement | null;
}

/** The stored output of the run at ROW, drawn in HOST, its panel's one node. */
export function createStoredOutput(host: HTMLElement, row: FeedId, ctx: AppContext): StoredOutput {
  /** The read of the settling the run now stands at, null while it says it has no output. */
  let current: Read | null = null;
  /** The settling whose output the row itself carried and the panel drew, null when it carried none. */
  let inline: string | null = null;

  const begin = (settling: string, marked: readonly string[], opening: boolean): void => {
    letGo();
    // An earlier settling's boxes come down now, not when this read answers.
    clearSuiteOutputs(suitesOf(host), marked);
    const read: Read = { settling, marked, opening, note: null };
    current = read;
    void run(read);
  };

  /** Let go of the current read: its answer is dropped, and its note comes down. */
  const letGo = (): void => {
    current?.note?.remove();
    current = null;
  };

  const run = async (read: Read): Promise<void> => {
    let drawn = false;
    await guardMalformed(
      ctx,
      "feed.merge-run-output",
      (async () => {
        const output = await readRunOutput(ctx, row);
        if (output === undefined || current !== read) return;
        const place = (): void => fillSuiteOutputs(suitesOf(host), output, read.marked);
        if (read.opening) finishOpeningAtNewest(host, place);
        else place();
        drawn = true;
        log.debug("drew a merge test run's stored output", {
          operation: "feed.merge-run-output-drawn",
          context: { row: row.value, suites: output.suites.length, opening: read.opening },
        });
      })(),
    );
    if (current !== read) {
      log.debug("dropped the answer to a read of a merge test run's output: the run has moved on", {
        operation: "feed.merge-run-output-dropped",
        context: { row: row.value },
      });
      return;
    }
    if (drawn) return;
    read.note = unreadNote();
    suitesOf(host).after(read.note);
  };

  return {
    offer(output, endedMs) {
      const marked = output.suites.filter((suite) => suite.outputStored !== undefined).map((suite) => suite.name);
      if (marked.length === 0) {
        letGo();
        const carried = output.suites.filter((suite) => suite.output.length > 0).map((suite) => suite.name);
        inline = carried.length === 0 ? null : settlingOf(endedMs, carried);
        return;
      }
      const settling = settlingOf(endedMs, marked);
      if (current?.settling === settling || inline === settling) return;
      inline = null;
      begin(settling, marked, false);
    },
    opened() {
      if (current !== null) current.opening = true;
    },
    retry() {
      if (current === null || current.note === null) return;
      begin(current.settling, current.marked, true);
    },
  };
}

/** One settling of a run: when it ended, and the NAMES of the suites that have output. */
function settlingOf(endedMs: number | undefined, names: readonly string[]): string {
  return JSON.stringify([endedMs ?? null, names]);
}

/** The line under the suites saying their output could not be read. */
function unreadNote(): HTMLElement {
  const el = document.createElement("div");
  el.className = "merge-output-unread";
  el.textContent = RUN_OUTPUT_UNREAD;
  return el;
}

/** The run's output, or undefined once its failure has been filed and logged. */
async function readRunOutput(ctx: AppContext, row: FeedId): Promise<FeedMergeTestsRunPaintedOutput | undefined> {
  const success = await controlCall(ctx, {
    rpc: "ReadMergeTestsRunOutput",
    what: READ_RUN_OUTPUT_REQUEST,
    send: (client) =>
      client.readMergeTestsRunOutput(create(ReadMergeTestsRunOutputRequestSchema, { workspace: ctx.workspace, row })),
    schema: ReadMergeTestsRunOutputResponseSchema,
    result: (response) => response.result,
    refusals: READ_RUN_OUTPUT_REFUSALS,
    refusedOperation: "feed.merge-run-output-refused",
    context: { row: row.value },
  });
  if (success === undefined) return undefined;
  return requireMessage(success.output, "ReadMergeTestsRunOutputSuccess.output");
}
