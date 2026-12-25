/**
 * child-popup — a panel's one child popup and the entry that opens it: the
 * version popup's "workspaces" entry. A row's panel has none; every fact it
 * states is inline in it (owner request, 2026-12-25).
 *
 * THE CHILD POPUP STANDS TO THE PANEL AS THE PANEL STANDS TO ITS OPENER:
 * beside it, meeting its right edge with no gap, its top on the entry's line,
 * placed by the same `clampBeside`. It is the entry's own descendant, so the
 * pointer travelling from the panel into it never leaves the panel.
 */
import { createLogger } from "../log.js";
import { placeBeside } from "../placement.js";
import { clampBeside, type Rect, type RevealPlacement, type Viewport } from "../topbar/clamp.js";

const log = createLogger("webapp.sidebar.child-popup");

/** The class of a panel's child popup entry. */
export const CHILD_ENTRY_CLASS = "detail-more";

/** The class of the child popup inside the entry. */
export const CHILD_PANEL_CLASS = "detail-sub";

/** DETAIL's child popup entry, or null while it has none. */
export function childEntry(detail: HTMLElement): HTMLElement | null {
  return detail.querySelector<HTMLElement>(`:scope > .${CHILD_ENTRY_CLASS}`);
}

/** The child popup inside ENTRY. Throws when the entry has none: every entry is drawn with one. */
function entryPanel(entry: HTMLElement): HTMLElement {
  const sub = entry.querySelector<HTMLElement>(`:scope > .${CHILD_PANEL_CLASS}`);
  if (sub === null) {
    log.error("a panel's child popup entry has no popup", {
      operation: "sidebar.popup.child-no-popup",
      context: { html: entry.outerHTML.slice(0, 200) },
    });
    throw new Error("zettel: a panel's child popup entry has no popup");
  }
  return sub;
}

/**
 * DETAIL's one child popup, its entry, reading LABEL, drawn at the panel's
 * bottom the first time it is asked for. The entry is hidden until
 * `syncChildEntry` finds a fact in the popup.
 */
export function childPopup(detail: HTMLElement, label: string): HTMLElement {
  const existing = childEntry(detail);
  if (existing !== null) return entryPanel(existing);
  const entry = document.createElement("div");
  entry.className = CHILD_ENTRY_CLASS;
  entry.tabIndex = 0;
  entry.hidden = true;
  const text = document.createElement("span");
  text.className = "detail-more-label";
  text.textContent = label;
  const sub = document.createElement("div");
  sub.className = CHILD_PANEL_CLASS;
  entry.append(text, sub);
  detail.appendChild(entry);
  return sub;
}

/** Set the words of DETAIL's child popup entry to LABEL. Nothing while it has no entry. */
export function labelChildPopup(detail: HTMLElement, label: string): void {
  const text = childEntry(detail)?.querySelector<HTMLElement>(":scope > .detail-more-label");
  if (text !== null && text !== undefined) text.textContent = label;
}

/** Draw DETAIL's details entry exactly while its popup states at least one fact. */
export function syncChildEntry(detail: HTMLElement): void {
  const entry = childEntry(detail);
  if (entry === null) return;
  const empty = (entryPanel(entry).textContent ?? "").trim() === "";
  entry.hidden = empty;
  if (empty) entry.classList.remove("open");
}

/**
 * Where the child popup lands beside PANEL, its top on ENTRY's line: the
 * row panel's own placement (`clampBeside`) with the panel's right edge as
 * the anchor's.
 */
export function childPlacement(panel: Rect, entry: Rect, sub: Rect, viewport: Viewport): RevealPlacement {
  return clampBeside(childAnchor(panel, entry), sub, viewport);
}

/** What the child popup stands beside: PANEL's right edge, on ENTRY's line. */
export function childAnchor(panel: Rect, entry: Rect): Rect {
  return {
    left: panel.left,
    right: panel.right,
    width: panel.width,
    top: entry.top,
    bottom: entry.bottom,
    height: entry.bottom - entry.top,
  };
}

/** Place DETAIL's open child popup beside it, measuring with MEASURE inside VIEWPORT. Nothing while it is shut. */
export function placeChildPopup(detail: HTMLElement, measure: (el: Element) => Rect, viewport: Viewport): void {
  const entry = childEntry(detail);
  if (entry === null || !entry.classList.contains("open")) return;
  placeBeside(entryPanel(entry), childAnchor(measure(detail), measure(entry)), viewport, measure);
}

/** Open DETAIL's child popup (a drawn entry only) and place it with PLACE. */
export function openChildPopup(detail: HTMLElement, place: () => void): void {
  const entry = childEntry(detail);
  if (entry === null || entry.hidden || entry.classList.contains("open")) return;
  entry.classList.add("open");
  log.debug("opening a panel's child popup", {
    operation: "sidebar.popup.child-open",
    context: { workspace: detail.closest("[data-roster-row]")?.getAttribute("data-roster-row") ?? null },
  });
  place();
}

/** Shut DETAIL's child popup. */
export function closeChildPopup(detail: HTMLElement): void {
  childEntry(detail)?.classList.remove("open");
}

/**
 * Open DETAIL's child popup as the pointer or the focus reaches its entry
 * or the entry is activated, and shut it as both leave the entry and its
 * popup. Delegated on the panel, so an entry drawn after this (the version
 * popup's, on its first fill) is wired too. PLACE places the popup.
 */
export function wireChildEntry(detail: HTMLElement, place: () => void): void {
  const inEntry = (node: EventTarget | null): boolean => {
    const entry = childEntry(detail);
    return entry !== null && node instanceof Node && entry.contains(node);
  };
  const open = (event: Event): void => {
    if (inEntry(event.target)) openChildPopup(detail, place);
  };
  const shut = (event: Event): void => {
    const next = (event as MouseEvent | FocusEvent).relatedTarget;
    if (inEntry(event.target) && !inEntry(next)) closeChildPopup(detail);
  };
  detail.addEventListener("mouseover", open);
  detail.addEventListener("focusin", open);
  detail.addEventListener("click", open);
  detail.addEventListener("keydown", (event) => {
    if (event.key === "Enter" || event.key === " ") open(event);
  });
  detail.addEventListener("mouseout", shut);
  detail.addEventListener("focusout", shut);
}
