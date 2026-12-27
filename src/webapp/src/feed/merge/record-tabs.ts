/**
 * record-tabs — the merge bubble's tabs and subtabs, read off its merge's
 * record (frontend.v1.MergeRecord), and which of them the reader sees.
 *
 * THE DAEMON'S RECORD IS THE ONLY WORDING AND ORDER: the top tabs are its
 * tabs, left to right, a tab's subtabs its steps, and the last of each is
 * current. THE VIEW FOLLOWS THE CURRENT STEP until the reader picks another;
 * picking the current one follows again, and so does the control under the
 * panel. Old top tabs fold behind "+N earlier".
 */
import type { MergeRecord, MergeSpan, MergeStep, MergeTab, MergeWorkspace } from "../../../../../proto/gen/ts/frontend/v1/merge_record_pb";
import { msOf, requireCase, requireMessage, unreachableArm } from "../../rpc/strict.js";
import { MalformedView } from "../../rpc/malformed.js";
import type { TabStanding } from "./tab-strip.js";

const PATH = "MergeRecord";

/** How many top tabs are drawn before the older ones fold. */
export const SHOWN_TABS = 7;

/** The reader's pick: nothing while the view follows the current step. */
export interface Pick {
  /** The top tab the reader stays on, by id. */
  top?: string;
  /** The subtab the reader stays on in a top tab, by the tab's id. */
  readonly steps: Map<string, string>;
  /** Whether the folded older tabs are drawn. */
  earlier: boolean;
}

/** A pick that follows the current step. */
export function following(): Pick {
  return { steps: new Map(), earlier: false };
}

/** What a record draws under a pick. */
export interface TabsView {
  /** The top tabs drawn, oldest first. */
  readonly tabs: readonly MergeTab[];
  /** How many older ones are folded away. */
  readonly folded: number;
  readonly tab: MergeTab;
  readonly step: MergeStep;
  /** True while the reader's pick holds the view somewhere. */
  readonly pinned: boolean;
}

/** RECORD's tabs as PICK shows them. A record has at least one tab and step. */
export function viewRecord(record: MergeRecord, pick: Pick): TabsView {
  const last = lastOf(record.tabs, `${PATH}.tabs`);
  const tab = record.tabs.find((t) => t.id === pick.top) ?? last;
  const current = lastOf(tab.steps, `${PATH}.tabs.steps`);
  const step = tab.steps.find((s) => s.id === pick.steps.get(tab.id)) ?? current;
  const folded = pick.earlier || record.tabs.length <= SHOWN_TABS ? 0 : record.tabs.length - SHOWN_TABS + 1;
  return {
    tabs: record.tabs.slice(folded),
    folded,
    tab,
    step,
    pinned: tab !== last || step !== current,
  };
}

/** Stay on top tab ID; picking the current one follows again. */
export function pickTab(record: MergeRecord, pick: Pick, id: string): void {
  if (id === lastOf(record.tabs, `${PATH}.tabs`).id) {
    pick.top = undefined;
    pick.steps.delete(id);
    return;
  }
  pick.top = id;
}

/** Stay on subtab STEP of top tab TAB; picking the current one follows again. */
export function pickStep(record: MergeRecord, pick: Pick, tab: MergeTab, step: string): void {
  const currentTab = tab.id === lastOf(record.tabs, `${PATH}.tabs`).id;
  if (currentTab && step === lastOf(tab.steps, `${PATH}.tabs.steps`).id) {
    pick.top = undefined;
    pick.steps.delete(tab.id);
    return;
  }
  pick.top = tab.id;
  pick.steps.set(tab.id, step);
}

/** Follow the current step again. */
export function follow(record: MergeRecord, pick: Pick): void {
  pick.top = undefined;
  pick.steps.delete(lastOf(record.tabs, `${PATH}.tabs`).id);
}

function lastOf<T>(items: readonly T[], path: string): T {
  const last = items[items.length - 1];
  if (last === undefined) throw new MalformedView(path, "a merge record lists none");
  return last;
}

/** A span's state and instants, as a tab's clock and mark are drawn from them. */
export function standingOf(span: MergeSpan | undefined, paused: boolean, path: string): TabStanding {
  const message = requireMessage(span, path);
  const state = requireCase(message.state, `${path}.state`);
  const startedMs = msOf(message.startedAtMs, `${path}.started_at_ms`);
  switch (state.case) {
    case "live":
      return { state: paused ? "onHold" : "live", startedMs };
    case "passed":
      return { state: "settled", outcome: "succeeded", startedMs, endedMs: msOf(state.value.endedAtMs, `${path}.passed.ended_at_ms`) };
    case "failed":
      return { state: "settled", outcome: "failed", startedMs, endedMs: msOf(state.value.endedAtMs, `${path}.failed.ended_at_ms`) };
    default: {
      const other: { case: string } = state;
      return unreachableArm(`${path}.state`, other.case);
    }
  }
}

/** The workspace a step is one's alone, undefined when it covers the record. */
export function stepWorkspace(step: MergeStep): MergeWorkspace | undefined {
  return step.workspace;
}
