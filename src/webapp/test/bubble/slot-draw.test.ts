// @vitest-environment jsdom
/**
 * slot-draw — a slot brought in line with each draw by touching only what
 * changed, held to the one oracle: the DOM a fresh whole draw writes.
 */
import { afterEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { FeedComposerEntrySchema, type FeedResponse } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { ParsedProseSchema, ProseBlockSchema, ProseTreeNodeSchema, type ParsedProse } from "../../../../proto/gen/ts/frontend/v1/prose_pb";
import { SlotDraw, blocksHtml, type DrawnBlock, type SlotDrawMarks } from "../../src/bubble/slot-draw.js";
import { UNREVEALED_ATTRIBUTE, applyTextReveal, type RevealWindow } from "../../src/bubble/text-reveal.js";
import { COMPOSER_ENTRY_CLASS, createComposerEntryHighlight } from "../../src/feed/composer-entry.js";
import { RESPONSE_PROSE_CLASS, drawFeedResponse } from "../../src/feed/cards/response.js";
import { stopTicking } from "../../src/feed/ticking.js";
import { markSlotByLine, markdownSlot, offerShellRuns, paintBody, revealSlot } from "../../src/bubble/body.js";
import { drawBubble } from "../../src/bubble/draw.js";
import { applyMentionTargets, resetMentionTargets } from "../../src/feed/workspace-mentions.js";
import { mentionTargets, openTarget } from "../feed/mention-targets.js";
import { response, rowContext } from "../feed/cards/response-context.js";
import { captureLogRecords, forwardedRecord } from "../log-capture.js";
import { useTreeLayout } from "../tree-layout.js";

/** A tree block of ROWS, each the HTML of one line. */
const treeOf = (...rows: string[]): DrawnBlock => ({ container: "mp-tree", rows: rows.map((html) => ({ html, nodes: 1 })) });
/** A line of a tree holding TEXT. */
const line = (text: string): string => `<div class="mp-line">${text}</div>`;
/** A block of markdown drawn as HTML. */
const plain = (html: string): DrawnBlock => ({ container: null, html });
/** The marks of a slot drawing by line, each changed line marked by MARK. */
const byLine = (mark: (rendered: HTMLElement) => void, basis = "same"): SlotDrawMarks => ({ byLine: mark, whole: [], basis });
/** The marks of a slot drawing whole, marked by WHOLE. */
const whole = (...marks: ((rendered: HTMLElement) => void)[]): SlotDrawMarks => ({ whole: marks, basis: "same" });
/** A slot drawing by line, its marks writing nothing. */
const UNMARKED = byLine(() => undefined);

/** A slot and its draw. */
function staged(): { slot: HTMLElement; draw: SlotDraw } {
  const slot = document.createElement("div");
  return { slot, draw: new SlotDraw(slot) };
}

/** The HTML each mark run was handed, one entry a run. */
function markRecorder(): { mark: (rendered: HTMLElement) => void; runs: string[] } {
  const runs: string[] = [];
  return { runs, mark: (rendered) => runs.push(rendered.textContent ?? "") };
}

describe("blocksHtml", () => {
  it("writes markdown as it is and a tree in its element", () => {
    // Act + Assert
    expect(blocksHtml([plain("<p>a</p>"), treeOf(line("1"), line("2"))])).toBe(
      `<p>a</p><div class="mp-tree">${line("1")}${line("2")}</div>`,
    );
  });
});

describe("SlotDraw.draw", () => {
  it("marks only the line a push grew", () => {
    // Arrange
    const { draw } = staged();
    const { mark, runs } = markRecorder();
    draw.draw([treeOf(line("one"), line("two"))], byLine(mark), undefined);
    runs.length = 0;
    // Act
    draw.draw([treeOf(line("one"), line("two more"))], byLine(mark), undefined);
    // Assert
    expect(runs).toEqual(["two more"]);
  });

  it("leaves out a line standing between two that changed", () => {
    // Arrange
    const { draw } = staged();
    const { mark, runs } = markRecorder();
    draw.draw([treeOf(line("a"), line("b"), line("c"))], byLine(mark), undefined);
    runs.length = 0;
    // Act
    draw.draw([treeOf(line("A"), line("b"), line("C"), line("d"))], byLine(mark), undefined);
    // Assert
    expect(runs).toEqual(["A", "Cd"]);
  });

  it("marks nothing when nothing changed", () => {
    // Arrange
    const { draw } = staged();
    const { mark, runs } = markRecorder();
    const blocks = [plain("<p>a</p>"), treeOf(line("b"))];
    draw.draw(blocks, byLine(mark), undefined);
    runs.length = 0;
    // Act
    draw.draw(blocks, byLine(mark), undefined);
    // Assert
    expect(runs).toEqual([]);
  });

  it.each<{ name: string; from: DrawnBlock[]; to: DrawnBlock[] }>([
    { name: "a line added at the end", from: [treeOf(line("a"))], to: [treeOf(line("a"), line("b"))] },
    { name: "a line added at the start", from: [treeOf(line("a"))], to: [treeOf(line("z"), line("a"))] },
    { name: "a line added in the middle", from: [treeOf(line("a"), line("c"))], to: [treeOf(line("a"), line("b"), line("c"))] },
    { name: "a line taken out", from: [treeOf(line("a"), line("b"), line("c"))], to: [treeOf(line("a"), line("c"))] },
    { name: "every line taken out", from: [treeOf(line("a"))], to: [treeOf()] },
    { name: "a first line in an empty tree", from: [treeOf()], to: [treeOf(line("a"))] },
    { name: "markdown between two trees", from: [treeOf(line("a")), plain("<p>x</p>\n"), treeOf(line("b"))], to: [treeOf(line("a")), plain("<p>x</p>\n<p>y</p>\n"), treeOf(line("b"))] },
    { name: "markdown that drew nothing", from: [plain(""), treeOf(line("a"))], to: [plain("<p>x</p>"), treeOf(line("a"))] },
    { name: "a block more", from: [plain("<p>x</p>")], to: [plain("<p>x</p>"), treeOf(line("a"))] },
    { name: "a tree turned markdown", from: [treeOf(line("a"))], to: [plain("<p>a</p>")] },
    {
      name: "a row of several lines",
      from: [{ container: "mp-tree", rows: [{ html: line("a"), nodes: 1 }, { html: line("z"), nodes: 1 }] }],
      to: [{ container: "mp-tree", rows: [{ html: line("a") + line("b"), nodes: 2 }, { html: line("z"), nodes: 1 }] }],
    },
  ])("writes what a fresh draw writes for $name", ({ from, to }) => {
    // Arrange
    const { slot, draw } = staged();
    draw.draw(from, UNMARKED, undefined);
    // Act
    draw.draw(to, UNMARKED, undefined);
    // Assert
    expect([slot.innerHTML, draw.textLength()]).toEqual([blocksHtml(to), slot.textContent?.length]);
  });

  it("keeps the nodes of the lines after one taken out", () => {
    // Arrange
    const { slot, draw } = staged();
    draw.draw([treeOf(line("a"), line("b"), line("c"))], UNMARKED, undefined);
    const last = slot.firstElementChild?.lastElementChild;
    // Act
    draw.draw([treeOf(line("a"), line("c"))], UNMARKED, undefined);
    // Assert
    expect(slot.firstElementChild?.lastElementChild).toBe(last);
  });

  it.each([
    { name: "class a box put on it", spoil: (el: HTMLElement) => el.classList.add("boxed") },
    { name: "style a box left on it", spoil: (el: HTMLElement) => el.setAttribute("style", "") },
    { name: "sentence a refused click added in it", spoil: (el: HTMLElement) => el.append(document.createElement("span")) },
    { name: "text someone cut short in it", spoil: (el: HTMLElement) => el.firstChild!.replaceWith("") },
    { name: "text someone rewrote in it", spoil: (el: HTMLElement) => ((el.firstChild as Text).data = "z") },
  ])("draws an unchanged line again to undo the $name since", ({ spoil }) => {
    // Arrange
    const { slot, draw } = staged();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, UNMARKED, undefined);
    spoil(slot.querySelector<HTMLElement>(".mp-line")!);
    // Act
    draw.draw(blocks, UNMARKED, undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it.each([
    { name: "a line taken out of the tree", spoil: (slot: HTMLElement) => slot.querySelector(".mp-line")?.remove() },
    { name: "a node added beside the tree", spoil: (slot: HTMLElement) => slot.append("stray") },
    { name: "an attribute on the tree's own element", spoil: (slot: HTMLElement) => slot.firstElementChild?.setAttribute("data-stray", "") },
    { name: "the lines put in another order", spoil: (slot: HTMLElement) => slot.firstElementChild?.append(slot.querySelector(".mp-line")!) },
  ])("draws whole over $name behind its back", ({ spoil }) => {
    // Arrange
    const { slot, draw } = staged();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, UNMARKED, undefined);
    spoil(slot);
    // Act
    draw.draw(blocks, UNMARKED, undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it("draws a line again that was changed long before the draw", async () => {
    // Arrange — the change is delivered to the watch, not still queued at the draw.
    const { slot, draw } = staged();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, UNMARKED, undefined);
    slot.querySelector(".mp-line")!.append("stray");
    await Promise.resolve();
    // Act
    draw.draw(blocks, UNMARKED, undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it("draws a line again that was changed between two frames of a type-out", () => {
    // Arrange
    const { slot, draw } = staged();
    const blocks = [treeOf(line("abc"), line("b"))];
    draw.draw(blocks, UNMARKED, { shown: 2, tailFrom: Number.POSITIVE_INFINITY });
    slot.querySelector(".mp-line")!.firstChild!.replaceWith("ab");
    draw.reveal({ shown: 3, tailFrom: Number.POSITIVE_INFINITY });
    // Act
    draw.draw(blocks, UNMARKED, undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it("takes no draw or reveal of its own for a change of someone else's", async () => {
    // Arrange
    const { draw } = staged();
    const { mark, runs } = markRecorder();
    const blocks = [treeOf(line("abc"), line("def"))];
    draw.draw(blocks, byLine(mark), { shown: 1, tailFrom: Number.POSITIVE_INFINITY });
    draw.reveal({ shown: 5, tailFrom: Number.POSITIVE_INFINITY });
    draw.reveal(undefined);
    await Promise.resolve();
    runs.length = 0;
    // Act
    draw.draw(blocks, byLine(mark), undefined);
    // Assert
    expect(runs).toEqual([]);
  });

  it("draws every line again once the slot was discarded, when nothing watched it", () => {
    // Arrange
    const { slot, draw } = staged();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, UNMARKED, undefined);
    stopTicking(slot);
    slot.querySelector(".mp-line")!.append("stray");
    // Act
    draw.draw(blocks, UNMARKED, undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it.each<{ name: string; end: (slot: HTMLElement, draw: SlotDraw) => void }>([
    { name: "the slot is discarded", end: (slot) => stopTicking(slot) },
    { name: "the slot draws whole", end: (_slot, draw) => draw.draw([treeOf(line("a"))], whole(), undefined) },
  ])("lets go of the slot it watched once $name", ({ end }) => {
    // Arrange
    const disconnect = vi.spyOn(MutationObserver.prototype, "disconnect");
    onTestFinished(() => disconnect.mockRestore());
    const { slot, draw } = staged();
    draw.draw([treeOf(line("a"))], UNMARKED, undefined);
    const before = disconnect.mock.calls.length;
    // Act
    end(slot, draw);
    // Assert
    expect([before, disconnect.mock.calls.length]).toEqual([0, 1]);
  });

  it("watches no slot that draws whole", () => {
    // Arrange
    const observe = vi.spyOn(MutationObserver.prototype, "observe");
    onTestFinished(() => observe.mockRestore());
    const { draw } = staged();
    // Act
    draw.draw([treeOf(line("a"))], whole(), undefined);
    // Assert
    expect(observe).not.toHaveBeenCalled();
  });

  /** A whole-slot mark writing how many lines the slot holds on each. */
  const counting = (rendered: HTMLElement): void => {
    const lines = [...rendered.querySelectorAll(".mp-line")];
    for (const each of lines) each.setAttribute("data-of", String(lines.length));
  };

  it("runs a whole-slot mark over every line, unchanged ones too", () => {
    // Arrange
    const { slot, draw } = staged();
    draw.draw([treeOf(line("a"))], whole(counting), undefined);
    // Act
    draw.draw([treeOf(line("a"), line("b"))], whole(counting), undefined);
    // Assert
    expect([...slot.querySelectorAll(".mp-line")].map((el) => el.getAttribute("data-of"))).toEqual(["2", "2"]);
  });

  it("takes a whole-slot mark off every line once it no longer runs", () => {
    // Arrange
    const { slot, draw } = staged();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, whole(counting), undefined);
    // Act
    draw.draw(blocks, UNMARKED, undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it("draws every line again once the slot stops drawing by line", () => {
    // Arrange
    const { slot, draw } = staged();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, byLine(counting), undefined);
    // Act
    draw.draw(blocks, whole(), undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(blocks));
  });

  it("draws every line again under marks of another basis", () => {
    // Arrange
    const { draw } = staged();
    const { mark, runs } = markRecorder();
    const blocks = [treeOf(line("a"), line("b"))];
    draw.draw(blocks, byLine(mark), undefined);
    runs.length = 0;
    // Act
    draw.draw(blocks, byLine(mark, "another"), undefined);
    // Assert
    expect(runs).toEqual(["ab"]);
  });

  it("draws whole when a line mark adds an element beside a changed line", () => {
    // Arrange
    const { slot, draw } = staged();
    const doubling = (rendered: HTMLElement): void => rendered.querySelector(".mp-line")?.after(document.createElement("hr"));
    draw.draw([treeOf(line("a"), line("b"))], UNMARKED, undefined);
    // Act
    draw.draw([treeOf(line("a"), line("c"))], byLine(doubling), undefined);
    // Assert
    expect(slot.innerHTML).toBe(`<div class="mp-tree">${line("a")}<hr>${line("c")}</div>`);
  });

  it("refuses a row that draws another number of elements than it says, recording it through the canonical logger", async () => {
    // Arrange
    const capture = captureLogRecords();
    const { slot, draw } = staged();
    const lying: DrawnBlock = { container: "mp-tree", rows: [{ html: line("a") + line("b"), nodes: 1 }] };
    // Act
    expect(() => draw.draw([lying], UNMARKED, undefined)).toThrow(/slot draw/);
    // Assert
    const record = await forwardedRecord(capture, "bubble.slot-draw.row-nodes");
    expect([record.level.case, record.context, slot.childNodes.length]).toEqual(["error", expect.objectContaining({ said: 1, drew: 2, rows: 1 }), 0]);
  });
});

describe("SlotDraw's text", () => {
  it("has none before the first draw", () => {
    // Arrange
    const { draw } = staged();
    // Act + Assert
    expect([draw.text(), draw.textLength()]).toEqual([undefined, undefined]);
  });

  it("is whole while a reveal cuts it", () => {
    // Arrange
    const { draw } = staged();
    // Act
    draw.draw([treeOf(line("abc"), line("de"))], UNMARKED, { shown: 1, tailFrom: Number.POSITIVE_INFINITY });
    // Assert
    expect([draw.text(), draw.textLength()]).toEqual(["abcde", 5]);
  });
});

describe("SlotDraw.reveal", () => {
  const BLOCKS: DrawnBlock[] = [
    plain("<p>one</p>\n<hr>\n<p>t<b>w</b>o</p>\n"),
    treeOf(line("three"), '<div class="mp-line mp-blank"></div>', line("fo<i>u</i>r")),
    plain("<p>five</p>\n"),
  ];
  const INFINITE = Number.POSITIVE_INFINITY;

  /** BLOCKS revealed through WINDOW as one walk of the whole text reveals them. */
  function walked(window: RevealWindow): string {
    const oracle = document.createElement("div");
    oracle.innerHTML = blocksHtml(BLOCKS);
    applyTextReveal(oracle, window.shown, window.tailFrom);
    return oracle.innerHTML;
  }

  const LENGTH = 24;
  it.each([
    { name: "a cut moving forward", windows: Array.from({ length: LENGTH + 1 }, (_, shown) => ({ shown, tailFrom: INFINITE })) },
    { name: "a cut moving back", windows: Array.from({ length: LENGTH + 1 }, (_, i) => ({ shown: LENGTH - i, tailFrom: INFINITE })) },
    { name: "a cut closing on a kept tail", windows: Array.from({ length: 11 }, (_, i) => ({ shown: 4 + i, tailFrom: 14 })) },
    { name: "a cut jumping about", windows: [20, 2, 11, 0, 24, 7].map((shown) => ({ shown, tailFrom: INFINITE })) },
  ])("shows what a walk of the whole text shows, at every frame of $name", ({ windows }) => {
    // Arrange
    const { slot, draw } = staged();
    draw.draw(BLOCKS, UNMARKED, undefined);
    // Act
    const frames = windows.map((window) => {
      draw.reveal(window);
      return slot.innerHTML;
    });
    // Assert
    expect(frames).toEqual(windows.map(walked));
  });

  it("restores the whole text when the reveal ends", () => {
    // Arrange
    const { slot, draw } = staged();
    draw.draw(BLOCKS, UNMARKED, { shown: 5, tailFrom: INFINITE });
    // Act
    draw.reveal(undefined);
    // Assert
    expect(slot.innerHTML).toBe(blocksHtml(BLOCKS));
  });

  it("keeps the cut across a push that grows a line past it", () => {
    // Arrange
    const { slot, draw } = staged();
    const window = { shown: 2, tailFrom: INFINITE };
    draw.draw([treeOf(line("abc"), line("d"))], UNMARKED, window);
    // Act
    draw.draw([treeOf(line("abc"), line("de"))], UNMARKED, window);
    // Assert
    expect(slot.innerHTML).toBe(
      `<div class="mp-tree">${line("ab")}<div class="mp-line" ${UNREVEALED_ATTRIBUTE}=""></div></div>`,
    );
  });

  it("touches no line the cut left behind it", () => {
    // Arrange
    const { slot, draw } = staged();
    draw.draw([treeOf(line("abc"), line("def"))], UNMARKED, { shown: 4, tailFrom: INFINITE });
    const settled = slot.querySelector(".mp-line")!.firstChild as Text;
    const read = vi.spyOn(settled, "data", "get");
    // Act
    draw.reveal({ shown: 5, tailFrom: INFINITE });
    // Assert
    expect(read).not.toHaveBeenCalled();
  });

  it("does nothing before the first draw", () => {
    // Arrange
    const { slot, draw } = staged();
    // Act
    draw.reveal({ shown: 1, tailFrom: INFINITE });
    // Assert
    expect(slot.childNodes.length).toBe(0);
  });

  it("reveals a slot whose rows a mark moved by walking all of it", () => {
    // Arrange
    const { slot, draw } = staged();
    const wrapping = (rendered: HTMLElement): void => {
      const box = document.createElement("section");
      box.append(...rendered.childNodes);
      rendered.append(box);
    };
    draw.draw([plain("<p>abc</p>")], whole(wrapping), { shown: 2, tailFrom: INFINITE });
    const cut = slot.innerHTML;
    // Act
    draw.reveal(undefined);
    // Assert
    expect([cut, slot.innerHTML]).toEqual(["<section><p>ab</p></section>", "<section><p>abc</p></section>"]);
  });
});

/** One node of a pushed tree: its label, its text, its parent's place, and its code. */
interface Node {
  readonly label: string;
  readonly text: string;
  readonly parent?: number;
  readonly code?: { readonly language: string; readonly body: string };
}
type Block = string | { readonly header?: string; readonly nodes: readonly Node[] };

/** NODE's place among its tree's nodes, as the daemon serves it. */
function placeOf(node: Node): MessageInitShape<typeof ProseTreeNodeSchema>["place"] {
  return node.parent === undefined
    ? { case: "root", value: {} }
    : { case: "branch", value: { parent: { index: node.parent } } };
}

/** BLOCK as the daemon serves it parsed: a string is markdown, the rest a tree. */
function blockOf(block: Block): MessageInitShape<typeof ProseBlockSchema> {
  if (typeof block === "string") return { block: { case: "plain", value: { markdown: block } } };
  const nodes = block.nodes.map((node, index) => ({
    id: { index },
    label: { text: node.label },
    text: { markdown: node.text },
    place: placeOf(node),
    code: node.code === undefined ? [] : [node.code],
  }));
  return { block: { case: "tree", value: { header: block.header === undefined ? undefined : { text: block.header }, nodes } } };
}

/** BLOCKS as the daemon serves them parsed. */
function prose(...blocks: Block[]): ParsedProse {
  return create(ParsedProseSchema, { source: { markdown: "as served" }, blocks: blocks.map(blockOf) });
}

/**
 * The pushes a tree of NODES under HEADER arrives in: a few characters more of
 * its last node each. FROM leaves out the pushes that end before that node, so
 * a long arrival is split between cases, each of them quick.
 */
function arriving(nodes: readonly Node[], header?: string, from = 0): ParsedProse[] {
  return nodes.flatMap((node, i) => {
    if (i < from) return [];
    const cuts = [];
    for (let end = 1; end < node.text.length; end += 23) cuts.push(end);
    return [...cuts, node.text.length].map((end) => {
      // A block of code comes after its node's text.
      const last = end === node.text.length ? node : { ...node, text: node.text.slice(0, end), code: undefined };
      return prose({ header, nodes: [...nodes.slice(0, i), last] });
    });
  });
}

const LONG = "runs well past one line of the bubble at its cap, so it wraps onto a line of its own and then onto another one after that";
const DEEP: Node[] = Array.from({ length: 6 }, (_, i) => ({
  label: Array.from({ length: i + 1 }, () => "1").join("."),
  text: `level ${i} ${LONG}`,
  parent: i === 0 ? undefined : i - 1,
}));
const CITING: Node[] = [
  { label: "1", text: "cites (1.2) and 2.1 before either is there" },
  { label: "1.1", text: `beside it, ${LONG}`, parent: 0 },
  { label: "1.2", text: "the first one cited (1.1)", parent: 0 },
  { label: "2", text: "another root" },
  { label: "2.1", text: "the other one cited (3)", parent: 3 },
];
const CODED: Node[] = [
  { label: "1", text: "holds code", code: { language: "bash", body: "ls -la\n__name__" } },
  { label: "1.1", text: "after `the code` **bold** words", parent: 0, code: { language: "go", body: "x := 1" } },
  { label: "1.2", text: `and ${LONG}`, parent: 0 },
];
const WIDE: Node[] = [
  { label: "1", text: "\u{1f333} \u6f22\u5b57\u306e\u6728 \u270f\ufe0f " + "\u6f22".repeat(120) },
  { label: "1.1", text: `https://example.com/${"path/".repeat(40)} e\u0301 a\u00adb`, parent: 0 },
];
const MENTIONING: Node[] = [
  { label: "1", text: "`first` is a workspace" },
  { label: "1.1", text: `so is second, and first again, which ${LONG}`, parent: 0 },
];

describe("a response that grows push by push", () => {
  useTreeLayout();
  const highlight = createComposerEntryHighlight(document);
  afterEach(() => {
    highlight.apply(create(FeedComposerEntrySchema, { at: { case: "none", value: {} } }));
    resetMentionTargets();
    document.body.replaceChildren();
  });

  const pushed = (served: ParsedProse): FeedResponse => response({ result: { case: "update", value: { prose: { prose: served } } } });

  /** SERVED drawn over PREVIOUS (or first), in a column of the page of its own. */
  function drawn(served: ParsedProse, previous?: HTMLElement): HTMLElement {
    const bubble = drawFeedResponse(pushed(served), rowContext(previous));
    if (bubble !== previous) {
      const column = document.createElement("div");
      column.append(bubble);
      document.body.append(column);
    }
    return bubble;
  }

  const slotOf = (bubble: HTMLElement): HTMLElement => bubble.querySelector<HTMLElement>(`.${RESPONSE_PROSE_CLASS}`)!;

  /** SERVED's prose as a page that never drew it before draws it. */
  function fresh(served: ParsedProse): HTMLElement {
    const bubble = drawn(served);
    const slot = slotOf(bubble);
    bubble.parentElement?.remove();
    return slot;
  }

  /** The pushes at which the growing response's prose is not what a fresh page draws. */
  function strayed(pushes: readonly ParsedProse[]): { push: number; grown: string; want: string }[] {
    let bubble: HTMLElement | undefined;
    return pushes.flatMap((served, push) => {
      bubble = drawn(served, bubble);
      const [grown, want] = [slotOf(bubble), fresh(served)];
      return grown.isEqualNode(want) ? [] : [{ push, grown: grown.innerHTML, want: want.innerHTML }];
    });
  }

  const revised = [...CITING.slice(0, 1), { ...CITING[1], text: "rewritten in the middle (1.2)" }, ...CITING.slice(2)];
  it.each<{ name: string; pushes: ParsedProse[] }>([
    { name: "nesting deep, its first levels", pushes: arriving(DEEP.slice(0, 3)) },
    { name: "nesting deep, its middle levels", pushes: arriving(DEEP.slice(0, 5), undefined, 3) },
    { name: "nesting deep, its last level", pushes: arriving(DEEP, undefined, 5) },
    { name: "citing labels that come later", pushes: arriving(CITING) },
    { name: "holding code blocks", pushes: arriving(CODED) },
    { name: "holding wide characters", pushes: arriving(WIDE.slice(0, 1)) },
    { name: "holding a word wider than a line", pushes: arriving(WIDE, undefined, 1) },
    { name: "under a header", pushes: arriving(CITING, "Response (no changes made)") },
    { name: "revised in the middle", pushes: [...arriving(CITING), prose({ nodes: revised }), prose({ nodes: revised.slice(0, 3) })] },
    { name: "losing a branch from its middle", pushes: [prose({ nodes: CODED }), prose({ nodes: [CODED[0], CODED[2]] })] },
    { name: "that stops being a tree", pushes: [...arriving(CITING.slice(0, 2)), prose("no **tree** at all"), prose("no **tree** at all\n\nand more")] },
    {
      name: "with markdown around its tree",
      pushes: ["wor", "words", "words\n\nmore first"].flatMap((lead) => [
        prose(lead),
        prose(lead, { nodes: CITING.slice(0, 2) }),
        prose(lead, { nodes: CITING }, "after\n\n- a\n- b"),
      ]),
    },
    { name: "of markdown alone", pushes: ["a", "a b", "a b\n\n```sh\nls", "a b\n\n```sh\nls\n```\n\n- first"].map((text) => prose(text)) },
  ])("draws what a fresh page draws after every push of one $name", ({ pushes }) => {
    // Act
    const wrong = strayed(pushes);
    // Assert
    expect(wrong).toEqual([]);
  });

  it("links the workspaces it names as a fresh page links them after every push", () => {
    // Arrange
    applyMentionTargets(mentionTargets(openTarget("first"), openTarget("second")), () => []);
    // Act
    const wrong = strayed([...arriving(MENTIONING), prose("first `second`"), prose("first `second` first")]);
    // Assert
    expect(wrong).toEqual([]);
  });

  it("links a workspace served since in a line the push left alone", () => {
    // Arrange
    const pushes = arriving(MENTIONING);
    const bubble = drawn(pushes[pushes.length - 2]);
    applyMentionTargets(mentionTargets(openTarget("first")), () => []);
    const last = pushes[pushes.length - 1];
    // Act
    drawn(last, bubble);
    // Assert
    expect(slotOf(bubble).isEqualNode(fresh(last))).toBe(true);
  });

  it.each([
    { name: "a tree", pushes: arriving(CITING) },
    { name: "code blocks", pushes: arriving(CODED) },
  ])("shows of $name what a cut of a fresh page's draw shows, after every push that lands mid type-out", ({ pushes }) => {
    // Arrange
    const slotFor = (served: ParsedProse): HTMLElement => {
      const slot = markdownSlot("prose", served);
      markSlotByLine(slot);
      offerShellRuns(slot);
      return slot;
    };
    const { bubble, body } = drawBubble({ role: "response", variant: "response", content: [slotFor(pushes[0])], capLines: "feed" });
    const column = document.createElement("div");
    column.append(bubble);
    document.body.append(column);
    const slot = bubble.querySelector<HTMLElement>(".prose")!;
    let shown = 0;
    revealSlot(body, slot, shown);
    const wrong = pushes.flatMap((served, push) => {
      // Act — the push lands on the cut the last frame left, and the next frame moves it.
      paintBody(body, [slotFor(served)]);
      const landed = slot.innerHTML;
      const cutBefore = shown;
      shown += 11;
      revealSlot(body, slot, shown);
      const moved = slot.innerHTML;
      const cut = (at: number): string => {
        const whole = fresh(served);
        applyTextReveal(whole, at);
        return whole.innerHTML;
      };
      return landed === cut(cutBefore) && moved === cut(shown) ? [] : [push];
    });
    // Assert
    expect(wrong).toEqual([]);
  });

  /** Stand the composer's box over LABEL in the row every draw here is of. */
  const box = (label: string): void =>
    highlight.apply(create(FeedComposerEntrySchema, { at: { case: "node", value: { row: { value: "row-1" }, label } } }));

  /** A subtree whose head is drawn long before its widest branch. */
  const BOXED: Node[] = [
    { label: "1", text: "outside" },
    { label: "1.1", text: "boxed", parent: 0 },
    { label: "1.1.1", text: "short, then growing wide", parent: 1 },
    { label: "1.1.2", text: "wider than every line above it, but on one line", parent: 1 },
    { label: "1.2", text: "outside again", parent: 0 },
  ];

  it("restates the box over a subtree on every line of it as the subtree grows", () => {
    // Arrange
    box("1.1");
    // Act
    const wrong = strayed(arriving(BOXED));
    // Assert
    expect(wrong).toEqual([]);
  });

  it("moves the boxed subtree's right edge on a line the push left alone", () => {
    // Arrange
    box("1.1");
    const edge = (bubble: HTMLElement): string =>
      slotOf(bubble).querySelector<HTMLElement>(`.${COMPOSER_ENTRY_CLASS}`)!.style.getPropertyValue("--composer-right");
    const bubble = drawn(prose({ nodes: BOXED.slice(0, 3) }));
    const before = Number.parseFloat(edge(bubble));
    // Act
    drawn(prose({ nodes: BOXED }), bubble);
    // Assert
    expect(Number.parseFloat(edge(bubble))).toBeGreaterThan(before);
  });

  it("draws what a fresh page draws once a box that stood is taken down between pushes", () => {
    // Arrange
    const pushes = arriving(BOXED);
    const last = pushes[pushes.length - 1];
    const bubble = drawn(pushes[pushes.length - 2]);
    box("1.1");
    highlight.apply(create(FeedComposerEntrySchema, { at: { case: "none", value: {} } }));
    // Act
    drawn(last, bubble);
    // Assert
    expect(slotOf(bubble).isEqualNode(fresh(last))).toBe(true);
  });

  it("keeps the node of every line above the one a push grew", () => {
    // Arrange
    const pushes = arriving(CITING.slice(0, 3));
    const bubble = drawn(pushes[pushes.length - 2]);
    const lines = (): Element[] => [...slotOf(bubble).querySelectorAll(".mp-line")];
    const before = lines();
    // Act
    drawn(pushes[pushes.length - 1], bubble);
    // Assert
    expect(lines().slice(0, before.length - 1)).toEqual(before.slice(0, -1));
  });
});
