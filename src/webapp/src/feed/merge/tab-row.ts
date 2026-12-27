/**
 * tab-row — a merge tab drawn as a ROW of its own.
 *
 * INSIDE a merge bubble a tab is never a row: the strip consumes every
 * `merge_tab` out of the sub-feed and lays them out as tabs, which is what
 * makes the merge body the one legitimate difference from a subagent bubble.
 *
 * ANYWHERE ELSE the tab still arrived, and a feed that silently swallowed it
 * would hide a phase of a real run from the reader with no evidence left
 * behind. So it draws through EXACTLY the pieces the strip draws with — the
 * same badge (`drawFeedMergeTab`), the same summary (`drawSummary`) and the
 * same content (`mergeTabPanel`) — and gains no second rendering of its own to
 * drift from the strip's.
 *
 * The badge is drawn ACTIVE because a lone tab is the only tab there is; there
 * is nothing to select between.
 */
import { createLogger } from "../../log.js";
import type { FeedMergeTab, FeedRow } from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import type { RowContext, SubfeedView } from "../renderers.js";
import { drawFeedMergeTab, readMergeTab, type MergeTab } from "./tab-strip.js";
import { mergeTabPanel } from "./tab-panels.js";
import { replaceTicking } from "../ticking.js";

const log = createLogger("webapp.feed.merge.tab-row");

/** One merge tab, as a feed row: its badge, its failure summary, its content. */
export function drawFeedMergeTabRow(
  row: FeedRow,
  u: FeedMergeTab,
  view: SubfeedView,
  rc: RowContext,
): HTMLElement {
  const tab = readMergeTab(row, u);
  log.debug("drawing a merge tab as a row of its own", {
    operation: "feed.merge.tab-row",
    context: { kind: tab.kind, state: tab.state, row: tab.id },
  });

  const el = document.createElement("div");
  el.className = "merge-tab-row";
  el.setAttribute("data-state", tab.state);

  const strip = document.createElement("div");
  strip.className = "merge-strip";
  strip.append(drawFeedMergeTab(tab, { active: true, ticker: rc.ctx.ticker }));

  const summary = document.createElement("div");
  summary.className = "merge-tab-summary";
  drawSummary(summary, tab);

  const panel = document.createElement("div");
  panel.className = "merge-tab-panel";
  panel.setAttribute("data-merge-tab-body", tab.kind);
  replaceTicking(panel, [...mergeTabPanel(tab, view, rc).nodes]);

  el.append(strip, summary, panel);
  return el;
}

/**
 * A settled-failed tab's own account, drawn above its content.
 *
 * The daemon composed it; the tab's content carries the detail, so this
 * states the outcome once and does not restate what is below it.
 */
export function drawSummary(host: HTMLElement, tab: MergeTab | undefined): void {
  replaceTicking(host);
  host.hidden = true;
  if (tab === undefined || tab.state !== "settled" || tab.outcome !== "failed") return;
  const settled = tab.value["state"] as { value: { outcome: { value: { summary: string } } } };
  const el = document.createElement("div");
  el.className = "merge-tab-failed";
  el.textContent = settled.value.outcome.value.summary;
  host.append(el);
  host.hidden = false;
}
