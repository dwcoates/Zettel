/**
 * phases -- the switch bench's arithmetic: each switch the bench made, split at
 * the edges its page recorded, and what a run of them came to.
 *
 * The edges are the ones the live system's own report reads (`/zettel-profile`,
 * "Switch to a shown workspace, by phase"), so a phase measured here is the
 * phase of the same name there.
 */
import type { PageRecord } from "../retention/serve";

/** A switch the bench made: the page's first, or a later one, and its instant (epoch ms). */
export interface SwitchMark {
  switch: "first" | "repeat";
  id: string;
  at_ms: number;
}

/** What a spare page cost while it stood idle, as the bench prints it. */
export interface IdleSpare {
  spare: "idle";
  footprint_bytes: number;
  cpu_ms: number;
  watched_ms: number;
}

/** A line the bench prints. */
export type BenchLine = SwitchMark | IdleSpare;

/** The switches among LINES. */
export function switchesOf(lines: readonly BenchLine[]): SwitchMark[] {
  return lines.filter((line): line is SwitchMark => "switch" in line);
}

/** The idle spares among LINES. */
export function idleSparesOf(lines: readonly BenchLine[]): IdleSpare[] {
  return lines.filter((line): line is IdleSpare => "spare" in line);
}

/** One phase: the records it runs between, FROM null being the switch itself. */
export interface Phase {
  name: string;
  from: string | null;
  to: string;
}

/** The phases of a page's first switch, which loads the page. */
export const FIRST_PHASES: readonly Phase[] = [
  { name: "switch to main.boot", from: null, to: "main.boot" },
  { name: "main.boot to rows placed", from: "main.boot", to: "feed.page-placed" },
  { name: "rows placed to painted", from: "feed.page-placed", to: "feed.page-painted" },
  { name: "whole first switch", from: null, to: "feed.page-painted" },
];

/** The phases of a switch to a page already loaded. */
export const REPEAT_PHASES: readonly Phase[] = [
  { name: "switch to page told", from: null, to: "page.switched-to" },
  { name: "page told to first frame", from: "page.switched-to", to: "page.shown-frame" },
  { name: "whole repeated switch", from: null, to: "page.shown-frame" },
];

/**
 * How far a page's clock may read before the bench's, in ms: both read the
 * host's clock, the page's rounded to whole milliseconds.
 */
const CLOCK_ROUNDING_MS = 1;

/** The instant of MARK's edge OPERATION: its page's first such record from the switch on. */
function edgeAt(mark: SwitchMark, operation: string, records: readonly PageRecord[]): number {
  const edge = records.find((r) => r.ws === mark.id && r.operation === operation && r.at >= mark.at_ms - CLOCK_ROUNDING_MS);
  if (edge === undefined) throw new Error(`switch bench: ${mark.id} recorded no ${operation} after its ${mark.switch} switch`);
  return edge.at;
}

/**
 * Each of PHASES in ms, one value a switch of KIND in MARKS. RECORDS is every
 * record the pages logged, oldest first. A switch whose page never recorded an
 * edge was not measured, so it throws rather than leave the switch out.
 */
export function phaseTimes(
  kind: SwitchMark["switch"],
  phases: readonly Phase[],
  marks: readonly SwitchMark[],
  records: readonly PageRecord[],
): Map<string, number[]> {
  const of = marks.filter((mark) => mark.switch === kind);
  return new Map(
    phases.map((phase) => [
      phase.name,
      of.map((mark) => edgeAt(mark, phase.to, records) - (phase.from === null ? mark.at_ms : edgeAt(mark, phase.from, records))),
    ]),
  );
}

/** The fewest values whose nearest-rank 95th percentile is not simply the largest. */
const P95_VALUES = 20;

/**
 * VALUES as `p50 / p95 / max (n)` in whole ms, or `-` for none. The p95 is the
 * nearest rank, and `-` over fewer than P95_VALUES.
 */
export function formatTimes(values: readonly number[]): string {
  if (values.length === 0) return "-";
  const sorted = [...values].sort((a, b) => a - b);
  const p50 = sorted[Math.floor((sorted.length - 1) / 2)];
  const p95 = sorted.length < P95_VALUES ? "-" : sorted[Math.ceil(sorted.length * 0.95) - 1].toFixed(0);
  return `${p50.toFixed(0)} / ${p95} / ${sorted[sorted.length - 1].toFixed(0)} (${String(sorted.length)})`;
}

/** The report: a markdown table of every phase, one column of `p50 / p95 / max (n)` ms a bundle. */
export function formatPhases(bundles: readonly { name: string; times: ReadonlyMap<string, readonly number[]> }[]): string {
  const names = [...new Set(bundles.flatMap((bundle) => [...bundle.times.keys()]))];
  return [
    `| p50 / p95 / max (n), ms | ${bundles.map((b) => b.name).join(" | ")} |`,
    `| --- |${" --- |".repeat(bundles.length)}`,
    ...names.map((name) => `| ${name} | ${bundles.map((b) => formatTimes(b.times.get(name) ?? [])).join(" | ")} |`),
  ].join("\n");
}

/** Each idle spare in NAME's runs, as a line a reading: its memory, and the processor time it took a second. */
export function formatIdleSpares(name: string, spares: readonly IdleSpare[]): string {
  return spares
    .map((s) => `${name}, idle: ${(s.footprint_bytes / (1 << 20)).toFixed(0)} MB, ${((s.cpu_ms * 1000) / s.watched_ms).toFixed(1)} ms of processor time a second`)
    .join("\n");
}
