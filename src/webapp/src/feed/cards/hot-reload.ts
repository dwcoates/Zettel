/**
 * hot-reload — A DEPLOY'S HOT RELOAD (frontend.v1.FeedHotReload; owner
 * request, 2026-11-20): the detail of a merge bubble's deploying step
 * (merge/tab-panels.ts). It is one of two views:
 *
 *   - THE LIST: the deploy's shared steps (the protobufs), then one row per
 *     service, each its state's glyph, its name, its words and summary, and
 *     its clock. A service row is a button.
 *   - A SERVICE'S DETAIL, once the reader selects its row: the path back to
 *     the list (merge/drill-path.ts), the service's own row, what reloading it means, its builds,
 *     its steps, and its running copies (each workspace's shim, each web
 *     view), each a row of the same shape.
 *
 * THE SELECTION IS THE READER'S, and it survives every push: the panel is
 * drawn whole, and the new draw reads the selected service off the panel that
 * stood. A service the push no longer lists returns the reader to the list. A
 * row finds the panel it swaps from itself, since a push over a scrolled card
 * moves fresh rows into the standing panel (keep-scroll.ts).
 *
 * THE DAEMON RESOLVED EVERY WORD. The client draws each state's glyph and
 * clock from its arm, and composes nothing but "·" between words and
 * summary, and "→" between two builds.
 */
import { armButtonRole, onOwnClick } from "../../control.js";
import { decorativeElement } from "../../dom.js";
import { liveElapsedClock, settledElapsedClock } from "../../elapsed-clock.js";
import { createLogger } from "../../log.js";
import { msOf, requireCase, requireMessage, unreachableArm } from "../../rpc/strict.js";
import { armName } from "../renderers.js";
import type { RowContext } from "../renderers.js";
import { drillPath } from "../merge/drill-path.js";
import { replaceTicking } from "../ticking.js";
import type {
  FeedHotReload,
  FeedHotReloadBuilds,
  FeedHotReloadService,
  FeedHotReloadState,
} from "../../../../../proto/gen/ts/frontend/v1/feed_pb";

const log = createLogger("webapp.feed.cards.hot-reload");

const PATH = "FeedHotReload";

/** The attribute the panel keeps the selected service's name under. */
export const SELECTED_SERVICE_ATTRIBUTE = "data-selected-service";

/** The glyph and tone each state arm is drawn with. */
const STATE_MARKS = {
  scheduled: { glyph: "○", tone: "is-scheduled" },
  running: { glyph: "●", tone: "is-live is-passing" },
  waiting: { glyph: "●", tone: "is-waiting" },
  done: { glyph: "✓", tone: "is-succeeded" },
  unchanged: { glyph: "✓", tone: "is-unchanged" },
  failed: { glyph: "✗", tone: "is-failed" },
  skipped: { glyph: "–", tone: "is-skipped" },
} as const satisfies Record<string, { glyph: string; tone: string }>;

/**
 * A deploy's hot reload: the list or a service's detail, PREVIOUS being the
 * panel that stood. OPENED keeps which service the reader opened, under KEY, for
 * a panel drawn again with none standing.
 */
export function drawHotReloadPanel(
  msg: FeedHotReload,
  rc: RowContext,
  previous: HTMLElement | null,
  opened?: { readonly services: Map<string, string>; readonly key: string },
): HTMLElement {
  const body = document.createElement("div");
  body.className = "hot-reload-body";
  const stood = previous === null ? opened?.services.get(opened.key) : previous.getAttribute(SELECTED_SERVICE_ATTRIBUTE);
  show(body, msg, rc, stood ?? null, (name) => {
    if (name === null) opened?.services.delete(opened.key);
    else opened?.services.set(opened.key, name);
  });
  return body;
}

/** Show service NAME, or the list for null, in the panel FROM stands in. */
type SelectService = (from: HTMLElement, name: string | null) => void;

/** The name a service row is drawn and selected by. */
function serviceName(svc: FeedHotReloadService, path: string): string {
  return requireMessage(svc.name, `${path}.name`).text;
}

/**
 * Draw BODY as the detail of service NAME, or as the list when NAME is null
 * or names no service of MSG, and record the selection on it.
 */
function show(
  body: HTMLElement,
  msg: FeedHotReload,
  rc: RowContext,
  name: string | null,
  picked: (name: string | null) => void,
): void {
  const at = name === null ? -1 : msg.services.findIndex((svc, i) => serviceName(svc, `${PATH}.services[${i}]`) === name);
  if (name !== null && at < 0) {
    log.debug("the selected hot reload service is no longer listed; showing the list", {
      operation: "feed.hot_reload.select",
      context: { service: name },
    });
  }
  const select: SelectService = (from, next) => {
    const shown = from.closest<HTMLElement>(".hot-reload-body");
    if (shown === null) return;
    picked(next);
    show(shown, msg, rc, next, picked);
  };
  if (at < 0) {
    body.removeAttribute(SELECTED_SERVICE_ATTRIBUTE);
    replaceTicking(body, [drawList(msg, rc, select)]);
    return;
  }
  body.setAttribute(SELECTED_SERVICE_ATTRIBUTE, serviceName(msg.services[at], `${PATH}.services[${at}]`));
  replaceTicking(body, [drawDetail(msg.services[at], rc, `${PATH}.services[${at}]`, select)]);
}

/** The list view: the shared steps, then one selectable row per service. */
function drawList(msg: FeedHotReload, rc: RowContext, select: SelectService): HTMLElement {
  const el = document.createElement("div");
  el.className = "hot-reload-list list-rows";
  msg.steps.forEach((step, i) => {
    const path = `${PATH}.steps[${i}]`;
    const row = drawRow(requireMessage(step.name, `${path}.name`).text, step.state, null, rc, `${path}.state`);
    row.classList.add("hot-reload-shared-step");
    el.append(row);
  });
  msg.services.forEach((svc, i) => {
    const path = `${PATH}.services[${i}]`;
    const name = serviceName(svc, path);
    const row = drawRow(name, svc.state, svc.summary?.text ?? null, rc, `${path}.state`);
    row.classList.add("hot-reload-service");
    row.setAttribute("data-service", name);
    armButtonRole(row);
    onOwnClick(row, () => {
      select(row, name);
    });
    el.append(row);
  });
  return el;
}

/**
 * A service's detail: the path to it, its own row, what reloading it
 * means, its builds, its steps, then its running copies.
 */
function drawDetail(
  svc: FeedHotReloadService,
  rc: RowContext,
  path: string,
  select: SelectService,
): HTMLElement {
  const el = document.createElement("div");
  el.className = "hot-reload-detail";
  const name = serviceName(svc, path);
  const bar = drillPath([
    { label: "deploying", open: () => select(el, null) },
    { label: name, open: () => select(el, name) },
  ]);
  const top = drawRow(name, svc.state, svc.summary?.text ?? null, rc, `${path}.state`);
  top.classList.add("hot-reload-detail-head");
  const about = document.createElement("div");
  about.className = "hot-reload-about";
  about.textContent = requireMessage(svc.about, `${path}.about`).text;
  el.append(bar, top, about);
  if (svc.builds !== undefined) el.append(drawBuilds(svc.builds, `${path}.builds`));
  const steps = document.createElement("div");
  steps.className = "hot-reload-steps list-rows";
  svc.steps.forEach((step, i) => {
    steps.append(drawRow(requireMessage(step.name, `${path}.steps[${i}].name`).text, step.state, null, rc, `${path}.steps[${i}].state`));
  });
  el.append(steps);
  if (svc.instances.length > 0) {
    const instances = document.createElement("div");
    instances.className = "hot-reload-instances list-rows";
    svc.instances.forEach((inst, i) => {
      const at = `${path}.instances[${i}]`;
      instances.append(drawRow(requireMessage(inst.name, `${at}.name`).text, inst.state, null, rc, `${at}.state`));
    });
    el.append(instances);
  }
  return el;
}

/** "build 4f2a1c9 → 9be5151", or "build 9be5151" with no previous build. */
export function buildsText(builds: FeedHotReloadBuilds, path: string): string {
  const fresh = requireMessage(builds.fresh, `${path}.fresh`).shortHash;
  return builds.previous === undefined ? `build ${fresh}` : `build ${builds.previous.shortHash} → ${fresh}`;
}

function drawBuilds(builds: FeedHotReloadBuilds, path: string): HTMLElement {
  const el = document.createElement("div");
  el.className = "hot-reload-builds";
  el.textContent = buildsText(builds, path);
  return el;
}

/**
 * One row of the panel: its state's glyph, NAME, its state's words (and
 * SUMMARY after them), and its clock: ticking while it works or waits, the
 * span that ran once it is done or failed, none otherwise.
 */
export function drawRow(
  name: string,
  state: FeedHotReloadState | undefined,
  summary: string | null,
  rc: RowContext,
  path: string,
): HTMLElement {
  const st = requireCase(requireMessage(state, path).state, path);
  const row = document.createElement("div");
  row.className = "hot-reload-row";
  row.setAttribute("data-state", st.case);
  const words = requireMessage(st.value.words, `${path}.${st.case}.words`).text;
  let clock: HTMLElement | null = null;
  switch (st.case) {
    case "running":
    case "waiting":
      clock = liveElapsedClock(rc.ctx.ticker, "hot-reload-clock", msOf(st.value.startedAtMs, `${path}.${st.case}.started_at_ms`));
      break;
    case "done":
    case "failed": {
      const started = msOf(st.value.startedAtMs, `${path}.${st.case}.started_at_ms`);
      const ended = msOf(st.value.endedAtMs, `${path}.${st.case}.ended_at_ms`);
      if (started > 0) clock = settledElapsedClock("hot-reload-clock", ended - started);
      break;
    }
    case "scheduled":
    case "unchanged":
    case "skipped":
      break;
    default:
      return unreachableArm(path, armName(st));
  }
  const mark = STATE_MARKS[st.case];
  const glyph = decorativeElement("span", `merge-suite-glyph hot-reload-glyph ${mark.tone}`);
  glyph.textContent = mark.glyph;
  const label = document.createElement("span");
  label.className = "hot-reload-name";
  label.textContent = name;
  const said = document.createElement("span");
  said.className = "hot-reload-words";
  said.textContent = summary === null ? words : `${words} · ${summary}`;
  row.append(glyph, label, said);
  if (clock !== null) row.append(clock);
  return row;
}
