/**
 * run-tests — a test run opened into its suites' tests, and a test into its
 * failure.
 *
 * READ AS THE RUN IS DRAWN (`ReadMergeTestsRunTests`), and again on each push
 * of its row, so a running run is read as far as it has got. Each suite row of
 * the run takes its counts and time from the tests read, the same ones its
 * list shows; clicking a suite replaces the list with its tests under a path
 * whose parts are clickable. Back restores the list where the reader left it,
 * and the depth is remembered per run.
 *
 * WHAT IS NOT RECORDED IS SAID: a run from before runs wrote their tests, or a
 * log that aged out, says so where its tests would be. A failed test that said
 * nothing shows its unit's output, labeled as the unit's.
 */
import { create } from "@bufbuild/protobuf";
import {
  ReadMergeTestsRunTestsRequestSchema,
  ReadMergeTestsRunTestsResponseSchema,
  type MergeRunSuiteTests,
  type MergeRunTest,
  type MergeRunTestFailed,
  type ReadMergeTestsRunTestsSuccess,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_tests_run_tests_pb";
import type { FeedMergeTestLogToken } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { createControl, onOwnClick } from "../../control.js";
import { formatDuration } from "../../duration.js";
import { createLogger } from "../../log.js";
import type { AppContext } from "../../rpc/context.js";
import { controlPlaneFailed } from "../../failure/sink.js";
import { reportedUnary } from "../../rpc/control-call.js";
import { guardMalformed } from "../../rpc/guard.js";
import { refusalOf } from "../../rpc/refuse.js";
import { requireCase, unreachableArm } from "../../rpc/strict.js";
import { scrollKept } from "../../scroll.js";
import { placeFeedMergeTestCounts, suitesOf } from "./tests-tab.js";

const log = createLogger("webapp.feed.merge.run-tests");

/** The chip's `request` evidence for a run's tests that could not be read. */
export const READ_RUN_TESTS_REQUEST = "show a merge test run's tests";
/** What a suite opens to when the run's tests could not be had. */
export const RUN_TESTS_UNRECORDED = "This run's tests could not be read.";
/** What a failed test shows when nothing of its failure was recorded. */
export const NO_FAILURE_OUTPUT = "No output was recorded for this failure.";

const REFUSALS = {
  unknownMergeTestLog: () => "that run's log is gone",
};

/** How far into a run the reader is. */
export interface RunDepth {
  suite?: string;
  test?: string;
  /** Where the suite list was scrolled when the reader left it. */
  listTop?: number;
}

/** Each run's depth, kept for the page's life so a tab shown again is where it was. */
const depths = new WeakMap<AppContext, Map<string, RunDepth>>();

function depthOf(ctx: AppContext, token: string): RunDepth {
  let held = depths.get(ctx);
  if (held === undefined) depths.set(ctx, (held = new Map()));
  let depth = held.get(token);
  if (depth === undefined) held.set(token, (depth = {}));
  return depth;
}

/** A run panel's tests. */
export interface RunTests {
  /** The run as its row now says it, its log TOKEN unset until it has one: read it again. */
  offer(token: FeedMergeTestLogToken | undefined): void;
}

/** The tests of the run drawn in HOST, the run panel's one node. */
export function createRunTests(host: HTMLElement, ctx: AppContext): RunTests {
  let token: FeedMergeTestLogToken | undefined;
  let answer: ReadMergeTestsRunTestsSuccess | undefined;
  let failed = false;
  let reading = false;
  let again = false;
  const drill = document.createElement("div");
  drill.className = "merge-drill";

  host.addEventListener("click", (event) => {
    const head = (event.target as Element).closest(".merge-suite-head");
    const name = head?.parentElement?.getAttribute("data-suite");
    if (token === undefined || name === undefined || name === null || drill.contains(head)) return;
    const depth = depthOf(ctx, token.value);
    depth.listTop = host.scrollTop;
    depth.suite = name;
    draw();
  });

  const draw = (): void => {
    if (token === undefined) return;
    const depth = depthOf(ctx, token.value);
    for (const suite of answer?.suites ?? []) placeSuiteTotals(host, suite);
    if (depth.suite === undefined) {
      drill.remove();
      host.classList.remove("is-drilled");
      return;
    }
    host.classList.add("is-drilled");
    drill.replaceChildren(breadcrumbs(depth), ...level(depth));
    if (drill.parentElement !== host) host.append(drill);
  };

  /** `< back  running / SUITE / TEST`, each part opening its level. */
  const breadcrumbs = (depth: RunDepth): HTMLElement => {
    const bar = document.createElement("div");
    bar.className = "merge-path";
    const to = (label: string, className: string, suite: string | undefined, test: string | undefined): HTMLElement => {
      const el = createControl();
      el.className = className;
      el.textContent = label;
      onOwnClick(el, () => {
        depth.suite = suite;
        depth.test = test;
        draw();
        if (suite === undefined) scrollKept(host, depth.listTop ?? 0);
      });
      return el;
    };
    const up = depth.test === undefined ? undefined : depth.suite;
    bar.append(to("< back", "merge-path-back", up, undefined), to("running", "merge-path-part", undefined, undefined));
    bar.append(" / ", to(depth.suite ?? "", "merge-path-part", depth.suite, undefined));
    const test = answer?.suites.find((s) => s.name === depth.suite)?.tests.find((t) => t.id === depth.test);
    if (test !== undefined) bar.append(" / ", to(test.name, "merge-path-part", depth.suite, test.id));
    return bar;
  };

  /** The level DEPTH stands at. */
  const level = (depth: RunDepth): HTMLElement[] => {
    if (answer === undefined) return [line(failed ? RUN_TESTS_UNRECORDED : "Loading tests…")];
    const suite = answer.suites.find((s) => s.name === depth.suite);
    if (suite === undefined) return [line("No test of this suite has been reported.")];
    const test = suite.tests.find((t) => t.id === depth.test);
    if (test !== undefined) return testDetail(test);
    const rows = suite.tests.map((t) => testRow(t, () => {
      depth.test = t.id;
      draw();
    }));
    const units = suite.failedUnits.flatMap((unit) => [line(`Output of unit ${unit.unitId}, which named no failed test`), output(unit.text)]);
    return [...(rows.length === 0 && units.length === 0 ? [line("No test of this suite has been reported.")] : rows), ...units];
  };

  /** One read of ASKED's tests. NO RESULTS IS NOT A FAULT: an older run wrote none, and the drill says so. */
  const readOnce = async (asked: FeedMergeTestLogToken): Promise<void> => {
    const response = await reportedUnary(
      ctx,
      READ_RUN_TESTS_REQUEST,
      "ReadMergeTestsRunTests",
      (client) => client.readMergeTestsRunTests(create(ReadMergeTestsRunTestsRequestSchema, { workspace: ctx.workspace, log: asked })),
      ReadMergeTestsRunTestsResponseSchema,
    );
    let success: ReadMergeTestsRunTestsSuccess | undefined;
    if (response !== undefined) {
      const result = requireCase(response.result, "ReadMergeTestsRunTestsResponse.result");
      if (result.case === "success") {
        success = result.value;
      } else if (result.value.cause.case !== "noResults") {
        const said = refusalOf(result.value.cause, REFUSALS, "ReadMergeTestsRunTestsError.cause");
        log.error("the daemon refused to {what}: {text}", {
          operation: "feed.merge-run-tests-refused",
          context: { token: asked.value, arm: said.arm },
        }, { what: READ_RUN_TESTS_REQUEST, text: said.text });
        ctx.failures.report(controlPlaneFailed(READ_RUN_TESTS_REQUEST, said.text));
      }
    }
    failed = success === undefined;
    // AN OLDER ANSWER NEVER REPLACES A NEWER ONE.
    if (success !== undefined && success.revision >= (answer?.revision ?? 0n)) answer = success;
    log.debug("read a merge test run's tests", {
      operation: "feed.merge-run-tests-read",
      context: { token: asked.value, read: success !== undefined },
    });
    draw();
  };

  const read = async (): Promise<void> => {
    if (reading) {
      again = true;
      return;
    }
    reading = true;
    do {
      again = false;
      const asked = token;
      if (asked === undefined) break;
      await guardMalformed(ctx, "feed.merge-run-tests", readOnce(asked));
    } while (again);
    reading = false;
  };

  return {
    offer(next) {
      token = next;
      draw();
      void read();
    },
  };
}

/** SUITE's counts and time, from the tests read, on its row of the run's list. */
function placeSuiteTotals(host: HTMLElement, suite: MergeRunSuiteTests): void {
  const row = [...suitesOf(host).children].find((el) => el.getAttribute("data-suite") === suite.name);
  const head = row?.querySelector<HTMLElement>(":scope > .merge-suite-head");
  if (head === null || head === undefined) return;
  placeFeedMergeTestCounts(head, suite.counts);
  let time = head.querySelector<HTMLElement>(":scope > .merge-suite-time");
  if (suite.wallMs === 0n) {
    time?.remove();
    return;
  }
  if (time === null) {
    time = document.createElement("span");
    time.className = "merge-suite-time";
    head.append(time);
  }
  time.textContent = formatDuration(Number(suite.wallMs));
}

function testRow(test: MergeRunTest, open: () => void): HTMLElement {
  const el = createControl();
  el.className = "merge-test-row";
  const outcome = requireCase(test.outcome, "MergeRunTest.outcome");
  el.setAttribute("data-outcome", outcome.case);
  const name = document.createElement("span");
  name.className = "merge-test-name";
  name.textContent = test.name;
  const time = document.createElement("span");
  time.className = "merge-suite-time";
  time.textContent = formatDuration(Number(test.wallMs));
  el.append(name, time);
  onOwnClick(el, open);
  return el;
}

function testDetail(test: MergeRunTest): HTMLElement[] {
  const outcome = requireCase(test.outcome, "MergeRunTest.outcome");
  switch (outcome.case) {
    case "passed":
      return [line("Passed.")];
    case "skipped":
      return [line("Skipped.")];
    case "failed":
      return failure(outcome.value);
    default: {
      const other: { case: string } = outcome;
      return unreachableArm("MergeRunTest.outcome", other.case);
    }
  }
}

function failure(failed: MergeRunTestFailed): HTMLElement[] {
  const shown = requireCase(failed.shown, "MergeRunTestFailed.shown");
  switch (shown.case) {
    case "own":
      return shown.value.omittedBytes === 0n
        ? [output(shown.value.text)]
        : [line(`${shown.value.omittedBytes} bytes of this output were left out.`), output(shown.value.text)];
    case "unit":
      return [line(`This test printed nothing of its own. Output of its unit ${shown.value.unitId}:`), output(shown.value.text)];
    case "none":
      return [line(NO_FAILURE_OUTPUT)];
    default: {
      const other: { case: string } = shown;
      return unreachableArm("MergeRunTestFailed.shown", other.case);
    }
  }
}

function line(text: string): HTMLElement {
  const el = document.createElement("div");
  el.className = "merge-note";
  el.textContent = text;
  return el;
}

function output(text: string): HTMLElement {
  const el = document.createElement("pre");
  el.className = "merge-test-output";
  el.textContent = text;
  return el;
}
