/**
 * stall-cause — WHAT A STALL'S RECORD SAYS HELD THE PAGE: the work ledger's
 * account of the blocked window (work-ledger.ts), as one record's context.
 * Shared by the page's own stalls (page-stall-probe.ts) and the webhost
 * documents' (host/load-census.ts), so both read alike.
 */
import { causeLabel, type Attribution, type CauseShare } from "./work-ledger.js";

/** The most causes one record names; the rest are added up. */
export const MAX_NAMED_CAUSES = 10;

/** One cause as a record carries it. */
export interface NamedCause {
  /** `source:name` (work-ledger.ts `causeLabel`). */
  readonly cause: string;
  readonly ms: number;
  readonly count: number;
  readonly longest_ms: number;
}

/** What a stall's record says held the page. */
export interface StallCause {
  /** The causes that ran inside the blocked window, the longest first. */
  readonly causes: readonly NamedCause[];
  /** What the causes past `MAX_NAMED_CAUSES` add up to; absent when all are named. */
  readonly other_causes?: { readonly causes: number; readonly ms: number };
  /** The longest single piece of work, or null when nothing was timed. */
  readonly longest: { readonly cause: string; readonly ms: number } | null;
  /** The milliseconds no cause covers. */
  readonly unattributed_ms: number;
  /** Set when the ledger no longer held the window's oldest work. */
  readonly truncated?: true;
}

const round = (ms: number): number => Math.round(ms * 10) / 10;

/** ATTRIBUTION as a stall's record carries it. */
export function stallCause(attribution: Attribution): StallCause {
  const { causes, unattributedMs, truncated } = attribution;
  const rest = causes.slice(MAX_NAMED_CAUSES);
  let longest: CauseShare | null = null;
  for (const share of causes) if (longest === null || share.longestMs > longest.longestMs) longest = share;
  return {
    causes: causes.slice(0, MAX_NAMED_CAUSES).map((share) => ({
      cause: causeLabel(share),
      ms: round(share.ms),
      count: share.count,
      longest_ms: round(share.longestMs),
    })),
    ...(rest.length === 0
      ? {}
      : { other_causes: { causes: rest.length, ms: round(rest.reduce((ms, share) => ms + share.ms, 0)) } }),
    longest: longest === null ? null : { cause: causeLabel(longest), ms: round(longest.longestMs) },
    unattributed_ms: round(unattributedMs),
    ...(truncated ? { truncated } : {}),
  };
}
