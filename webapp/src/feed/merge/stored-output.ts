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
 * THE FILL IS PART OF THE OPENING: a tab opens at its newest page, so output
 * that arrives a moment later is brought to its newest page too, unless the
 * reader scrolled in between (`finishOpeningAtNewest`). Output a PUSH brought,
 * a run settling under an open tab, moves nothing, as no push does.
 *
 * NEVER AN EMPTY BOX. No box is drawn before the output is here, and output that
 * could not be read says so under the suites, beside the warning chip and the
 * log record the shared call files (`controlCall`).
 */
import { create } from "@bufbuild/protobuf";
import {
  ReadMergeTestsRunOutputRequestSchema,
  ReadMergeTestsRunOutputResponseSchema,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_tests_run_output_pb";
import type {
  FeedId,
  FeedMergeTestsRunOutput,
  FeedMergeTestsRunPaintedOutput,
} from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { createLogger } from "../../log.js";
import type { AppContext } from "../../rpc/context.js";
import { controlCall } from "../../rpc/control-call.js";
import { guardMalformed } from "../../rpc/guard.js";
import { requireMessage } from "../../rpc/strict.js";
import { finishOpeningAtNewest } from "../../scroll.js";
import { fillSuiteOutputs, suitesOf } from "./tests-tab.js";

const log = createLogger("webapp.feed.merge.stored-output");

/** The chip's `request` evidence for a run's output that could not be read. */
export const READ_RUN_OUTPUT_REQUEST = "show a merge test run's output";

/** What stands under the suites while their output could not be read. */
export const RUN_OUTPUT_UNREAD = "This run's output could not be loaded. Open the tab again to retry.";

/** ReadMergeTestsRunOutput's own refusal arm, in the reader's words. */
const READ_RUN_OUTPUT_REFUSALS = {
  noStoredOutput: (value: { row?: { value: string } }) =>
    `the daemon holds no output for that run (${value.row?.value ?? "no row named"})`,
};

/** A run panel's stored output. */
export interface StoredOutput {
  /**
   * Hold the panel to OUTPUT, the run as its row now says it: ask for the
   * stored output the first time a suite says it has some. CAUSE is whether
   * the reader opened the tab on this output or a push brought it.
   */
  offer(output: FeedMergeTestsRunOutput, cause: "opened" | "pushed"): void;
}

/** The stored output of the run at ROW, drawn in HOST, its panel's one node. */
export function createStoredOutput(host: HTMLElement, row: FeedId, ctx: AppContext): StoredOutput {
  // A run settles once, so one ask answers for the panel's life.
  let asked = false;
  return {
    offer(output, cause) {
      const marked = output.suites.filter((suite) => suite.outputStored !== undefined).map((suite) => suite.name);
      if (asked || marked.length === 0) return;
      asked = true;
      void fill(host, row, marked, cause, ctx);
    },
  };
}

/** Ask for the run's output and draw it in HOST, or say there that it could not be read. */
async function fill(
  host: HTMLElement,
  row: FeedId,
  marked: readonly string[],
  cause: "opened" | "pushed",
  ctx: AppContext,
): Promise<void> {
  let drawn = false;
  await guardMalformed(
    ctx,
    "feed.merge-run-output",
    (async () => {
      const output = await readRunOutput(ctx, row);
      if (output === undefined) return;
      const place = (): void => fillSuiteOutputs(suitesOf(host), output, marked);
      if (cause === "opened") finishOpeningAtNewest(host, place);
      else place();
      drawn = true;
      log.debug("drew a merge test run's stored output", {
        operation: "feed.merge-run-output-drawn",
        context: { row: row.value, suites: output.suites.length, cause },
      });
    })(),
  );
  if (!drawn) suitesOf(host).after(unreadNote());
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
