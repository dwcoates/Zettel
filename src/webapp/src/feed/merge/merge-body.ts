/**
 * merge-body — the merge bubble's BODY: its merge's record as tabs and
 * subtabs, over the detail of the step shown.
 *
 * THE TABS ARE THE RECORD'S (record-tabs.ts), which arrives on the bubble's
 * own head row. THE DETAIL IS THE SUB-FEED'S: the rows naming the shown step
 * (`FeedMergeTab.step_id`), drawn through the panels of tab-panels.ts, which
 * follow their rows in place. The body fetches nothing and keeps no copy of a
 * row.
 *
 * WHAT THE DATA LACKS IS SAID, never invented: a bubble with no record draws
 * its stored rows and says so, a record begun part-way says from when, and a
 * row naming no step is drawn apart from any step.
 */
import { createLogger } from "../../log.js";
import type { Handle } from "../../failure/local.js";
import { createControl, onOwnClick } from "../../control.js";
import { placeChildren } from "../../dom.js";
import { msOf, requireMessage } from "../../rpc/strict.js";
import type { MergeRecord, MergeStep, MergeTab, MergeWorkspace } from "../../../../../proto/gen/ts/frontend/v1/merge_record_pb";
import type { FeedMergeTab, FeedRow } from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import { drawBreadcrumbTrail, type BubbleBodyRenderer, type RowContext, type SubfeedView } from "../renderers.js";
import { replaceTicking, stopTicking } from "../ticking.js";
import { following, follow, pickStep, pickTab, standingOf, stepWorkspace, viewRecord, type Pick } from "./record-tabs.js";
import { drawFeedMergeTabLabel, drawTabDuration, drawTabStateGlyph, paintTabStateGlyph, readMergeTab, TAB_DURATION_CLASS, type MergeTab as RowTab, type TabStanding } from "./tab-strip.js";
import { mergeTabPanel, type TabPanel } from "./tab-panels.js";
import { drawFeedMergeConflictFiles } from "./step-tabs.js";
import { drawSummary } from "./tab-row.js";
import { drillPath, openedIn } from "./drill-path.js";
import { workspaceName } from "./workspace-name.js";

const log = createLogger("webapp.feed.merge.merge-body");

/** What a bubble with no record says of its tabs. */
export const UNRECORDED_TABS = "This merge was recorded before its steps were; its stored detail follows.";
/** The heading over rows that name no step of the record. */
export const UNPLACED_ROWS = "Detail tied to no step";
/** What a step with no detail says. */
export const NO_STEP_DETAIL = "Nothing more was recorded for this step.";

/** The row kinds that only grouped other rows, which the record's tabs replace. */
const GROUPING_KINDS: readonly string[] = ["tests", "resolvingConflicts", "fixingTests"];

/** The row kinds a step may hold several of, each drawn under its own label. */
const NAMED_KINDS: readonly string[] = ["conflictResolution", "hookPrompt", "hookScript"];

/** A drawn row panel, kept while its row stays in the shown step. */
interface DrawnPanel {
  tab: RowTab;
  panel: TabPanel;
  el: HTMLElement;
  /** The failure's own account, above the content. */
  summary: HTMLElement;
}

/** One drawn tab or subtab button, repainted in place. */
interface DrawnButton {
  el: HTMLElement;
  standing: TabStanding;
  /** The pick of the record last drawn; a click reads it, never the one the button was made with. */
  onPick: () => void;
}

/** The merge bubble's body renderer. */
export const mergeBubbleBody: BubbleBodyRenderer = (mount, view, rc): Handle => {
  const root = document.createElement("div");
  root.className = "merge-tabs";
  const notes = part("div", "merge-record-notes");
  const strip = part("div", "merge-strip");
  strip.setAttribute("role", "tablist");
  const substrip = part("div", "merge-strip is-nested");
  substrip.setAttribute("role", "tablist");
  const panel = part("div", "merge-tab-panel");
  const followLine = part("div", "merge-follow");
  const unplaced = part("div", "merge-unplaced");
  root.append(notes, strip, substrip, panel, followLine, unplaced);
  mount.append(root);

  const pick: Pick = following();
  const buttons = new Map<string, DrawnButton>();
  const detail = detailArea(panel);
  const loosePart = part("div", "merge-unplaced-rows");
  const looseDetail = detailArea(loosePart);
  const strayPart = part("div", "merge-stray-rows");
  let shownStep = "";

  const draw = (): void => {
    drawBreadcrumbTrail(breadcrumbsOf(mount), view.breadcrumbs(), rc, mount);
    const record = recordOfHead(rc);
    const rows = tabRowsOf(view.rows());
    // A ROW NO TAB ROW HOLDS IS STILL WORK THAT HAPPENED: drawn apart and
    // reported, never dropped.
    replaceTicking(strayPart, strayRows(view));
    if (record === undefined) {
      replaceTicking(notes, [note(UNRECORDED_TABS)]);
      replaceTicking(strip);
      replaceTicking(substrip);
      replaceTicking(followLine);
      substrip.hidden = true;
      detail.draw(rows, `unrecorded ${rc.row.id?.value ?? ""}`, "commits");
      placeChildren(unplaced, [strayPart]);
      return;
    }
    replaceTicking(notes, historyNotes(record));
    const seen = viewRecord(record, pick);
    const paused = record.standing.case === "live" && record.standing.value.paused !== undefined;
    log.debug("drawing a merge bubble body", {
      operation: "merge.draw-body",
      context: { tabs: record.tabs.length, step: seen.step.id, pinned: seen.pinned },
    });
    drawStrip(record, seen, paused);
    drawSubstrip(record, seen, paused);
    drawFollow(record, seen.pinned);
    if (shownStep !== seen.step.id) {
      shownStep = seen.step.id;
      detail.drop();
    }
    drawStepPanel(seen.step, rows);
    const placed = new Set(record.tabs.flatMap((t) => t.steps.map((s) => s.id)));
    const loose = rows.filter((r) => !placed.has(r.tab.stepId));
    if (loose.length === 0) {
      looseDetail.drop();
      placeChildren(unplaced, [strayPart]);
    } else {
      looseDetail.draw(loose, `unplaced ${rc.row.id?.value ?? ""}`, "commits");
      placeChildren(unplaced, [note(UNPLACED_ROWS), loosePart, strayPart]);
    }
  };

  function drawStrip(record: MergeRecord, seen: ReturnType<typeof viewRecord>, paused: boolean): void {
    const els: HTMLElement[] = [];
    if (seen.folded > 0) {
      const earlier = createControl();
      earlier.className = "merge-tab merge-tabs-earlier";
      earlier.textContent = `+${seen.folded} earlier`;
      earlier.addEventListener("click", () => {
        pick.earlier = true;
        draw();
      });
      els.push(earlier);
    }
    for (const tab of seen.tabs) {
      els.push(
        tabButton(`tab:${tab.id}`, tab.word?.text ?? "", standingOf(tab.span, paused, "MergeTab.span"), tab === seen.tab, undefined, () => {
          pickTab(record, pick, tab.id);
          draw();
        }, kindOfTab(tab)),
      );
    }
    placeChildren(strip, els);
  }

  function drawSubstrip(record: MergeRecord, seen: ReturnType<typeof viewRecord>, paused: boolean): void {
    substrip.hidden = seen.tab.steps.length < 2;
    const els = substrip.hidden
      ? []
      : seen.tab.steps.map((step) =>
          tabButton(
            `step:${step.id}`,
            requireMessage(step.label, "MergeStep.label").text,
            standingOf(step.span, paused, "MergeStep.span"),
            step === seen.step,
            stepWorkspace(step),
            () => {
              pickStep(record, pick, seen.tab, step.id);
              draw();
            },
            step.kind.case ?? "",
          ),
        );
    placeChildren(substrip, els);
  }

  /** The button KEY, drawn once and repainted where its standing moved. */
  function tabButton(
    key: string,
    word: string,
    standing: TabStanding,
    active: boolean,
    workspace: MergeWorkspace | undefined,
    onPick: () => void,
    kind: string,
  ): HTMLElement {
    let drawn = buttons.get(key);
    if (drawn === undefined) {
      const el = createControl();
      el.className = "merge-tab";
      el.addEventListener("click", (event) => {
        event.stopPropagation();
        buttons.get(key)?.onPick();
      });
      const label = part("span", "merge-tab-label");
      el.append(label);
      if (workspace !== undefined) el.append(workspaceName(rc, workspace));
      el.append(drawTabDuration(standing, rc.ctx.ticker), drawTabStateGlyph(standing));
      drawn = { el, standing, onPick };
      buttons.set(key, drawn);
    } else {
      const duration = drawn.el.querySelector<HTMLElement>(`:scope > .${TAB_DURATION_CLASS}`);
      if (duration !== null && (standing.startedMs !== drawn.standing.startedMs || standing.endedMs !== drawn.standing.endedMs)) {
        stopTicking(duration);
        duration.replaceWith(drawTabDuration(standing, rc.ctx.ticker));
      }
      const glyph = drawn.el.querySelector<HTMLElement>(":scope > .merge-tab-glyph");
      if (glyph !== null) paintTabStateGlyph(glyph, standing);
      drawn.standing = standing;
      drawn.onPick = onPick;
    }
    const label = drawn.el.querySelector(":scope > .merge-tab-label");
    if (label !== null && label.textContent !== word) label.textContent = word;
    drawn.el.setAttribute("data-merge-tab", kind);
    drawn.el.setAttribute("data-tab-state", standing.state);
    if (standing.outcome === undefined) drawn.el.removeAttribute("data-tab-outcome");
    else drawn.el.setAttribute("data-tab-outcome", standing.outcome);
    drawn.el.setAttribute("aria-selected", active ? "true" : "false");
    drawn.el.classList.toggle("is-active", active);
    return drawn.el;
  }

  function drawFollow(record: MergeRecord, pinned: boolean): void {
    if (record.standing.case !== "live") {
      replaceTicking(followLine);
      return;
    }
    if (!pinned) {
      replaceTicking(followLine, [note("Following the current step")]);
      return;
    }
    const again = createControl();
    again.className = "merge-follow-again";
    again.textContent = "Follow the current step";
    again.addEventListener("click", () => {
      follow(record, pick);
      draw();
    });
    replaceTicking(followLine, [note("Staying on your tab."), again]);
  }

  /** The rows of STEP, or what stands in for them. */
  function drawStepPanel(step: MergeStep, rows: readonly RowTab[]): void {
    panel.setAttribute("data-merge-step", step.kind.case ?? "");
    const own = rows.filter((r) => r.tab.stepId === step.id);
    const elsewhere = stepWorkspace(step);
    const head = rc.bubbleRow;
    if (elsewhere !== undefined && head !== undefined && elsewhere.ref?.id !== head.own.id) {
      // ANOTHER MERGE'S CONFLICT: its agent's work shows in its own workspace.
      detail.drop();
      const line = note("Its agent's work shows in that workspace: ");
      line.append(workspaceName(rc, elsewhere));
      const files = own
        .filter((r) => r.kind === "conflictResolution")
        .map((r) => drawFeedMergeConflictFiles(r.tab.kind.case === "conflictResolution" ? r.tab.kind.value.files : []));
      replaceTicking(panel, [line, ...files]);
      return;
    }
    if (own.length === 0) {
      detail.drop();
      replaceTicking(panel, [note(NO_STEP_DETAIL)]);
      return;
    }
    detail.draw(own, step.id, step.label?.text ?? "");
  }

  /** HOST as an area of tab rows' content, with the panels it keeps. */
  function detailArea(host: HTMLElement) {
    const kept = new Map<string, DrawnPanel>();
    const details = part("div", "merge-step-details");
    const list = part("div", "merge-step-list");
    return {
      /**
       * Draw ROWS. A REBASE OPENS ITS COMMITS ONE AT A TIME: the opened one,
       * remembered under KEY, stands in place of the list, under the path back to
       * it, whose first part reads LABEL.
       */
      draw(rows: readonly RowTab[], key: string, label: string): void {
        const commits = rows.filter((r) => r.kind === "rebaseCommit");
        const opened = openedIn(rc.ctx);
        const at = commits.find((r) => r.id === opened.get(key));
        if (at === undefined) {
          drawRows(details, rows.filter((r) => r.kind !== "rebaseCommit"), kept);
          replaceTicking(list, commits.map((commit) => commitRow(commit, () => {
            opened.set(key, commit.id);
            draw();
          })));
          placeChildren(host, [details, list]);
          return;
        }
        drawRows(details, [at], kept);
        const toList = (): void => {
          opened.delete(key);
          draw();
        };
        replaceTicking(list, [drillPath([{ label, open: toList }, { label: commitWords(at), open: draw }])]);
        placeChildren(host, [list, details]);
      },
      drop(): void {
        dropPanels(kept);
        stopTicking(list);
      },
    };
  }

  /** One commit of a rebase's list: its state, its words and its time. */
  function commitRow(commit: RowTab, open: () => void): HTMLElement {
    const el = createControl();
    el.className = "merge-commit-row";
    el.setAttribute("data-tab-state", commit.state);
    el.append(drawTabStateGlyph(commit), drawFeedMergeTabLabel(commit.label), drawTabDuration(commit, rc.ctx.ticker));
    onOwnClick(el, open);
    return el;
  }

  /** Draw ROWS' panels into HOST, keeping each panel while its row stays. */
  function drawRows(host: HTMLElement, rows: readonly RowTab[], kept: Map<string, DrawnPanel>): void {
    const ids = new Set(rows.map((r) => r.id));
    for (const [id, drawn] of kept) {
      if (ids.has(id)) continue;
      stopTicking(drawn.el);
      kept.delete(id);
    }
    const els = rows.map((row) => {
      const drawn = kept.get(row.id);
      if (drawn !== undefined && drawn.tab.kind === row.kind && drawn.panel.update(row)) {
        drawn.tab = row;
        drawSummary(drawn.summary, row);
        return drawn.el;
      }
      if (drawn !== undefined) stopTicking(drawn.el);
      const next = mergeTabPanel(row, view, rc);
      const el = part("div", "merge-step-detail");
      el.setAttribute("data-merge-tab-body", row.kind);
      const summary = part("div", "merge-tab-summary");
      drawSummary(summary, row);
      // A STEP WITH SEVERAL OF THESE says which each is.
      if (NAMED_KINDS.includes(row.kind)) el.append(drawFeedMergeTabLabel(row.label));
      el.append(summary, ...next.nodes);
      kept.set(row.id, { tab: row, panel: next, el, summary });
      // A panel newly drawn shows its newest page.
      queueMicrotask(() => next.opened?.());
      return el;
    });
    placeChildren(host, els);
  }

  function dropPanels(kept: Map<string, DrawnPanel>): void {
    for (const drawn of kept.values()) stopTicking(drawn.el);
    kept.clear();
  }

  draw();
  const unsubscribeRows = view.onChange(draw);
  const unsubscribeHead = rc.bubbleRow?.subscribe(draw);
  return {
    dispose(): void {
      unsubscribeRows();
      unsubscribeHead?.();
      stopTicking(root);
      // A button folded or switched away is off the root and still holds its clock.
      for (const drawn of buttons.values()) stopTicking(drawn.el);
      root.remove();
    },
  };
};

/** The merge tab rows of a sub-feed that hold detail, in feed order. */
function tabRowsOf(rows: readonly FeedRow[]): RowTab[] {
  const out: RowTab[] = [];
  for (const row of rows) {
    if (row.row.case !== "mergeTab") continue;
    const tab: FeedMergeTab = row.row.value;
    if (GROUPING_KINDS.includes(tab.kind.case ?? "")) continue;
    out.push(readMergeTab(row, tab));
  }
  return out;
}

/** The sub-feed's ordinary rows that name no tab row of it, drawn the ordinary way. */
function strayRows(view: SubfeedView): HTMLElement[] {
  const tabs = new Set(view.rows().flatMap((row) => (row.row.case === "mergeTab" ? [row.id?.value] : [])));
  const out: HTMLElement[] = [];
  for (const row of view.rows()) {
    const parent = row.parent?.row?.value;
    if (row.row.case === "mergeTab" || (parent !== undefined && tabs.has(parent))) continue;
    log.warn("a merge sub-feed row names no drawn tab; drawing it apart", {
      operation: "merge.unplaced-row",
      context: { row: row.id?.value ?? "unset", parent: parent ?? "none" },
    });
    out.push(view.drawRow(row));
  }
  return out;
}

/** The record on the bubble's head row, as last pushed; undefined for a head stored before records. */
function recordOfHead(rc: RowContext): MergeRecord | undefined {
  const row = rc.bubbleRow?.row() ?? rc.row;
  if (row.row.case !== "activity" || row.row.value.unit.case !== "merge") return undefined;
  return row.row.value.unit.value.head?.record;
}

function historyNotes(record: MergeRecord): HTMLElement[] {
  if (record.historyMissing === undefined) return [];
  const from = new Date(msOf(record.historyMissing.recordedFromMs, "MergeRecord.history_missing.recorded_from_ms"));
  return [note(`This merge was recorded from ${from.toLocaleTimeString()}; earlier steps are missing.`)];
}

/** A commit row's words, as its path reads: its short hash and its subject. */
function commitWords(commit: RowTab): string {
  const words = commit.label.words;
  return words.case === "commit" ? `${words.value.shortSha} ${words.value.subject}` : (words.value ?? "");
}

function kindOfTab(tab: MergeTab): string {
  return tab.kind.case ?? "";
}

function part(tag: "div" | "span", className: string): HTMLElement {
  const el = document.createElement(tag);
  el.className = className;
  return el;
}

function note(text: string): HTMLElement {
  const el = part("span", "merge-note");
  el.textContent = text;
  return el;
}

/** The body's breadcrumb bar, made once per mount. */
const crumbs = new WeakMap<HTMLElement, HTMLElement>();
function breadcrumbsOf(mount: HTMLElement): HTMLElement {
  let el = crumbs.get(mount);
  if (el === undefined) {
    el = part("div", "feed-breadcrumbs");
    el.setAttribute("data-breadcrumbs", "");
    crumbs.set(mount, el);
  }
  return el;
}
