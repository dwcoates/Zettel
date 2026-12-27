/**
 * latency-report — THE PAGE REPORTS HOW LONG ITS INTERACTIONS TOOK.
 *
 * The page measures the latencies whose end it sees (switch-latency.ts) and
 * the stalls of its own main thread (page-stall.ts), and hands them here; this
 * batches them to the daemon's always-on metrics
 * (ReportLatencies, endpoint_report_latencies.proto).
 *
 * A BATCH IS KEPT UNTIL THE DAEMON ACKNOWLEDGES IT. A report is sent a short
 * while after a latency is recorded, so a burst of switches is one call, and
 * again every time the page's stream re-attaches (a daemon that restarted).
 * A call that did not reach the daemon keeps its latencies for the next one;
 * nothing is retried on a timer of its own, so a daemon that is down costs no
 * calls until there is something new to say or the page re-attaches.
 *
 * Every answer the daemon gives ends the batch: `recorded`,
 * `partly_recorded` (a workspace closed meanwhile) and `metrics_off` are all
 * answers to a valid report, and a refusal (`workspace_ref_mismatch`) is a
 * defect that sending again would only repeat, so it is recorded loudly and
 * the batch dropped.
 *
 * THE REPORTER ENDS WHEN THE PAGE GOES QUIET. A quiet page (a workspace a
 * handover moved to a successor) sends nothing more on its client, ever, so a
 * report scheduled after it would only be refused by the page itself. The
 * latencies it still holds have no daemon left to take them: they are dropped
 * with a record of how many, and so is every latency recorded after.
 */
import { create } from "@bufbuild/protobuf";
import {
  ReportedLatencySchema,
  ReportedPageStallSchema,
  ReportLatenciesRequestSchema,
  ReportLatenciesResponseSchema,
  type PageStallCulprit,
  type ReportedLatency,
  type ReportedLatencyKind,
  type ReportedPageStall,
  type ReportLatenciesResponse,
} from "../../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import type { WorkspaceRef } from "../../../proto/gen/ts/workspace/v1/workspace_pb";
import { createLogger } from "./log.js";
import type { DaemonContext } from "./rpc/context.js";
import { callUnary } from "./rpc/unary.js";
import { pageAfter } from "./every.js";

const log = createLogger("webapp.latency-report");

/** How long after a latency is recorded the batch is sent. */
export const REPORT_DELAY_MS = 2_000;

/**
 * The most latencies held unsent. A daemon down for a long time while the user
 * keeps switching would otherwise grow the batch without bound; the oldest are
 * dropped, counted, and the count is recorded with the next send.
 */
export const MAX_PENDING_LATENCIES = 512;

/**
 * One measurement waiting to be sent. Every kind waits in ONE queue, so the
 * bound, the resend and the drop hold for all of them alike.
 */
export type PendingReport =
  | { readonly case: "latency"; readonly value: ReportedLatency }
  | { readonly case: "pageStall"; readonly value: ReportedPageStall };

/** What the reporter needs from the page. */
export interface LatencyReportDeps {
  /**
   * The workspace every latency on this page happened in. Absent on the
   * sidebar page, which belongs to no workspace: each of its latencies names
   * its own (`record`'s WORKSPACE).
   */
  readonly workspace?: WorkspaceRef;
  /** Send one batch; rejects when the call did not reach the daemon. */
  readonly send: (batch: readonly PendingReport[]) => Promise<ReportLatenciesResponse>;
  /** Run FN after MS; answers the cancel. */
  readonly after: (ms: number, fn: () => void) => () => void;
  /** Call FN every time the page's stream re-attaches; answers the stop. */
  readonly onAttached: (fn: () => void) => () => void;
  /** Call FN once, when the page goes quiet; answers the stop. */
  readonly onQuiesced: (fn: () => void) => () => void;
}

/** The installed reporter. */
export interface LatencyReporter {
  /**
   * Record one finished interaction of KIND that took SECONDS, in WORKSPACE,
   * else the page's own. A latency that names neither is a defect, and
   * throws.
   */
  record(kind: ReportedLatencyKind, seconds: number, workspace?: WorkspaceRef): void;
  /** Record one stall of the page's main thread, in the page's own workspace. */
  recordPageStall(seconds: number, culprit: PageStallCulprit): void;
  /** Stop: cancels a scheduled send and the re-attach watch. */
  dispose(): void;
}

/** Report the page's latencies through DEPS. */
export function installLatencyReport(deps: LatencyReportDeps): LatencyReporter {
  let pending: PendingReport[] = [];
  let dropped = 0;
  let inFlight = false;
  let ended = false;
  let cancelScheduled: (() => void) | undefined;

  /** Drop COUNT latencies the quiet page can no longer send, saying why. */
  const dropAtEnd = (count: number, why: string): void => {
    log.info("dropped {count} latencies {why}: the page went quiet, so no daemon is left to take them", {
      operation: "latency.report-ended",
      context: { latencies: count, dropped },
    }, { count, why });
  };

  const schedule = (): void => {
    cancelScheduled ??= deps.after(REPORT_DELAY_MS, () => {
      cancelScheduled = undefined;
      void flush("recorded");
    });
  };

  const flush = async (cause: "recorded" | "attached"): Promise<void> => {
    cancelScheduled?.();
    cancelScheduled = undefined;
    if (ended || inFlight || pending.length === 0) return;
    inFlight = true;
    const batch = pending;
    pending = [];
    let answered = false;
    try {
      const response = await deps.send(batch);
      answered = true;
      const result = response.result;
      if (result.case === "success") {
        log.debug("the daemon took this page's latencies", {
          operation: "latency.reported",
          context: { cause, latencies: batch.length, outcome: String(result.value.outcome.case), dropped },
        });
        dropped = 0;
        return;
      }
      log.error("the daemon refused this page's latencies: {refusal}", {
        operation: "latency.report-refused",
        context: { cause, latencies: batch.length },
      }, { refusal: result.case === "error" ? result.value.cause.case : result.case });
    } catch (err) {
      // A CALL OUT WHEN THE PAGE WENT QUIET has nowhere to wait for.
      if (ended) {
        dropAtEnd(batch.length, "whose report failed");
        return;
      }
      // The call did not reach the daemon (its transport failure is already
      // recorded by callUnary): the batch goes back, oldest first.
      pending = [...batch, ...pending];
      trim();
      log.info("this page's latencies wait for the next report: {err}", {
        operation: "latency.report-deferred",
        context: { cause, latencies: pending.length },
      }, { err: String(err) });
    } finally {
      inFlight = false;
      // LATENCIES RECORDED WHILE THE CALL WAS OUT go next, once the daemon has
      // answered; after a failure they wait like the rest.
      if (answered && pending.length > 0) schedule();
    }
  };

  const trim = (): void => {
    const excess = pending.length - MAX_PENDING_LATENCIES;
    if (excess <= 0) return;
    pending = pending.slice(excess);
    dropped += excess;
    log.warn("dropped the {excess} oldest unsent latencies; the daemon has not taken a report for a while", {
      operation: "latency.report-overflow",
      context: { dropped, held: pending.length },
    }, { excess });
  };

  const stopAttached = deps.onAttached(() => {
    void flush("attached");
  });

  const end = (): void => {
    if (ended) return;
    ended = true;
    cancelScheduled?.();
    cancelScheduled = undefined;
    stopAttached();
    if (pending.length > 0) dropAtEnd(pending.length, "held unsent");
    pending = [];
  };
  const stopQuiesced = deps.onQuiesced(end);

  /** Queue the WHAT that REPORT builds for WORKSPACE, or drop it past the end. */
  const queue = (what: string, workspace: WorkspaceRef | undefined, report: (workspace: WorkspaceRef) => PendingReport): void => {
    if (workspace === undefined) {
      throw new Error(`latency-report: a ${what} names no workspace, and the page has none of its own`);
    }
    if (ended) {
      dropAtEnd(1, `(a ${what}) recorded after the end`);
      return;
    }
    pending.push(report(workspace));
    trim();
    schedule();
  };

  return {
    record(kind, seconds, workspace = deps.workspace) {
      queue(`latency of kind ${String(kind)}`, workspace, (named) => ({
        case: "latency",
        value: create(ReportedLatencySchema, { kind, workspace: named, seconds }),
      }));
    },
    recordPageStall(seconds, culprit) {
      queue("page stall", deps.workspace, (named) => ({
        case: "pageStall",
        value: create(ReportedPageStallSchema, { workspace: named, seconds, culprit }),
      }));
    },
    dispose() {
      cancelScheduled?.();
      cancelScheduled = undefined;
      stopAttached();
      stopQuiesced();
    },
  };
}

/**
 * Report this page's latencies to the daemon CTX talks to: as WORKSPACE's
 * when given, else each naming its own (the sidebar page's). Every page that
 * reports latencies installs its reporter here, so each sends its batch,
 * waits before sending, and resends on a re-attach alike.
 */
export function installDaemonLatencyReport(ctx: DaemonContext, workspace?: WorkspaceRef): LatencyReporter {
  const reportAfter = pageAfter("latency-report");
  return installLatencyReport({
    ...(workspace === undefined ? {} : { workspace }),
    send: (batch) =>
      callUnary(ctx, "ReportLatencies", (client) => client.reportLatencies(reportLatenciesRequest(batch)), REPORT_LATENCIES_RESPONSE),
    after: (ms, fn) => reportAfter(fn, ms),
    onAttached: (fn) => ctx.streams.onAttached(fn),
    onQuiesced: (fn) => ctx.onQuiesced(fn),
  });
}

/** The request a batch is sent as. */
export function reportLatenciesRequest(batch: readonly PendingReport[]) {
  const request = create(ReportLatenciesRequestSchema);
  for (const report of batch) {
    if (report.case === "latency") request.latencies.push(report.value);
    else request.pageStalls.push(report.value);
  }
  return request;
}

/** The response schema callUnary checks a report's answer against. */
export const REPORT_LATENCIES_RESPONSE = ReportLatenciesResponseSchema;
