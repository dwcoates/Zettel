/**
 * page-stall-culprit — WHICH KIND OF WORK HELD THE PAGE LONGEST across one
 * stall: the work ledger's account of the stall's window (work-ledger.ts), as
 * the reported culprit (zettel.v1.PageStallCulprit).
 *
 * ONE CULPRIT PER STALL, BY KIND. The metric counts each stall once, so the
 * pieces of one kind are added together: twenty short frames of one stream are
 * the stream's stall. When the time no piece covers is longer than every
 * kind's, the stall is unattributed. The page's own record (page-stall-probe.ts)
 * names the longest causes one by one.
 */
import { create } from "@bufbuild/protobuf";
import { PageStallCulpritSchema, type PageStallCulprit } from "../../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import type { Attribution, CauseShare, WorkSource } from "./work-ledger.js";

/** The culprit of a stall ATTRIBUTION accounts for. */
export function pageStallCulprit({ causes, unattributedMs }: Attribution): PageStallCulprit {
  const totals = new Map<WorkSource, number>();
  // CAUSES come longest first, so a source's first one is its longest.
  const longest = new Map<WorkSource, CauseShare>();
  for (const share of causes) {
    totals.set(share.source, (totals.get(share.source) ?? 0) + share.ms);
    if (!longest.has(share.source)) longest.set(share.source, share);
  }
  let source: WorkSource | null = null;
  let most = 0;
  for (const [candidate, ms] of totals) {
    if (ms <= most) continue;
    source = candidate;
    most = ms;
  }
  if (source === null || most < unattributedMs) {
    return create(PageStallCulpritSchema, { work: { case: "unattributed", value: {} } });
  }
  if (source === "stream" || source === "unary") {
    const rpcMethod = longest.get(source)?.name ?? "";
    return create(PageStallCulpritSchema, { work: { case: source, value: { rpcMethod } } });
  }
  return create(PageStallCulpritSchema, { work: { case: source, value: {} } });
}
