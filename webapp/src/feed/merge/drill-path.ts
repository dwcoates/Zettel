/**
 * drill-path — the path over what a step opened: `< back  running / webapp /
 * test`, every part a control that opens its level.
 *
 * THE ONE PATH of the merge bubble: a run's suites and tests (run-tests.ts), a
 * rebase's commits (merge-body.ts) and a deploy's services
 * (cards/hot-reload.ts) each open under it. Which level is open is each one's
 * own; this module draws the bar and keeps, for the page's life, how deep the
 * reader left each list.
 */
import { createControl, onOwnClick } from "../../control.js";
import type { AppContext } from "../../rpc/context.js";

/** One level of a path: what it reads, and what opens it. */
export interface PathPart {
  readonly label: string;
  readonly open: () => void;
}

/** The bar for PARTS, outermost first; back opens the level above the last. */
export function drillPath(parts: readonly PathPart[]): HTMLElement {
  const bar = document.createElement("div");
  bar.className = "merge-path";
  const up = parts[parts.length - 2];
  if (up !== undefined) bar.append(part("< back", "merge-path-back", up.open));
  parts.forEach((p, i) => {
    if (i > 0) bar.append(" / ");
    bar.append(part(p.label, "merge-path-part", p.open));
  });
  return bar;
}

function part(label: string, className: string, open: () => void): HTMLElement {
  const el = createControl();
  el.className = className;
  el.textContent = label;
  onOwnClick(el, open);
  return el;
}

const opened = new WeakMap<AppContext, Map<string, string>>();

/** What the reader opened in each list, by the list's key: a tab shown again is where it was. */
export function openedIn(ctx: AppContext): Map<string, string> {
  let held = opened.get(ctx);
  if (held === undefined) opened.set(ctx, (held = new Map<string, string>()));
  return held;
}
