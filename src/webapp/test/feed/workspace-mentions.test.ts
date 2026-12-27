// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { awaitDom, recorded } from "../events.js";
import { create } from "@bufbuild/protobuf";
import {
  SelectInEditorResponseSchema,
  type SelectInEditorRequest,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_select_in_editor_pb";
import {
  OpenWorkspaceResponseSchema,
  type OpenWorkspaceRequest,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_open_workspace_pb";
import {
  WatchWorkspaceMentionsResponseSchema,
  type WatchWorkspaceMentionsRequest,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_workspace_mentions_pb";
import {
  WorkspaceMentionTargetsSchema,
  type WorkspaceMentionTargets,
} from "../../../../proto/gen/ts/frontend/v1/workspace_mention_pb";
import {
  MENTION_TEXT_CLASS,
  UNSHOWN_TARGETS_HOLD_MS,
  WORKSPACE_MENTION_ATTRIBUTE,
  WORKSPACE_MENTION_CLASS,
  applyMentionTargets,
  installWorkspaceMentionClicks,
  linkWorkspaceMentionsInText,
  mentionScopesIn,
  mentionSlot,
  readMentionTargets,
  resetMentionTargets,
  takeOpeningMentionTargets,
  watchWorkspaceMentions,
} from "../../src/feed/workspace-mentions.js";
import { MalformedView } from "../../src/rpc/malformed.js";
import { createBubbleBody, markdownSlot, measureSlotPiecesMarked, paintBody, revealSlot } from "../../src/bubble/body.js";
import { drawBubble } from "../../src/bubble/draw.js";
import { createPresence } from "../../src/presence.js";
import { installTreeLayout, useTreeLayout } from "../tree-layout.js";
import { plainProse, servedProse } from "../prose.js";
import { scriptedAppContext } from "../rpc/app-context.js";
import { captureLogRecords, forwardedRecord, forwardedRecords } from "../log-capture.js";
import { RecordingSink, WORKSPACE } from "./harness.js";
import { finishedTarget, mentionTargets, openTarget } from "./mention-targets.js";

afterEach(() => {
  resetMentionTargets();
  document.body.replaceChildren();
});

/** Open targets naming each of NAMES, its workspace id `ws-<name>`. */
function targets(...names: string[]): WorkspaceMentionTargets {
  return mentionTargets(...names.map((name) => openTarget(name)));
}

/** A response's prose, a mention scope, holding the rendered HTML BODY. */
function responseProse(body: string): HTMLElement {
  const root = document.createElement("div");
  root.className = `response-prose ${MENTION_TEXT_CLASS}`;
  root.innerHTML = body;
  document.body.append(root);
  return root;
}

/** A response's prose holding one tree whose one line's text is BODY (HTML), under a rail and a label. */
function tree(body: string): HTMLElement {
  return responseProse(
    `<div class="mp-tree"><div class="mp-line"><span class="mp-connectors">├── </span><span class="mp-label">1</span> ${body}</div></div>`,
  );
}

/** Every mention drawn in ROOT, as "text=id". */
function mentions(root: ParentNode): string[] {
  return [...root.querySelectorAll(`.${WORKSPACE_MENTION_CLASS}`)].map(
    (el) => `${el.textContent ?? ""}=${el.getAttribute(WORKSPACE_MENTION_ATTRIBUTE) ?? ""}`,
  );
}

describe("linkWorkspaceMentions", () => {
  const cases: Array<{ name: string; served: string[]; body: string; want: string[] }> = [
    { name: "links a code span that is wholly a name", served: ["alpha"], body: "see <code>alpha</code>", want: ["alpha=ws-alpha"] },
    { name: "links a name in plain text", served: ["alpha"], body: "see alpha now", want: ["alpha=ws-alpha"] },
    { name: "links a name ending a sentence", served: ["alpha"], body: "see alpha.", want: ["alpha=ws-alpha"] },
    { name: "never links a name inside a longer name", served: ["alpha"], body: "see alpha-beta and xalpha", want: [] },
    { name: "the longer of two overlapping names wins", served: ["alpha", "alpha-beta"], body: "see alpha-beta", want: ["alpha-beta=ws-alpha-beta"] },
    { name: "never links a code span that is more than a name", served: ["alpha"], body: "<code>alpha --flag</code>", want: [] },
    { name: "never links inside a link", served: ["alpha"], body: '<a href="https://x.test">alpha</a>', want: [] },
    { name: "links every mention on the line", served: ["alpha", "beta"], body: "alpha then <code>beta</code> then alpha", want: ["alpha=ws-alpha", "beta=ws-beta", "alpha=ws-alpha"] },
    { name: "links nothing a target does not name", served: ["alpha"], body: "<code>gamma</code> gamma", want: [] },
    { name: "links nothing with no targets", served: [], body: "<code>alpha</code> alpha", want: [] },
  ];
  for (const tc of cases) {
    it(tc.name, () => {
      // ARRANGE
      applyMentionTargets(targets(...tc.served), () => []);
      const root = tree(tc.body);
      // ACT
      linkWorkspaceMentionsInText(root);
      // ASSERT
      expect(mentions(root)).toEqual(tc.want);
    });
  }

  it("never searches a tree's rails or labels", () => {
    // ARRANGE
    applyMentionTargets(targets("1"), () => []);
    const root = tree("text");
    // ACT
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(mentions(root)).toEqual([]);
  });

  it("leaves the line's text unchanged when it links", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("see alpha and <code>alpha</code>.");
    const before = root.textContent;
    // ACT
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(root.textContent).toBe(before);
  });

  it("is idempotent: linking twice draws each mention once", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("see alpha and <code>alpha</code>");
    // ACT
    linkWorkspaceMentionsInText(root);
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(mentions(root)).toEqual(["alpha=ws-alpha", "alpha=ws-alpha"]);
    expect(root.querySelectorAll(`.${WORKSPACE_MENTION_CLASS} .${WORKSPACE_MENTION_CLASS}`)).toHaveLength(0);
  });
});

describe("linkWorkspaceMentionsInText in a response's prose outside any tree", () => {
  const cases: Array<{ name: string; body: string; want: string[] }> = [
    { name: "links a code span in a paragraph", body: "<p>see <code>alpha</code> now</p>", want: ["alpha=ws-alpha"] },
    { name: "links a name in plain text in a paragraph", body: "<p>see alpha now</p>", want: ["alpha=ws-alpha"] },
    { name: "links a name in bold text", body: "<p><strong>alpha</strong> is done</p>", want: ["alpha=ws-alpha"] },
    { name: "links a name in a table cell", body: "<table><tbody><tr><td><code>alpha</code> (#12)</td></tr></tbody></table>", want: ["alpha=ws-alpha"] },
    { name: "links a name in a list item", body: "<ul><li>alpha opened a pull request</li></ul>", want: ["alpha=ws-alpha"] },
    { name: "never links inside a fenced code block", body: "<pre><code>alpha</code></pre>", want: [] },
    { name: "never links inside a link", body: '<p><a href="https://x.test"><code>alpha</code></a></p>', want: [] },
  ];
  for (const tc of cases) {
    it(tc.name, () => {
      // ARRANGE
      applyMentionTargets(targets("alpha"), () => []);
      const root = responseProse(tc.body);
      // ACT
      linkWorkspaceMentionsInText(root);
      // ASSERT
      expect(mentions(root)).toEqual(tc.want);
    });
  }

  it("strips the code markers from a linked code span", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = responseProse("<p>see <code>alpha</code></p>");
    // ACT
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(root.querySelectorAll(`.${WORKSPACE_MENTION_CLASS} code, code`)).toHaveLength(0);
    expect(root.textContent).toBe("see alpha");
  });

  it("is re-linked by a push like any other mention scope", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = responseProse("<p>alpha and beta</p>");
    linkWorkspaceMentionsInText(root);
    // ACT
    applyMentionTargets(targets("beta"), () => [root]);
    // ASSERT
    expect(mentions(root)).toEqual(["beta=ws-beta"]);
  });
});

/** A prompt's text slot whose one paragraph is BODY (HTML). */
function promptText(body: string): HTMLElement {
  const slot = document.createElement("div");
  slot.className = `prompt-block-text ${MENTION_TEXT_CLASS}`;
  slot.innerHTML = `<p>${body}</p>`;
  document.body.append(slot);
  return slot;
}

describe("a whole-text slot (a prompt's text)", () => {
  it("links a name in plain text with no tree around it", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const slot = promptText("see alpha now");
    // ACT
    linkWorkspaceMentionsInText(slot);
    // ASSERT
    expect(mentions(slot)).toEqual(["alpha=ws-alpha"]);
  });

  it("links a code span that is wholly a name", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const slot = promptText("see <code>alpha</code>");
    // ACT
    linkWorkspaceMentionsInText(slot);
    // ASSERT
    expect(mentions(slot)).toEqual(["alpha=ws-alpha"]);
  });

  it("strips the code markers from a linked code span", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("see <code>alpha</code>");
    // ACT
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(mentions(root)).toEqual(["alpha=ws-alpha"]);
    expect(root.querySelectorAll(`.${WORKSPACE_MENTION_CLASS} code`)).toHaveLength(0);
  });

  it("never links a name inside a longer name", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const slot = promptText("see alpha-beta");
    // ACT
    linkWorkspaceMentionsInText(slot);
    // ASSERT
    expect(mentions(slot)).toEqual([]);
  });

  it("is re-linked by a push when the slot is itself the live root", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const slot = promptText("alpha and beta");
    linkWorkspaceMentionsInText(slot);
    // ACT
    applyMentionTargets(targets("beta"), () => [slot]);
    // ASSERT
    expect(mentions(slot)).toEqual(["beta=ws-beta"]);
    expect(slot.textContent).toBe("alpha and beta");
  });
});

describe("mentionSlot", () => {
  /** Paint SLOT alone into a fresh body, answering the live slot. */
  function paintAlone(slot: HTMLElement): HTMLElement {
    const body = createBubbleBody();
    document.body.append(body);
    return paintBody(body, [slot])[0] as HTMLElement;
  }

  it("is a mention scope of the kind's class", () => {
    // ACT
    const slot = mentionSlot("kind-prose", servedProse("hi"));
    // ASSERT
    expect(slot.className).toBe(`kind-prose ${MENTION_TEXT_CLASS}`);
  });

  it("links the mentions of every paint", () => {
    // ARRANGE
    applyMentionTargets(targets("beta"), () => []);
    // ACT
    const live = paintAlone(mentionSlot("kind-prose", plainProse("See `beta` here")));
    // ASSERT
    expect(mentions(live)).toEqual(["beta=ws-beta"]);
  });

  it("runs the kind's mark before it links the mentions", () => {
    // ARRANGE
    applyMentionTargets(targets("beta"), () => []);
    const seen: string[][] = [];
    // ACT
    paintAlone(mentionSlot("kind-prose", plainProse("See `beta` here"), (rendered) => seen.push(mentions(rendered))));
    // ASSERT
    expect(seen).toEqual([[]]);
  });

  it("fits a tree's lines to the mentions drawn in them", () => {
    // ARRANGE
    const layout = installTreeLayout();
    applyMentionTargets(targets("beta"), () => []);
    const measuredLinked: boolean[] = [];
    const probeSpy = vi.spyOn(Element.prototype, "getBoundingClientRect");
    // ACT
    const { bubble } = drawBubble({ role: "response", variant: "response", content: [mentionSlot("kind-prose", servedProse("1 🌳 Root\n└── 1.1 See `beta` here"))], capLines: "feed" });
    const column = document.createElement("div");
    column.append(bubble);
    document.body.append(column);
    for (const call of probeSpy.mock.contexts) {
      const el = call as Element;
      if (el.closest(".mp-measure") !== null && (el.textContent ?? "").includes("beta")) measuredLinked.push(el.querySelector(`.${WORKSPACE_MENTION_CLASS}`) !== null);
    }
    probeSpy.mockRestore();
    layout.uninstall();
    // ASSERT
    expect([measuredLinked.length > 0, measuredLinked.every(Boolean)]).toEqual([true, true]);
  });
});

describe("applyMentionTargets", () => {
  it("re-links the live trees: a target gained links, a target lost unlinks", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("alpha and <code>beta</code>");
    linkWorkspaceMentionsInText(root);
    // ACT
    applyMentionTargets(targets("beta"), () => [root]);
    // ASSERT
    expect(mentions(root)).toEqual(["beta=ws-beta"]);
    expect(root.textContent).toContain("alpha and beta");
  });

  it("repaints a markdown slot holding a tree, its pieces measured with the new targets", () => {
    // ARRANGE — a drawn response slot whose tree holds `beta` as code.
    const layout = installTreeLayout();
    const measuredLinked: boolean[] = [];
    const slot = markdownSlot(`response-prose ${MENTION_TEXT_CLASS}`, servedProse("1 🌳 Root\n└── 1.1 See `beta` here"), linkWorkspaceMentionsInText);
    measureSlotPiecesMarked(slot, (probe) => {
      linkWorkspaceMentionsInText(probe);
      measuredLinked.push(probe.querySelector(`.${WORKSPACE_MENTION_CLASS}`) !== null);
    });
    const { bubble } = drawBubble({ role: "response", variant: "response", content: [slot], capLines: "feed" });
    const column = document.createElement("div");
    column.append(bubble);
    document.body.append(column);
    const live = bubble.querySelector<HTMLElement>(`.${MENTION_TEXT_CLASS}`);
    measuredLinked.length = 0;
    // ACT
    applyMentionTargets(targets("beta"), () => (live === null ? [] : [live]));
    layout.uninstall();
    // ASSERT — the repaint measured the mention and drew it.
    expect([measuredLinked.includes(true), live === null ? [] : mentions(live)]).toEqual([true, ["beta=ws-beta"]]);
  });

  it("records the change with the names it changed, the scopes it drew again and their mentions", async () => {
    // ARRANGE
    const capture = captureLogRecords("debug");
    const root = tree("alpha and alpha");
    const other = tree("nothing named");
    // ACT
    applyMentionTargets(targets("alpha", "beta"), () => [root, other]);
    // ASSERT
    const record = await forwardedRecord(capture, "feed.workspace-mentions.applied");
    expect(record.context).toMatchObject({ targets: 2, changed: 2, scopes: 2, redrawn: 1, linked: 2 });
  });
});

describe("the targets a feed's first open carries", () => {
  it("are linked by every scope painted after they are taken", () => {
    // ARRANGE
    takeOpeningMentionTargets(targets("alpha"), () => []);
    const root = tree("see alpha");
    // ACT
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(mentions(root)).toEqual(["alpha=ws-alpha"]);
  });

  it("leave the stream's same targets nothing to draw again", async () => {
    // ARRANGE
    const capture = captureLogRecords("debug");
    takeOpeningMentionTargets(targets("alpha"), () => []);
    const root = tree("see alpha");
    linkWorkspaceMentionsInText(root);
    // ACT
    applyMentionTargets(targets("alpha"), () => [root]);
    // ASSERT
    const applied = (await forwardedRecords(capture)).filter((r) => r.operation === "feed.workspace-mentions.applied");
    expect(applied.map((r) => r.context)).toMatchObject([{ changed: 1 }, { changed: 0, redrawn: 0 }]);
  });

  it.each([
    { name: "a newer set the stream brought first", stream: ["beta"], want: ["beta=ws-beta"] },
    { name: "an empty one it brought first", stream: [], want: [] },
  ])("never replace $name", ({ stream, want }) => {
    // ARRANGE
    applyMentionTargets(targets(...stream), () => []);
    const root = tree("alpha or beta");
    // ACT
    takeOpeningMentionTargets(targets("alpha"), () => []);
    // ASSERT
    linkWorkspaceMentionsInText(root);
    expect(mentions(root)).toEqual(want);
  });
});

/** Draw SERVED's prose as a response bubble's mention slot in the page, answering the slot and its body. */
function drawnSlot(text: string): { slot: HTMLElement; body: ReturnType<typeof createBubbleBody> } {
  const { bubble, body, content } = drawBubble({ role: "response", variant: "response", content: [mentionSlot("response-prose", servedProse(text))], capLines: "feed" });
  const column = document.createElement("div");
  column.append(bubble);
  document.body.append(column);
  return { slot: content[0] as HTMLElement, body };
}

describe("a push of targets", () => {
  const staged = useTreeLayout();

  /** The scopes the pushes ACT makes drew again, summed. */
  async function redrawnBy(act: () => void): Promise<number> {
    const capture = captureLogRecords("debug");
    act();
    const applied = (await forwardedRecords(capture)).filter((r) => r.operation === "feed.workspace-mentions.applied");
    return applied.reduce((sum, r) => sum + Number((r.context as { redrawn: number }).redrawn), 0);
  }

  /** Every text the equality below draws: prose, and trees of code and plain names. */
  const TEXTS = [
    "see alpha, `alpha` and alpha-beta",
    "`alpha`-beta and `alpha`s",
    "see alpha/beta and `alpha/beta` now",
    "run `zettel prompt alpha` at [alpha](https://x.test)",
    "**alpha**beta and Zettel Optimization",
    "```\nalpha\n```\n\n| a | b |\n|---|---|\n| alpha | `beta` |",
    "1 🌳 Root\n└── 1.1 See `beta` here",
    "1 🎯 Root\n└── 1.1 `alpha beta gamma`",
    "1 🎯 Root\n└── 1.1 run `alpha beta gamma delta` now",
    "1 🎯 Root\n└── 1.1 see `~/a/very/long/directory/path/to/b.ts:12` now",
  ];
  const LONG = "~/a/very/long/directory/path/to/b.ts:12";
  const pushes: Array<{ name: string; before: string[]; after: string[] }> = [
    { name: "the first targets", before: [], after: ["alpha", "alpha-beta", "beta", "Zettel Optimization", LONG] },
    { name: "no targets any more", before: ["alpha", "alpha-beta", "beta", LONG], after: [] },
    { name: "an added name", before: ["beta"], after: ["beta", "alpha"] },
    { name: "a removed name", before: ["beta", "alpha"], after: ["beta"] },
    { name: "a renamed workspace", before: ["alpha"], after: ["beta"] },
    { name: "an added longer name that takes a shorter one's link", before: ["alpha"], after: ["alpha", "alpha/beta", "alpha beta gamma"] },
    { name: "a removed longer name that gives a shorter one its link", before: ["alpha", "alpha/beta", "alpha beta gamma"], after: ["alpha"] },
    { name: "an added shorter name under a longer one", before: ["alpha/beta", "alpha-beta"], after: ["alpha/beta", "alpha-beta", "alpha"] },
    { name: "a removed shorter name under a longer one", before: ["alpha/beta", "alpha-beta", "alpha"], after: ["alpha/beta", "alpha-beta"] },
    { name: "a name of several words", before: ["alpha"], after: ["alpha", "Zettel Optimization", "alpha beta", "gamma delta"] },
    { name: "a name too wide for a line", before: [], after: [LONG] },
    { name: "a word of a code span the wrap may break", before: [], after: ["gamma"] },
    { name: "a name nothing holds", before: ["alpha"], after: ["alpha", "omega"] },
  ];
  // Wide, so nothing wraps, and so narrow that words break between characters.
  for (const containingPx of [1000, 220]) {
    for (const push of pushes) {
      it(`draws what a fresh draw of every text does, at ${containingPx}px: ${push.name}`, () => {
        // ARRANGE: a linked piece measures wider than the code it stands for, as it does on a page.
        staged.layout.containingPx = containingPx;
        // eslint-disable-next-line @typescript-eslint/unbound-method -- called bound below
        const measured = Element.prototype.getBoundingClientRect;
        const wider = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
          const rect = measured.call(this);
          const linked = this.getElementsByClassName(WORKSPACE_MENTION_CLASS).length;
          return new DOMRect(rect.x, rect.y, rect.width + 24 * linked, rect.height);
        });
        applyMentionTargets(targets(...push.before), () => []);
        const drawn = TEXTS.map((text) => drawnSlot(text).slot);
        // ACT
        applyMentionTargets(targets(...push.after), () => mentionScopesIn(document.body));
        // ASSERT
        const fresh = TEXTS.map((text) => drawnSlot(text).slot.innerHTML);
        wider.mockRestore();
        expect(drawn.map((slot) => slot.innerHTML)).toEqual(fresh);
      });
    }
  }

  it("draws again a scope whose name now names another workspace", () => {
    // ARRANGE
    applyMentionTargets(targets("beta"), () => []);
    const { slot } = drawnSlot("See `beta` here");
    // ACT
    applyMentionTargets(mentionTargets(openTarget("beta", "ws-other")), () => [slot]);
    // ASSERT
    expect(mentions(slot)).toEqual(["beta=ws-other"]);
  });

  it("asks for no scope when only a standing changed", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const live = vi.fn(() => []);
    // ACT
    applyMentionTargets(mentionTargets(finishedTarget("alpha")), live);
    // ASSERT
    expect(live).not.toHaveBeenCalled();
  });

  it("draws again only the scopes that hold a changed name", async () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    for (const text of ["see alpha", "see alpha and beta", "see beta-two", "```\nbeta\n```", "1 🌳 Root\n└── 1.1 See `beta` here"]) drawnSlot(text);
    // ACT
    const redrawn = await redrawnBy(() => applyMentionTargets(targets("alpha", "beta"), () => mentionScopesIn(document.body)));
    // ASSERT
    expect(redrawn).toBe(2);
  });

  it("reads no layout for a tree it leaves alone", () => {
    // ARRANGE
    drawnSlot("1 🌳 Root\n└── 1.1 See `beta` here");
    const reads = [vi.spyOn(Element.prototype, "getBoundingClientRect"), vi.spyOn(Element.prototype, "getClientRects")];
    // ACT
    applyMentionTargets(targets("alpha", "1.1", "Root-two"), () => mentionScopesIn(document.body));
    const counts = reads.map((read) => read.mock.calls.length);
    for (const read of reads) read.mockRestore();
    // ASSERT
    expect(counts).toEqual([0, 0]);
  });

  /** Every piece holding `beta` measures no width while this stands, so a tree holding it cannot be drawn. */
  function betaUnmeasurable(): { mockRestore: () => void } {
    // eslint-disable-next-line @typescript-eslint/unbound-method -- called bound below
    const measured = Element.prototype.getBoundingClientRect;
    return vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      return (this.textContent ?? "").includes("beta") ? new DOMRect() : measured.call(this);
    });
  }

  it("draws every other scope when one cannot be drawn, and that one with the next targets, the same ones", () => {
    // ARRANGE
    applyMentionTargets(targets("beta"), () => []);
    const live = ["1 🌳 Root\n└── 1.1 See `beta` here", "see beta"].map((text) => drawnSlot(text).slot);
    const broken = betaUnmeasurable();
    // ACT
    expect(() => applyMentionTargets(targets(), () => live)).toThrow("measured no width");
    broken.mockRestore();
    const after = live.map(mentions);
    applyMentionTargets(targets(), () => live);
    // ASSERT
    expect([after, live.map(mentions)]).toEqual([[["beta=ws-beta"], []], [[], []]]);
  });

  it("owes nothing once every scope is drawn", () => {
    // ARRANGE
    applyMentionTargets(targets("beta"), () => [drawnSlot("see beta").slot]);
    const live = vi.fn(() => []);
    // ACT
    applyMentionTargets(targets("beta"), live);
    // ASSERT
    expect(live).not.toHaveBeenCalled();
  });

  it("names every scope that could not be drawn in the one error it throws", () => {
    // ARRANGE
    const live = [1, 2].map(() => drawnSlot("1 🌳 Root\n└── 1.1 See `beta` here").slot);
    const broken = betaUnmeasurable();
    // ACT + ASSERT
    expect(() => applyMentionTargets(targets("beta"), () => live)).toThrow(/^2 mention scopes could not be drawn: .*measured no width.*; .*measured no width/);
    broken.mockRestore();
  });

  it("links a tree drawn after a push that found its bubble hidden", () => {
    // ARRANGE
    const { slot, body } = drawnSlot("1 🌳 Root\n└── 1.1 See `beta` here");
    const column = body.closest(".bubble")?.parentElement as HTMLElement;
    column.hidden = true;
    applyMentionTargets(targets("beta"), () => [slot]);
    // ACT
    column.hidden = false;
    document.body.append(column);
    // ASSERT
    expect(mentions(slot)).toEqual(["beta=ws-beta"]);
  });

  /** Draw a refused click's answer inside the first mention of SCOPE. */
  function refuseClick(scope: Element): void {
    const refusal = document.createElement("div");
    refusal.className = "refusal workspace-mention-refusal";
    refusal.textContent = "that workspace could not be selected";
    scope.querySelector(`.${WORKSPACE_MENTION_CLASS}`)?.append(refusal);
  }

  it("finds a changed name a refusal drawn at a mention stands in the middle of", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const { slot } = drawnSlot("see alpha/beta");
    refuseClick(slot);
    // ACT
    applyMentionTargets(targets("alpha", "alpha/beta"), () => [slot]);
    // ASSERT
    expect([mentions(slot), slot.textContent?.trim()]).toEqual([["alpha/beta=ws-alpha/beta"], "see alpha/beta"]);
  });

  it("leaves no refusal behind in a scope no slot draws", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const scope = promptText("see alpha");
    linkWorkspaceMentionsInText(scope);
    refuseClick(scope);
    // ACT
    applyMentionTargets(targets(), () => [scope]);
    // ASSERT
    expect(scope.textContent).toBe("see alpha");
  });

  it("links a name the type-out has not reached yet, and keeps it hidden", () => {
    // ARRANGE
    const { slot, body } = drawnSlot("one two alpha");
    revealSlot(body, slot, 3);
    // ACT
    applyMentionTargets(targets("alpha"), () => [slot]);
    const shown = slot.textContent;
    revealSlot(body, slot, undefined);
    // ASSERT
    expect([shown, mentions(slot)]).toEqual(["one", ["alpha=ws-alpha"]]);
  });
});

describe("mentionScopesIn", () => {
  it("answers every mention scope under an element, in order", () => {
    // ARRANGE
    const scopes = [responseProse("a"), promptText("b")];
    // ACT + ASSERT
    expect(mentionScopesIn(document.body)).toEqual(scopes);
  });
});

describe("readMentionTargets", () => {
  const malformed: Array<{ name: string; served: WorkspaceMentionTargets }> = [
    { name: "a target with no name", served: create(WorkspaceMentionTargetsSchema, { targets: [{ workspace: { id: "a" } }] }) },
    { name: "a target with an empty name", served: create(WorkspaceMentionTargetsSchema, { targets: [{ name: { text: "" }, workspace: { id: "a" } }] }) },
    { name: "a target with no workspace", served: create(WorkspaceMentionTargetsSchema, { targets: [{ name: { text: "a" } }] }) },
    { name: "a target whose workspace has no id", served: create(WorkspaceMentionTargetsSchema, { targets: [{ name: { text: "a" }, workspace: { id: "" } }] }) },
    { name: "a target with no standing", served: create(WorkspaceMentionTargetsSchema, { targets: [{ name: { text: "a" }, workspace: { id: "a" } }] }) },
    { name: "a name served twice", served: targets("a", "a") },
  ];
  for (const tc of malformed) {
    it(`refuses ${tc.name} as malformed`, () => {
      // ACT + ASSERT
      expect(() => readMentionTargets(tc.served)).toThrow(MalformedView);
    });
  }

  it("leaves the page's targets as they were when a push is malformed", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("alpha");
    // ACT
    expect(() => applyMentionTargets(targets("a", "a"), () => [root])).toThrow(MalformedView);
    linkWorkspaceMentionsInText(root);
    // ASSERT
    expect(mentions(root)).toEqual(["alpha=ws-alpha"]);
  });
});

describe("a recently finished target", () => {
  it("links exactly as an open target does", () => {
    // ARRANGE
    applyMentionTargets(mentionTargets(openTarget("alpha"), finishedTarget("gone")), () => []);
    const root = tree("<code>alpha</code> and <code>gone</code>");
    // ACT
    linkWorkspaceMentionsInText(root);
    // ASSERT
    const [open, finished] = [...root.querySelectorAll(`.${WORKSPACE_MENTION_CLASS}`)];
    expect(mentions(root)).toEqual(["alpha=ws-alpha", "gone=ws-gone"]);
    expect(finished.className).toBe(open.className);
    expect(finished.tagName).toBe(open.tagName);
  });
});

describe("installWorkspaceMentionClicks", () => {
  /** A page whose SelectInEditor records its requests, with ROOT's clicks installed. */
  function page(root: HTMLElement) {
    const selected = recorded<SelectInEditorRequest>();
    const calls = selected.calls;
    const ctx = scriptedAppContext(
      {
        selectInEditor: (req) => {
          selected.record(req);
          return create(SelectInEditorResponseSchema, { result: { case: "success", value: { route: { case: "relayed", value: {} } } } });
        },
      },
      { workspace: WORKSPACE, failures: new RecordingSink() },
    );
    const uninstall = installWorkspaceMentionClicks(ctx, root);
    return { calls, selected, uninstall };
  }

  /**
   * A page whose OpenWorkspace answers OPENED (a refusal arm when not "success")
   * and whose SelectInEditor succeeds, each recording its requests in order.
   */
  function reopeningPage(root: HTMLElement, opened: "success" | "refused") {
    const order: string[] = [];
    const opens = recorded<OpenWorkspaceRequest>();
    const selects = recorded<SelectInEditorRequest>();
    const ctx = scriptedAppContext(
      {
        openWorkspace: (req) => {
          order.push("open");
          opens.record(req);
          return opened === "success"
            ? create(OpenWorkspaceResponseSchema, { result: { case: "success", value: {} } })
            : create(OpenWorkspaceResponseSchema, {
                result: { case: "error", value: { cause: { case: "vendorStartFailed", value: { detail: "the vendor refused" } } } },
              });
        },
        selectInEditor: (req) => {
          order.push("select");
          selects.record(req);
          return create(SelectInEditorResponseSchema, { result: { case: "success", value: { route: { case: "relayed", value: {} } } } });
        },
      },
      { workspace: WORKSPACE, failures: new RecordingSink() },
    );
    const uninstall = installWorkspaceMentionClicks(ctx, root);
    return { order, opens, selects, uninstall };
  }

  it("reopens a finished target's workspace, then selects it", async () => {
    // ARRANGE
    applyMentionTargets(mentionTargets(finishedTarget("gone")), () => []);
    const root = tree("<code>gone</code>");
    linkWorkspaceMentionsInText(root);
    const { order, opens, selects, uninstall } = reopeningPage(root, "success");
    // ACT
    root.querySelector<HTMLElement>(`.${WORKSPACE_MENTION_CLASS}`)?.click();
    // ASSERT
    await selects.reached(1);
    expect(order).toEqual(["open", "select"]);
    expect(opens.calls[0].workspace?.id).toBe("ws-gone");
    expect(selects.calls[0].workspace?.id).toBe("ws-gone");
    uninstall();
  });

  it("only selects an open target's workspace, never reopening it", async () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("<code>alpha</code>");
    linkWorkspaceMentionsInText(root);
    const { order, selects, uninstall } = reopeningPage(root, "success");
    // ACT
    root.querySelector<HTMLElement>(`.${WORKSPACE_MENTION_CLASS}`)?.click();
    // ASSERT
    await selects.reached(1);
    expect(order).toEqual(["select"]);
    uninstall();
  });

  it("draws a refused reopen at the mention, records it once, and selects nothing", async () => {
    // ARRANGE
    const capture = captureLogRecords();
    applyMentionTargets(mentionTargets(finishedTarget("gone")), () => []);
    const root = tree("<code>gone</code>");
    linkWorkspaceMentionsInText(root);
    const { order, opens, uninstall } = reopeningPage(root, "refused");
    const mention = root.querySelector<HTMLElement>(`.${WORKSPACE_MENTION_CLASS}`);
    // ACT
    mention?.click();
    // ASSERT
    await opens.reached(1);
    const refusal = await awaitDom(root, "the reopen's refusal", () => mention?.querySelector(".workspace-mention-refusal") ?? null);
    expect(refusal.getAttribute("data-arm")).toBe("vendorStartFailed");
    const record = await forwardedRecord(capture, "feed.workspace-mention-refused");
    expect(record.level.case).toBe("warn");
    expect(record.context).toMatchObject({ rpc: "OpenWorkspace", arm: "vendorStartFailed", workspace: "ws-gone" });
    const refusedRecords = (await forwardedRecords(capture)).filter((r) => r.operation === "feed.workspace-mention-refused");
    expect(refusedRecords).toHaveLength(1);
    expect(order).toEqual(["open"]);
    uninstall();
  });

  it("selects the mentioned workspace, echoed verbatim", async () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("<code>alpha</code>");
    linkWorkspaceMentionsInText(root);
    const { calls, selected, uninstall } = page(root);
    // ACT
    root.querySelector<HTMLElement>(`.${WORKSPACE_MENTION_CLASS}`)?.click();
    // ASSERT
    await selected.reached(1);
    expect(calls).toHaveLength(1);
    expect(calls[0].workspace?.id).toBe("ws-alpha");
    expect(calls[0].workspace?.dir).toBe("/w/alpha");
    uninstall();
  });

  it("claims the click so nothing beneath the feed sees it", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("alpha");
    linkWorkspaceMentionsInText(root);
    const { uninstall } = page(root);
    const beneath = vi.fn();
    root.querySelector(".mp-line")?.addEventListener("click", beneath);
    // ACT
    const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
    root.querySelector(`.${WORKSPACE_MENTION_CLASS}`)?.dispatchEvent(event);
    // ASSERT
    expect(event.defaultPrevented).toBe(true);
    expect(beneath).not.toHaveBeenCalled();
    uninstall();
  });

  it("leaves a modified click alone", () => {
    // ARRANGE
    applyMentionTargets(targets("alpha"), () => []);
    const root = tree("alpha");
    linkWorkspaceMentionsInText(root);
    const { calls, uninstall } = page(root);
    // ACT
    const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, metaKey: true });
    root.querySelector(`.${WORKSPACE_MENTION_CLASS}`)?.dispatchEvent(event);
    // ASSERT
    expect(event.defaultPrevented).toBe(false);
    expect(calls).toHaveLength(0);
    uninstall();
  });

  it("fails loudly, recorded at ERROR, on a mention naming no current target", async () => {
    // ARRANGE
    const capture = captureLogRecords();
    const root = tree(`<a class="${WORKSPACE_MENTION_CLASS}" ${WORKSPACE_MENTION_ATTRIBUTE}="ws-gone">gone</a>`);
    const calls: SelectInEditorRequest[] = [];
    const ctx = scriptedAppContext(
      { selectInEditor: (req) => (calls.push(req), create(SelectInEditorResponseSchema, {})) },
      { workspace: WORKSPACE, failures: new RecordingSink() },
    );
    const uninstall = installWorkspaceMentionClicks(ctx, root);
    const errors: unknown[] = [];
    const onError = (event: ErrorEvent): void => {
      errors.push(event.error);
      event.preventDefault();
    };
    window.addEventListener("error", onError);
    // ACT
    root.querySelector(`.${WORKSPACE_MENTION_CLASS}`)?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    // ASSERT
    window.removeEventListener("error", onError);
    expect(errors).toHaveLength(1);
    expect(calls).toHaveLength(0);
    const record = await forwardedRecord(capture, "feed.workspace-mention.stale");
    expect(record.level.case).toBe("error");
    expect(record.context).toMatchObject({ workspace: "ws-gone", targets: 0 });
    uninstall();
  });
});

describe("watchWorkspaceMentions", () => {
  it("subscribes as the page's own workspace and re-links the live trees on a push", async () => {
    // ARRANGE
    const requests: WatchWorkspaceMentionsRequest[] = [];
    const ctx = scriptedAppContext(
      {
        watchWorkspaceMentions: async function* (req) {
          requests.push(req);
          yield create(WatchWorkspaceMentionsResponseSchema, { push: { case: "targets", value: targets("alpha") } });
          await new Promise<never>(() => undefined);
        },
      },
      { workspace: WORKSPACE, failures: new RecordingSink() },
    );
    const root = tree("<code>alpha</code>");
    // ACT
    const stream = watchWorkspaceMentions(ctx, () => [root]);
    // ASSERT
    await awaitDom(root, "the pushed targets linking the mention", () => (mentions(root).length > 0 ? true : null));
    expect(mentions(root)).toEqual(["alpha=ws-alpha"]);
    expect(requests[0].viewer?.id).toBe(WORKSPACE.id);
    stream.cancel();
  });

  /** An embedded page the host does not show, its targets pushed by hand and its timers run by hand. */
  function unshownPage(root: Element, live: () => Element[] = () => [root]) {
    const presence = createPresence(document, true);
    const due: Array<{ fn: () => void; ms: number }> = [];
    const pushes: WorkspaceMentionTargets[] = [];
    let wake = (): void => undefined;
    const opens = recorded<WatchWorkspaceMentionsRequest>();
    const failures = new RecordingSink();
    const ctx = scriptedAppContext(
      {
        watchWorkspaceMentions: async function* (req) {
          opens.record(req);
          for (;;) {
            const next = pushes.shift();
            if (next === undefined) await new Promise<void>((resolve) => (wake = resolve));
            else yield create(WatchWorkspaceMentionsResponseSchema, { push: { case: "targets", value: next } });
          }
        },
      },
      { workspace: WORKSPACE, failures },
    );
    const held = recorded<number>();
    const stream = watchWorkspaceMentions(ctx, live, {
      presence,
      timers: {
        setTimeout: (fn, ms) => {
          due.push({ fn, ms });
          held.record(ms);
          return due.length;
        },
        clearTimeout: () => void due.splice(0),
      },
    });
    return {
      ctx,
      presence,
      stream,
      due,
      opens,
      failures,
      held,
      push: (next: WorkspaceMentionTargets) => {
        pushes.push(next);
        wake();
      },
    };
  }

  it("holds a later push while the host does not show the page, and draws it when shown", async () => {
    // ARRANGE
    const root = tree("alpha and beta");
    const page = unshownPage(root);
    page.push(targets("alpha"));
    await awaitDom(root, "the first targets drawn at once", () => (mentions(root).length > 0 ? true : null));
    // ACT
    page.push(targets("beta"));
    await page.held.reached(1);
    const unshown = mentions(root);
    page.presence.setShown(true);
    // ASSERT
    expect([unshown, page.held.calls, mentions(root), page.due]).toEqual([["alpha=ws-alpha"], [UNSHOWN_TARGETS_HOLD_MS], ["beta=ws-beta"], []]);
    page.stream.cancel();
    page.presence.dispose();
  });

  it("drops the targets it holds when its stream is cancelled", async () => {
    // ARRANGE
    const root = tree("alpha and beta");
    const page = await holdingPage(root);
    // ACT
    page.stream.cancel();
    page.presence.setShown(true);
    // ASSERT
    expect(mentions(root)).toEqual(["alpha=ws-alpha"]);
    page.presence.dispose();
  });

  /** An unshown page whose ROOT draws `alpha`, holding a push that serves `beta` alone. */
  async function holdingPage(root: Element, live?: () => Element[]) {
    const page = unshownPage(root, live);
    page.push(targets("alpha"));
    await awaitDom(root, "the first targets drawn at once", () => (mentions(root).length > 0 ? true : null));
    page.push(targets("beta"));
    await page.held.reached(1);
    return page;
  }

  it("draws what it holds once the wait is over, the page still unshown", async () => {
    // ARRANGE
    const root = tree("alpha and beta");
    const page = await holdingPage(root);
    // ACT
    page.due.splice(0)[0].fn();
    // ASSERT
    expect(mentions(root)).toEqual(["beta=ws-beta"]);
    page.stream.cancel();
    page.presence.dispose();
  });

  it("links a text drawn meanwhile with the targets the page has, and again when shown", async () => {
    // ARRANGE
    const root = tree("alpha and beta");
    const page = await holdingPage(root);
    // ACT
    linkWorkspaceMentionsInText(root);
    const meanwhile = mentions(root);
    page.presence.setShown(true);
    // ASSERT
    expect([meanwhile, mentions(root)]).toEqual([["alpha=ws-alpha"], ["beta=ws-beta"]]);
    page.stream.cancel();
    page.presence.dispose();
  });

  it("refuses a malformed push when it arrives, and holds only the next", async () => {
    // ARRANGE
    const root = tree("alpha and beta");
    const page = unshownPage(root);
    page.push(targets("alpha"));
    await awaitDom(root, "the first targets drawn at once", () => (mentions(root).length > 0 ? true : null));
    // ACT
    page.push(targets("a", "a"));
    page.push(targets("beta"));
    await page.held.reached(1);
    // ASSERT
    expect([page.failures.reported, page.held.calls.length]).toEqual([["frameUndecodable"], 1]);
    page.stream.cancel();
    page.presence.dispose();
  });

  it("files held targets it could not draw, and draws the ones the reopened stream pushes", async () => {
    // ARRANGE
    const capture = captureLogRecords();
    const root = tree("alpha and beta");
    let broken = false;
    const page = await holdingPage(root, () => {
      if (broken) throw new Error("no scope can be read");
      return [root];
    });
    broken = true;
    // ACT
    page.presence.setShown(true);
    await page.opens.reached(2);
    broken = false;
    page.push(targets("beta"));
    await awaitDom(root, "the reopened stream's targets drawn", () => (mentions(root)[0] === "beta=ws-beta" ? true : null));
    // ASSERT
    const record = await forwardedRecord(capture, "feed.workspace-mentions.held-undrawable");
    expect(record.level.case).toBe("error");
    expect(record.context).toMatchObject({ rpc: "WatchWorkspaceMentions", cause: "Error: no scope can be read" });
    expect(page.failures.reported).toEqual(["frameUndrawable"]);
    page.stream.cancel();
    page.presence.dispose();
  });

  it("drops the targets it holds when the page goes quiet", async () => {
    // ARRANGE
    const root = tree("alpha and beta");
    const page = await holdingPage(root);
    // ACT
    page.ctx.quiesce();
    page.presence.setShown(true);
    // ASSERT
    expect(mentions(root)).toEqual(["alpha=ws-alpha"]);
    page.presence.dispose();
  });
});
