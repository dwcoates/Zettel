/**
 * fix-gate — ONE GATE ATTEMPT OF A MERGE QUEUE LEAD'S LANDING (owner ruling,
 * 2026-11-19): the panel of its tab in the landing's bubble (landing.ts).
 *
 * The attempt's line ("attempt 2 of 3", then a failed attempt's one-line
 * account), over the tests tab's run output, drawn by the tests tab's own
 * drawing (`drawFeedMergeTestsRunOutput`), so the suites, the seat wait and the
 * log link read exactly as a queue merge's do.
 */
import { requireMessage } from "../../rpc/strict.js";
import type { RowContext } from "../renderers.js";
import { drawFeedMergeTestsRunOutput } from "../merge/tests-tab.js";
import type { FeedFixGate } from "../../../../proto/gen/ts/frontend/v1/feed_pb";

const PATH = "FeedFixGate";

/** A gate attempt's panel: its line over the run's output. */
export function drawFixGatePanel(msg: FeedFixGate, rc: RowContext): HTMLElement {
  const head = requireMessage(msg.head, `${PATH}.head`);
  const body = document.createElement("div");
  body.className = "merge-run-output fix-gate-run";
  const line = document.createElement("div");
  line.className = "fix-gate-attempt";
  const account = msg.state.case === "settled" && msg.state.value.outcome.case === "failed" ? msg.state.value.outcome.value.summary : "";
  const attempt = attemptText(head.attempt, head.maxAttempts);
  line.textContent = account === "" ? attempt : `${attempt} · ${account}`;
  body.append(line, ...drawFeedMergeTestsRunOutput(requireMessage(msg.output, `${PATH}.output`), rc.ctx, `${PATH}.output`));
  return body;
}

/** "attempt 2 of 3". */
export function attemptText(attempt: number, maxAttempts: number): string {
  return `attempt ${attempt} of ${maxAttempts}`;
}
