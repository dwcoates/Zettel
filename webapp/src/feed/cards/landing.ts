/**
 * landing — A MERGE QUEUE LEAD'S LANDING (frontend.v1.FeedLanding; owner
 * ruling, 2026-12-25): one bubble in the lead's own feed for everything one
 * landing does, a tab per phase.
 *
 * THE MERGE BUBBLE'S FRAME (`drawMergeFrame`: glyph, label, badge, clock) over
 * a strip of the merge bubble's own tabs, oldest first, and the shown tab's
 * panel: a gate attempt's (fix-gate.ts) or the deploy's hot reload's
 * (hot-reload.ts).
 *
 * WHICH TAB IS SHOWN: the newest, until the reader picks another. The pick is
 * the reader's and survives a push that only moves a tab's content; a tab that
 * appears or changes state lets it go, so the bubble goes back to what the
 * landing is doing. Both are kept as attributes on the card, which the next
 * draw reads off `rc.previous`.
 *
 * A HANDLER FINDS ITS CARD FROM ITS OWN BUTTON, never from the draw's closure:
 * a push over a card the reader scrolled moves the fresh buttons into the
 * standing card (keep-scroll.ts), so the draw's own card is not the one shown.
 */
import { createControl, onOwnClick } from "../../control.js";
import { queryAll } from "../../dom.js";
import { createLogger } from "../../log.js";
import { msOf, requireCase, requireMessage, unreachableArm } from "../../rpc/strict.js";
import { drawTabDuration, drawTabStateGlyph, type TabStanding } from "../merge/tab-strip.js";
import { armName } from "../renderers.js";
import type { RowContext } from "../renderers.js";
import { replaceTicking } from "../ticking.js";
import { drawFixGatePanel } from "./fix-gate.js";
import { drawHotReloadPanel } from "./hot-reload.js";
import { drawMergeFrame, type MergeFrameState } from "./merge-frame.js";
import type { FeedLanding, FeedLandingTab } from "../../../../proto/gen/ts/frontend/v1/feed_pb";

const log = createLogger("webapp.feed.cards.landing");

const PATH = "FeedLanding";

/** The attribute the card keeps the reader's picked tab under, absent for none. */
export const PICKED_TAB_ATTRIBUTE = "data-picked-tab";

/** The attribute the card keeps its tabs and their states under. */
export const TAB_STATES_ATTRIBUTE = "data-tab-states";

/** The attribute a tab's button and the shown panel carry the tab's id under. */
export const TAB_ATTRIBUTE = "data-landing-tab";

/** One tab as the strip and the panel read it. */
interface LandingTab extends TabStanding {
  readonly id: string;
  readonly label: string;
  /** Draw the tab's panel, over PREVIOUS when a panel of the same tab stood. */
  readonly panel: (previous: HTMLElement | null) => HTMLElement;
}

/** A landing: the merge-styled head, the tab strip, and the shown tab's panel. */
export function drawFeedLanding(msg: FeedLanding, rc: RowContext): HTMLElement {
  const head = requireMessage(msg.head, `${PATH}.head`);
  const card = drawMergeFrame(
    {
      kind: "landing",
      label: requireMessage(head.label, `${PATH}.head.label`).text,
      badge: requireMessage(head.badge, `${PATH}.head.badge`).text,
    },
    msg.state,
    rc,
    `${PATH}.state`,
  );
  const tabs = msg.tabs.map((tab, i) => readTab(tab, rc, `${PATH}.tabs[${i}]`));
  const newest = tabs[tabs.length - 1];
  // A landing has a tab from its first draw: an empty strip is malformed.
  requireMessage(newest, `${PATH}.tabs`);
  const states = tabs.map((tab) => [tab.id, tab.state, tab.outcome ?? ""].join(":")).join(" ");
  card.setAttribute(TAB_STATES_ATTRIBUTE, states);

  const strip = document.createElement("div");
  strip.className = "merge-strip is-nested";
  strip.append(...tabs.map((tab) => drawTab(tab, rc)));
  const panel = document.createElement("div");
  panel.className = "merge-tab-panel landing-panel";
  card.append(strip, panel);

  const picked = keptPick(rc.previous, states, tabs);
  if (picked !== null) card.setAttribute(PICKED_TAB_ATTRIBUTE, picked.id);
  show(card, picked ?? newest, rc.previous?.querySelector<HTMLElement>(".landing-panel") ?? null);
  return card;
}

/** The reader's pick on PREVIOUS, while no tab of it appeared or changed state. */
function keptPick(previous: HTMLElement | undefined, states: string, tabs: readonly LandingTab[]): LandingTab | null {
  const id = previous?.getAttribute(PICKED_TAB_ATTRIBUTE) ?? null;
  if (id === null) return null;
  if (previous?.getAttribute(TAB_STATES_ATTRIBUTE) === states) return tabs.find((tab) => tab.id === id) ?? null;
  log.debug("a landing's tab appeared or changed state; the newest tab is shown", {
    operation: "feed.landing.select",
    context: { released: id },
  });
  return null;
}

/** Show TAB on CARD: its button active, its panel drawn over the panel STOOD when that showed the same tab. */
function show(card: HTMLElement, tab: LandingTab, stood: HTMLElement | null): void {
  for (const button of queryAll(card, ".merge-strip > .merge-tab")) {
    const active = button.getAttribute(TAB_ATTRIBUTE) === tab.id;
    button.classList.toggle("is-active", active);
    button.setAttribute("aria-selected", active ? "true" : "false");
  }
  const panel = card.querySelector<HTMLElement>(":scope > .landing-panel");
  if (panel === null) throw new Error("a landing card has no panel");
  const same = stood?.getAttribute(TAB_ATTRIBUTE) === tab.id;
  const body = tab.panel(same ? (stood?.firstElementChild as HTMLElement | null) : null);
  panel.setAttribute(TAB_ATTRIBUTE, tab.id);
  replaceTicking(panel, [body]);
}

/** TAB's button, which picks it. */
function drawTab(tab: LandingTab, rc: RowContext): HTMLElement {
  const el = createControl();
  el.className = "merge-tab";
  el.setAttribute(TAB_ATTRIBUTE, tab.id);
  el.setAttribute("data-tab-state", tab.state);
  if (tab.outcome !== undefined) el.setAttribute("data-tab-outcome", tab.outcome);
  const label = document.createElement("span");
  label.className = "merge-tab-label";
  label.textContent = tab.label;
  el.append(label, drawTabDuration(tab, rc.ctx.ticker), drawTabStateGlyph(tab));
  onOwnClick(el, () => {
    const card = el.closest<HTMLElement>(".tool-card.landing");
    if (card === null) return;
    card.setAttribute(PICKED_TAB_ATTRIBUTE, tab.id);
    show(card, tab, null);
    log.debug("the reader picked a landing's tab", { operation: "feed.landing.select", context: { tab: tab.id } });
  });
  return el;
}

/** Read one tab: its id, its phase's label and standing, and its panel. */
function readTab(tab: FeedLandingTab, rc: RowContext, path: string): LandingTab {
  const id = requireMessage(tab.id, `${path}.id`).value;
  const phase = requireCase(tab.phase, `${path}.phase`);
  switch (phase.case) {
    case "testing": {
      const gate = phase.value;
      const head = requireMessage(gate.head, `${path}.testing.head`);
      return {
        id,
        label: requireMessage(head.label, `${path}.testing.head.label`).text,
        ...standingOf(gate.state, `${path}.testing.state`),
        panel: () => drawFixGatePanel(gate, rc),
      };
    }
    case "reloading": {
      const reload = phase.value;
      const head = requireMessage(reload.head, `${path}.reloading.head`);
      return {
        id,
        label: requireMessage(head.label, `${path}.reloading.head.label`).text,
        ...standingOf(reload.state, `${path}.reloading.state`),
        panel: (previous) => drawHotReloadPanel(reload, rc, previous),
      };
    }
    default:
      return unreachableArm(`${path}.phase`, armName(phase));
  }
}

/** A phase's state as a tab's glyph and clock read it. */
function standingOf(state: MergeFrameState, path: string): TabStanding {
  const st = requireCase(state, path);
  const startedMs = msOf(st.value.startedAtMs, `${path}.${st.case}.started_at_ms`);
  if (st.case === "live") return { state: "live", startedMs };
  return {
    state: "settled",
    outcome: requireCase(st.value.outcome, `${path}.settled.outcome`).case,
    startedMs,
    endedMs: msOf(st.value.endedAtMs, `${path}.settled.ended_at_ms`),
  };
}
