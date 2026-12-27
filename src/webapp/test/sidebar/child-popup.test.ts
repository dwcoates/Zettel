// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  CHILD_ENTRY_CLASS,
  CHILD_PANEL_CLASS,
  childEntry,
  childPlacement,
  childPopup,
  closeChildPopup,
  labelChildPopup,
  openChildPopup,
  placeChildPopup,
  syncChildEntry,
  wireChildEntry,
} from "../../src/sidebar/child-popup.js";
import { clampBeside, REVEAL_MARGIN_PX, type Rect } from "../../src/topbar/clamp.js";
import { captureLogRecords, forwardedRecord } from "../log-capture.js";

const rect = (left: number, top: number, width: number, height: number): Rect => ({
  left,
  top,
  width,
  height,
  right: left + width,
  bottom: top + height,
});

const VIEWPORT = { width: 1000, height: 800 };

/** A panel in the document, with one ordinary line. */
function panel(): HTMLElement {
  const detail = document.createElement("div");
  detail.className = "detail";
  detail.appendChild(document.createElement("dl"));
  document.body.appendChild(detail);
  return detail;
}

/** A panel whose child popup states one fact, its entry drawn. */
function panelWithChild(): { detail: HTMLElement; entry: HTMLElement; sub: HTMLElement } {
  const detail = panel();
  const sub = childPopup(detail, "workspaces");
  sub.textContent = "agent 98 MB";
  syncChildEntry(detail);
  const entry = childEntry(detail);
  if (entry === null) throw new Error("no entry drawn");
  return { detail, entry, sub };
}

afterEach(() => {
  document.body.replaceChildren();
});

describe("the child entry", () => {
  it("is absent from a panel nothing asked a child popup of", () => {
    expect(childEntry(panel())).toBeNull();
  });

  it("is drawn last in the panel, wearing its label, with its popup inside it", () => {
    // ARRANGE
    const detail = panel();
    // ACT
    const sub = childPopup(detail, "workspaces");
    // ASSERT
    const entry = detail.lastElementChild as HTMLElement;
    expect([entry.className, entry.textContent, sub.parentElement, sub.className]).toEqual([
      CHILD_ENTRY_CLASS,
      "workspaces",
      entry,
      CHILD_PANEL_CLASS,
    ]);
  });

  it("answers the same popup when asked again", () => {
    const detail = panel();
    expect(childPopup(detail, "workspaces")).toBe(childPopup(detail, "workspaces"));
  });

  it("is hidden while its popup states no fact", () => {
    // ARRANGE
    const detail = panel();
    childPopup(detail, "workspaces");
    // ACT
    syncChildEntry(detail);
    // ASSERT
    expect(childEntry(detail)?.hidden).toBe(true);
  });

  it("is drawn once its popup states a fact", () => {
    expect(panelWithChild().entry.hidden).toBe(false);
  });

  it("shuts and hides again when its popup is emptied", () => {
    // ARRANGE
    const { detail, entry, sub } = panelWithChild();
    entry.classList.add("open");
    sub.replaceChildren();
    // ACT
    syncChildEntry(detail);
    // ASSERT
    expect([entry.hidden, entry.classList.contains("open")]).toEqual([true, false]);
  });

  it("refuses an entry drawn without its popup", () => {
    // ARRANGE
    const detail = panel();
    const entry = document.createElement("div");
    entry.className = CHILD_ENTRY_CLASS;
    detail.appendChild(entry);
    // ACT / ASSERT
    expect(() => childPopup(detail, "workspaces")).toThrow(/has no popup/);
  });

  it("records an entry drawn without its popup in the canonical log", async () => {
    // ARRANGE
    const capture = captureLogRecords("error");
    const detail = panel();
    const entry = document.createElement("div");
    entry.className = CHILD_ENTRY_CLASS;
    detail.appendChild(entry);
    // ACT
    expect(() => childPopup(detail, "workspaces")).toThrow();
    // ASSERT
    await forwardedRecord(capture, "sidebar.popup.child-no-popup");
  });
});

describe("childPlacement", () => {
  it("meets the panel's right edge with no gap", () => {
    expect(childPlacement(rect(0, 100, 300, 200), rect(0, 260, 300, 20), rect(0, 0, 200, 80), VIEWPORT).left).toBe(300);
  });

  it("puts its top on the entry's line", () => {
    expect(childPlacement(rect(0, 100, 300, 200), rect(0, 260, 300, 20), rect(0, 0, 200, 80), VIEWPORT).top).toBe(260);
  });

  it("stands to the panel as the panel stands to its row: clampBeside against the panel's right edge on the entry's line", () => {
    // ARRANGE
    const panelBox = rect(0, 600, 300, 180);
    const entryBox = rect(0, 750, 300, 20);
    const sub = rect(0, 0, 200, 120);
    // ACT
    const placement = childPlacement(panelBox, entryBox, sub, VIEWPORT);
    // ASSERT
    expect(placement).toEqual(clampBeside(rect(0, 750, 300, 20), sub, VIEWPORT));
  });

  it("slides up only as far as the window's bottom edge demands", () => {
    expect(childPlacement(rect(0, 600, 300, 180), rect(0, 750, 300, 20), rect(0, 0, 200, 120), VIEWPORT).top).toBe(
      800 - REVEAL_MARGIN_PX - 120,
    );
  });
});

describe("placing the child popup", () => {
  const measured = new Map<string, Rect>();
  const measure = (el: Element): Rect =>
    measured.get(el.className.split(" ")[0] ?? "") ?? rect(0, 0, 0, 0);

  it("places an open popup beside the panel, on the entry's line", () => {
    // ARRANGE
    const { detail, entry, sub } = panelWithChild();
    entry.classList.add("open");
    measured.set("detail", rect(0, 40, 260, 160));
    measured.set(CHILD_ENTRY_CLASS, rect(0, 180, 260, 18));
    measured.set(CHILD_PANEL_CLASS, rect(0, 0, 180, 60));
    // ACT
    placeChildPopup(detail, measure, VIEWPORT);
    // ASSERT
    expect([sub.style.left, sub.style.top, sub.style.maxHeight]).toEqual(["260px", "180px", `${800 - 180 - REVEAL_MARGIN_PX}px`]);
  });

  it("places nothing while the popup is shut", () => {
    // ARRANGE
    const { detail, sub } = panelWithChild();
    // ACT
    placeChildPopup(detail, measure, VIEWPORT);
    // ASSERT
    expect(sub.style.left).toBe("");
  });
});

describe("opening and shutting the child popup", () => {
  it("opens a drawn entry and places it", () => {
    // ARRANGE
    const { detail, entry } = panelWithChild();
    const place = vi.fn();
    // ACT
    openChildPopup(detail, place);
    // ASSERT
    expect([entry.classList.contains("open"), place.mock.calls.length]).toEqual([true, 1]);
  });

  it("opens nothing for an entry hidden for want of facts", () => {
    // ARRANGE
    const detail = panel();
    childPopup(detail, "workspaces");
    syncChildEntry(detail);
    const place = vi.fn();
    // ACT
    openChildPopup(detail, place);
    // ASSERT
    expect([childEntry(detail)?.classList.contains("open"), place.mock.calls.length]).toEqual([false, 0]);
  });

  it("says it opened, in the canonical log", async () => {
    // ARRANGE
    const capture = captureLogRecords("debug");
    const { detail } = panelWithChild();
    // ACT
    openChildPopup(detail, () => undefined);
    // ASSERT
    await forwardedRecord(capture, "sidebar.popup.child-open");
  });

  it("shuts an open popup", () => {
    // ARRANGE
    const { detail, entry } = panelWithChild();
    entry.classList.add("open");
    // ACT
    closeChildPopup(detail);
    // ASSERT
    expect(entry.classList.contains("open")).toBe(false);
  });
});

describe("the child entry's gesture", () => {
  /** A wired panel with a drawn entry; PLACE counts placements. */
  function wired() {
    const drawn = panelWithChild();
    const place = vi.fn();
    wireChildEntry(drawn.detail, place);
    const label = drawn.entry.querySelector(".detail-more-label") as HTMLElement;
    const isOpen = (): boolean => drawn.entry.classList.contains("open");
    return { ...drawn, place, label, isOpen };
  }

  it("opens as the pointer reaches the entry", () => {
    const { label, isOpen, place } = wired();
    label.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    expect([isOpen(), place.mock.calls.length]).toEqual([true, 1]);
  });

  it("opens on a click of the entry", () => {
    const { label, isOpen } = wired();
    label.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(isOpen()).toBe(true);
  });

  it("opens as the focus reaches the entry", () => {
    const { entry, isOpen } = wired();
    entry.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
    expect(isOpen()).toBe(true);
  });

  it("opens on Enter", () => {
    const { entry, isOpen } = wired();
    entry.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    expect(isOpen()).toBe(true);
  });

  it("opens nothing for the pointer on the panel's other lines", () => {
    const { detail, isOpen } = wired();
    detail.querySelector("dl")?.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    expect(isOpen()).toBe(false);
  });

  it("stays open as the pointer moves from the entry into its popup", () => {
    // ARRANGE
    const { label, sub, isOpen } = wired();
    label.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    // ACT
    label.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: sub }));
    // ASSERT
    expect(isOpen()).toBe(true);
  });

  it("places once for a pointer moving within the entry and its popup", () => {
    // ARRANGE
    const { label, sub, place } = wired();
    label.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    // ACT
    sub.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    // ASSERT
    expect(place.mock.calls.length).toBe(1);
  });

  it("shuts as the pointer leaves the popup for the panel's other lines", () => {
    // ARRANGE
    const { detail, label, sub, isOpen } = wired();
    label.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    // ACT
    sub.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: detail.querySelector("dl") }));
    // ASSERT
    expect(isOpen()).toBe(false);
  });

  it("shuts as the pointer leaves both popups for outside them", () => {
    // ARRANGE
    const { label, sub, isOpen } = wired();
    label.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    // ACT
    sub.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: document.body }));
    // ASSERT
    expect(isOpen()).toBe(false);
  });

  it("shuts as the focus leaves the entry", () => {
    // ARRANGE
    const { entry, isOpen } = wired();
    entry.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
    // ACT
    entry.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: document.body }));
    // ASSERT
    expect(isOpen()).toBe(false);
  });

  it("wires an entry drawn after the wiring", () => {
    // ARRANGE
    const detail = panel();
    wireChildEntry(detail, () => undefined);
    const sub = childPopup(detail, "workspaces");
    sub.textContent = "page not loaded";
    syncChildEntry(detail);
    // ACT
    detail.querySelector(".detail-more-label")?.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    // ASSERT
    expect(childEntry(detail)?.classList.contains("open")).toBe(true);
  });
});

describe("a child popup under its own label", () => {
  it("draws its entry reading the label, hidden until filled", () => {
    const panel = document.createElement("div");

    const sub = childPopup(panel, "workspaces");

    const entry = childEntry(panel)!;
    expect([entry.querySelector(".detail-more-label")?.textContent, entry.hidden, sub.parentElement]).toEqual([
      "workspaces",
      true,
      entry,
    ]);
  });

  it("is asked for again without a second entry", () => {
    const panel = document.createElement("div");

    const first = childPopup(panel, "workspaces");
    const second = childPopup(panel, "workspaces");

    expect([first === second, panel.querySelectorAll(".detail-more").length]).toEqual([true, 1]);
  });

  it("takes new words for its entry", () => {
    const panel = document.createElement("div");
    childPopup(panel, "workspaces");

    labelChildPopup(panel, "workspaces · 3 visible");

    expect(childEntry(panel)!.querySelector(".detail-more-label")?.textContent).toBe("workspaces · 3 visible");
  });

  it("leaves a panel with no entry unlabelled", () => {
    const panel = document.createElement("div");

    labelChildPopup(panel, "workspaces");

    expect(panel.children.length).toBe(0);
  });
});
