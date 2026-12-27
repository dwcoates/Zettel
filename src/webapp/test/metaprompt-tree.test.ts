import { create } from "@bufbuild/protobuf";
import { describe, expect, it, vi } from "vitest";
import * as metapromptTree from "../src/metaprompt-tree.js";
import {
  WIDE_CHAR_CLASS,
  boxWideChars,
  closesLastUnit,
  formatTree,
  layoutTree,
  lineText,
  markReferences,
  renderTreeHtml,
  TreeOverflowError,
  TREE_LABEL_ATTRIBUTE,
  TREE_LABEL_CLASS,
  TREE_NODE_ATTRIBUTE,
  TREE_LABEL_AT_ATTRIBUTE,
  TREE_LABEL_PAD_CLASS,
  TREE_RAILS_CLASS,
  TREE_TEXT_END_ATTRIBUTE,
  TREE_REFERENCE_ATTRIBUTE,
  TREE_REFERENCE_CLASS,
  visibleWidth,
  columnMeasure,
  cssLength,
  type TreeMeasure,
  type TreeMeasureItem,
  type TreeRenderOptions,
  TreeLayouts,
  citedLabels,
  drawTreeRows,
  pieceKey,
  rowsHtml,
  textWidth,
  drawsWidth,
  readTree,
} from "../src/metaprompt-tree.js";
import { ProseTreeCodeSchema, ProseTreeSchema, type ProseTree } from "../../../proto/gen/ts/frontend/v1/prose_pb";
import { captureLogRecords, forwardedRecord, forwardedRecords } from "./log-capture.js";
import { inline } from "../src/markdown.js";
import { treeProse } from "./prose.js";
import { renderMessage } from "../src/log.js";

/** The root every wrap case hangs its branches under: nine columns wide. */
const R = "1 🎯 Root";

const identity = (s: string): string => s;

/** TEXT as the daemon parses it, which must be exactly one tree. */
function tree(text: string): ProseTree {
  const blocks = treeProse(text).blocks;
  const only = blocks[0]?.block;
  if (blocks.length !== 1 || only?.case !== "tree") throw new Error(`not one tree: ${JSON.stringify(text)}`);
  return only.value;
}

/** TEXT's tree, wrapped to WIDTH and drawn as text. */
function wrap(text: string, width: number): string {
  return formatTree(tree(text), width)
    .lines.map(lineText)
    .join("\n");
}

/** A hand-built graph, for the layouts a well-formed parse never produces. */
type NodeSpec = { parent?: number; label: string; text: string; marker?: string };
function graph(nodes: NodeSpec[], header?: string): ProseTree {
  return create(ProseTreeSchema, {
    header: header === undefined ? undefined : { text: header },
    nodes: nodes.map((n, index) => ({
      id: { index },
      place:
        n.parent === undefined
          ? { case: "root" as const, value: { marker: n.marker === undefined ? undefined : { text: n.marker } } }
          : { case: "branch" as const, value: { parent: { index: n.parent } } },
      label: { text: n.label },
      text: { markdown: n.text },
    })),
  });
}

describe("visibleWidth (rendered width)", () => {
  it.each([
    { name: "plain ascii", raw: "abc", want: 3 },
    { name: "tags contribute nothing", raw: `<a href="https://x/y">abc</a>`, want: 3 },
    { name: "mark and bold contribute nothing", raw: "<mark><b>abc</b></mark>", want: 3 },
    { name: "entity counts as one character", raw: "&lt;plugin&gt;", want: 8 },
    { name: "ampersand entity counts as one", raw: "a&amp;b", want: 3 },
    { name: "box drawing is single width", raw: "├── ", want: 4 },
    { name: "wide emoji counts as two", raw: "🎯", want: 2 },
    { name: "variation-selector emoji counts as two", raw: "✏️", want: 2 },
    { name: "zero-width joiner is free", raw: "a\u200db", want: 2 },
  ])("$name", ({ raw, want }) => {
    // Act + Assert
    expect(visibleWidth(raw)).toBe(want);
  });
});

// --- Layout: the graph as drawn rows ---

/** Every way a tree breaks what ProseTree documents. */
const MALFORMED_TREES: readonly { name: string; tree: () => ProseTree }[] = [
  {
    name: "a node whose id is not its index",
    tree: () => create(ProseTreeSchema, { nodes: [{ id: { index: 3 }, place: { case: "root", value: {} }, label: { text: "1" }, text: { markdown: "a" } }] }),
  },
  {
    name: "a node with no label",
    tree: () => create(ProseTreeSchema, { nodes: [{ id: { index: 0 }, place: { case: "root", value: {} }, text: { markdown: "a" } }] }),
  },
  {
    name: "a branch naming a later parent",
    tree: () => graph([{ label: "1", text: "a" }, { parent: 1, label: "1.1", text: "b" }]),
  },
  {
    name: "a node with no place",
    tree: () => create(ProseTreeSchema, { nodes: [{ id: { index: 0 }, label: { text: "1" }, text: { markdown: "a" } }] }),
  },
];

describe("layoutTree", () => {
  it("draws a canonical tree, header and all, exactly as it was written", () => {
    // Arrange
    const text = [
      "Response (✏️ changes made)",
      "",
      "1 🔧 Fixed the thing in module.ts",
      "├── 1.1 First supporting detail",
      "│   └── 1.1.1 Nested detail",
      "└── 1.2 Second supporting detail",
      "",
      "2 ✅ Tests pass",
      "└── 2.1 All of them",
    ].join("\n");
    // Act + Assert
    expect(wrap(text, 100)).toBe(text);
  });

  it("draws the rails from the graph, never from what the model wrote", () => {
    // Arrange — a stray leading space before a connector.
    const text = `${R}\n └── 1.1 alpha beta`;
    // Act + Assert
    expect(wrap(text, 100)).toBe(`${R}\n└── 1.1 alpha beta`);
  });

  it("draws a last child's descendants behind four spaces rather than a rail", () => {
    // Arrange
    const text = `${R}\n└── 1.1 a\n    ├── 1.1.1 b\n    └── 1.1.2 c`;
    // Act + Assert
    expect(wrap(text, 100)).toBe(text);
  });

  it("draws a root with no marker as its label and text", () => {
    // Arrange
    const g = graph([{ label: "1", text: "orphan" }, { parent: 0, label: "1.1", text: "leaf" }]);
    // Act + Assert
    expect(formatTree(g, 100).lines.map(lineText)).toEqual(["1 orphan", "└── 1.1 leaf"]);
  });

  it("draws a root whose only content is its marker as the marker alone", () => {
    // Arrange
    const g = graph([{ label: "1", text: "", marker: "🔧" }]);
    // Act + Assert
    expect(formatTree(g, 100).lines.map(lineText)).toEqual(["1 🔧"]);
  });

  it("draws a node's code beneath its head, in order", () => {
    // Arrange
    const g = create(ProseTreeSchema, {
      nodes: [
        {
          id: { index: 0 },
          place: { case: "root", value: { marker: { text: "🔧" } } },
          label: { text: "1" },
          text: { markdown: "A" },
          code: [{ language: "go", body: "x := 1" }],
        },
      ],
    });
    // Act
    const rows = layoutTree(g);
    // Assert
    expect(rows.map((r) => r.kind)).toEqual(["branch", "code"]);
  });

  it.each(MALFORMED_TREES)("refuses $name, recording it through the canonical logger", async ({ tree: malformed }) => {
    // Arrange
    const capture = captureLogRecords();
    // Act
    expect(() => layoutTree(malformed())).toThrow(/metaprompt tree/);
    // Assert
    const record = await forwardedRecord(capture, "metaprompt-tree.malformed");
    expect(record.level.case).toBe("error");
  });
});

describe("readTree", () => {
  it("answers each node's parent and children, by index", () => {
    // Arrange
    const g = graph([
      { label: "1", text: "a" },
      { parent: 0, label: "1.1", text: "b" },
      { parent: 1, label: "1.1.1", text: "c" },
      { parent: 0, label: "1.2", text: "d" },
      { label: "2", text: "e" },
    ]);
    // Act + Assert
    expect(readTree(g)).toEqual({ parent: [null, 0, 1, 0, null], children: [[1, 3], [2], [], [], []] });
  });

  it("answers no node for an empty tree", () => {
    expect(readTree(graph([]))).toEqual({ parent: [], children: [] });
  });

  it.each(MALFORMED_TREES)("refuses $name, recording nothing", async ({ tree: malformed }) => {
    // Arrange
    const capture = captureLogRecords("debug");
    // Act
    expect(() => readTree(malformed())).toThrow(/metaprompt tree/);
    // Assert
    expect(await forwardedRecords(capture)).toEqual([]);
  });
});

describe("drawsWidth", () => {
  it.each([
    ["plain words", "Fixed the thing in module.ts"],
    ["no text at all", ""],
    ["only spaces", "  "],
    ["markup and code", "**bold** `code()` [link](https://example.test)"],
    ["an accent on its letter", "re\u0301sume\u0301"],
    ["an emoji of joined parts", "\u{1f468}\u200d\u{1f469}\u200d\u{1f467} here"],
    ["an emoji with its presentation selector", "done \u270f\ufe0f now"],
  ])("is sure of a node of %s", (_what, text) => {
    expect(drawsWidth(graph([{ label: "1", text }]))).toBe(true);
  });

  it.each([
    ["a zero-width space", "\u200b"],
    ["a zero-width space among words", "one \u200b two"],
    ["a control", "a \u0007 b"],
    ["a mark at the start", "\u0301a"],
    ["a mark after a space", "a \u0301"],
    ["a mark after markup", "**\u0301**"],
    ["a joiner alone", "\u200d"],
  ])("is not sure of a node of %s", (_what, text) => {
    expect(drawsWidth(graph([{ label: "1", text }]))).toBe(false);
  });

  it("reads a root's marker as well as its text", () => {
    expect(drawsWidth(graph([{ label: "1", text: "a", marker: "\u200b" }]))).toBe(false);
  });

  it("reads every node", () => {
    expect(drawsWidth(graph([{ label: "1", text: "a" }, { parent: 0, label: "1.1", text: "\u200b" }]))).toBe(false);
  });
});

// --- The wrap engine, the former daemon treefmt algorithm ---
//
// Each case keeps the input shape, field width and expectation of the Go test
// it was carried over from (the daemon's treefmt suite, since deleted), restated
// as a whole tree the daemon parses: the branch under test hangs from R, and the
// width grows by the columns its label lost (`1.3. ` became `1.1 `).

describe("wrap engine — the daemon algorithm, ported", () => {
  it("leaves branches that fit untouched", () => {
    // Arrange
    const text = `${R}\n├── 1.1 Short enough.\n└── 1.2 Also short.`;
    // Act + Assert
    expect(wrap(text, 100)).toBe(text);
  });

  it("wraps a too-wide branch with a hanging indent under its text column", () => {
    // Arrange — width 14 fits "├── 1.1 foo" (11 columns) but not " bar".
    const text = `${R}\n├── 1.1 foo bar\n└── 1.2 x`;
    // Act + Assert
    expect(wrap(text, 14)).toBe(`${R}\n├── 1.1 foo\n│       bar\n└── 1.2 x`);
  });

  it("blanks a wrapped last child's connector column", () => {
    // Act + Assert
    expect(wrap(`${R}\n└── 1.1 foo bar`, 14)).toBe(`${R}\n└── 1.1 foo\n        bar`);
  });

  it("aligns a wrapped root under its own text, holding its children's rail", () => {
    // Act + Assert
    expect(wrap("1 🎯 foo bar\n└── 1.1 x", 9)).toBe("1 🎯 foo\n│ bar\n└── 1.1 x");
  });

  it("extends every ancestor rule on a nested continuation", () => {
    // Arrange
    const text = `${R}\n├── 1.1 a\n│   ├── 1.1.1 foo bar\n│   └── 1.1.2 y\n└── 1.2 z`;
    // Act + Assert
    expect(wrap(text, 20)).toBe(`${R}\n├── 1.1 a\n│   ├── 1.1.1 foo\n│   │         bar\n│   └── 1.1.2 y\n└── 1.2 z`);
  });

  it("holds open the column of a wrapped branch's own children", () => {
    // Arrange — a wrap above a subtree keeps the child connector column busy.
    const text = `${R}\n├── 1.1 aaaa bbbb cccc\n│   └── 1.1.1 Leaf.\n└── 1.2 z`;
    // Act + Assert
    expect(wrap(text, 21)).toBe(`${R}\n├── 1.1 aaaa bbbb\n│   │   cccc\n│   └── 1.1.1 Leaf.\n└── 1.2 z`);
  });

  it("blanks the column when the next branch is a sibling, not a child", () => {
    // Arrange
    const text = `${R}\n├── 1.1 aaaa bbbb cccc\n└── 1.2 Leaf.`;
    // Act + Assert
    expect(wrap(text, 21)).toBe(`${R}\n├── 1.1 aaaa bbbb\n│       cccc\n└── 1.2 Leaf.`);
  });

  it("wraps repeatedly when one continuation is not enough", () => {
    // Act + Assert
    expect(wrap(`${R}\n├── 1.1 aaa bbb ccc ddd\n└── 1.2 x`, 12)).toBe(
      `${R}\n├── 1.1 aaa\n│       bbb\n│       ccc\n│       ddd\n└── 1.2 x`,
    );
  });

  it("preserves a blank line between roots", () => {
    // Arrange
    const text = "1 🔧 First.\n└── 1.1 a\n\n2 ✅ Second.\n└── 2.1 b";
    // Act + Assert
    expect(wrap(text, 100)).toBe(text);
  });

  it("never splits an inline element that fits on its own", () => {
    // Arrange — the field is 15 - 8 = 7 columns, so the anchor lands whole.
    const text = `${R}\n└── 1.1 see <a href="https://x/y">symbol</a> now`;
    // Act + Assert
    expect(wrap(text, 15)).toBe(`${R}\n└── 1.1 see\n        <a href="https://x/y">symbol</a>\n        now`);
  });

  it("splits an overlong element with its tags closed and reopened", () => {
    // Act + Assert
    expect(wrap(`${R}\n└── 1.1 <mark><b>alpha beta gamma</b></mark>`, 18)).toBe(
      `${R}\n└── 1.1 <mark><b>alpha beta</b></mark>\n        <mark><b>gamma</b></mark>`,
    );
  });

  it("measures entities as one character each", () => {
    // Arrange — "&lt;plugin&gt;" renders as 8 columns, so it fits 16.
    const text = `${R}\n└── 1.1 &lt;plugin&gt;`;
    // Act + Assert
    expect(wrap(text, 16)).toBe(text);
  });

  it("reports an unsplittable word wider than the limit rather than truncating it", () => {
    // Act
    const result = formatTree(tree(`${R}\n└── 1.1 aaaaaaaaaaaaaaaaaaaa`), 12);
    // Assert — the word is kept whole and named in overflows.
    expect([result.overflows, lineText(result.lines[1])]).toEqual([
      ["aaaaaaaaaaaaaaaaaaaa"],
      "└── 1.1 aaaaaaaaaaaaaaaaaaaa",
    ]);
  });

  it("refuses a branch whose prefix alone exceeds the width", () => {
    // Arrange — "    └── 1.1.1 " is 14 columns, wider than 10.
    const deep = tree(`${R}\n└── 1.1 a\n    └── 1.1.1 text`);
    // Act + Assert
    expect(() => formatTree(deep, 10)).toThrow(TreeOverflowError);
  });
});

// --- Inline-code balancing across a wrap break ---
//
// The branch body is RAW MARKDOWN rendered later through the `inline()` pass, so
// a backtick code span split across two wrapped lines must be closed at the end
// of one line and reopened at the start of the next, leaving every line a
// self-contained, balanced inline-code span.

/** The count of unescaped backticks in S (a `\`` is a literal, not counted). */
function unescapedBackticks(s: string): number {
  let count = 0;
  for (let i = 0; i < s.length; i++) {
    if (s[i] === "\\") {
      i++;
      continue;
    }
    if (s[i] === "`") count++;
  }
  return count;
}

describe("wrap engine — inline-code balancing", () => {
  it("wraps a long inline-code branch into lines that are each balanced", () => {
    // Arrange — the owner's example: one long inline-code span on a root branch.
    const body = `${R}\n└── 1.1 \`i am longer than one line after 'one'\``;
    // Act
    const lines = formatTree(tree(body), 29).lines.map(lineText);
    // Assert — it wrapped, and every wrapped line has even (balanced) backticks.
    expect(lines.length).toBeGreaterThan(1);
    expect(lines.every((l) => unescapedBackticks(l) % 2 === 0)).toBe(true);
  });

  it("closes and reopens the span at a break that falls mid-code-span", () => {
    // Arrange — width 18 leaves a 10-column field; the span breaks twice.
    // Act + Assert — each line is its own valid `code` span, none unbalanced.
    expect(wrap(`${R}\n└── 1.1 \`alpha beta gamma\``, 18)).toBe(
      `${R}\n└── 1.1 \`alpha\`\n        \`beta\`\n        \`gamma\``,
    );
  });

  it("leaves a code span that fits on one line untouched", () => {
    // Arrange — the whole branch fits, so no backtick is added or moved.
    const body = `${R}\n├── 1.1 see \`short code\` here\n└── 1.2 x`;
    // Act + Assert
    expect(wrap(body, 100)).toBe(body);
  });

  it("balances the code span in a branch mixing plain text and code", () => {
    // Arrange — plain words surround a code span that must break across lines.
    const body = `${R}\n└── 1.1 run \`alpha beta gamma delta\` now`;
    // Act
    const lines = formatTree(tree(body), 20).lines.map(lineText);
    // Assert — it wrapped and no line carries an odd/unbalanced backtick.
    expect(lines.length).toBeGreaterThan(1);
    expect(lines.every((l) => unescapedBackticks(l) % 2 === 0)).toBe(true);
    // The plain trailing word rejoins prose, carrying no open span across it.
    expect(lines.some((l) => l.includes("now") && unescapedBackticks(l) % 2 === 0)).toBe(true);
  });

  it("never itself overflows the width with the added balancing backticks", () => {
    // Arrange — a wide code span at a tight width; balancing must not spill.
    const body = `${R}\n└── 1.1 \`aaaa bbbb cccc dddd eeee ffff\``;
    // Act
    const lines = formatTree(tree(body), 17).lines.map(lineText);
    // Assert — every emitted line, backticks included, stays within the limit.
    expect(lines.every((l) => visibleWidth(l) <= 17)).toBe(true);
  });

  it("treats a backslash-escaped backtick as a literal, not a delimiter", () => {
    // Arrange — the escaped backtick opens no span, so no balancing is added.
    const body = `${R}\n└── 1.1 a \\\` b c d e f g h i j k`;
    // Act — it must wrap without throwing and keep the literal escaped backtick.
    const lines = formatTree(tree(body), 17).lines.map(lineText);
    // Assert — the escaped backtick survives and only it is present (odd count,
    // because it is a literal the wrapper never balanced).
    const joined = lines.join("\n");
    expect(joined).toContain("\\`");
    expect(unescapedBackticks(joined)).toBe(0);
  });

  it("renders each wrapped code line as a <code> element, not a stray backtick", () => {
    // Arrange — a minimal inline pass that turns `x` spans into <code>x</code>.
    const inlineCode = (s: string): string => s.replace(/`([^`]+)`/g, "<code>$1</code>");
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 \`alpha beta gamma\``), inlineCode, columnMeasure(18));
    // Assert — every content span of the branch became a <code>, and no bare
    // backtick leaks.
    const contents = [...html.matchAll(/<span class="mp-content">(.*?)<\/span>/g)].map((m) => m[1]).slice(1);
    expect(contents.length).toBeGreaterThan(1);
    expect(contents.every((c) => c.includes("<code>") && !c.includes("`"))).toBe(true);
  });
});

describe("a node's label", () => {
  it("is drawn as its own element naming the label", () => {
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 Detail`), identity, columnMeasure(100));
    // Assert
    expect(html).toContain(`<span class="${TREE_LABEL_CLASS}" ${TREE_LABEL_ATTRIBUTE}="1.1">1.1</span> `);
  });

  it("is drawn on a root too", () => {
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 Detail`), identity, columnMeasure(100));
    // Assert
    expect(html).toContain(`<span class="${TREE_LABEL_CLASS}" ${TREE_LABEL_ATTRIBUTE}="1">1</span> `);
  });

  it("is not drawn on a wrapped line's continuation", () => {
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 foo bar`), identity, columnMeasure(14));
    // Assert — two labels: the root's and 1.1's head line, none on its wrap.
    expect(html.split(`class="${TREE_LABEL_CLASS}"`).length - 1).toBe(2);
  });
});

describe("a node's lines", () => {
  /** Each drawn line of HTML as its classes, its attributes and its label's classes. */
  const lines = (html: string): { classes: string[]; attributes: Record<string, string>; labelClasses: string[] }[] =>
    [...html.matchAll(/<div class="(mp-line[^"]*)"((?: [a-z-]+="[^"]*")*)>(.*?)<\/div>/gu)].map((m) => ({
      classes: m[1].split(" "),
      attributes: Object.fromEntries([...m[2].matchAll(/ ([a-z-]+)="([^"]*)"/gu)].map((a) => [a[1], a[2]])),
      labelClasses: /<span class="(mp-label[^"]*)"/u.exec(m[3])?.[1].split(" ") ?? [],
    }));

  it("all name their node, its wrap lines too", () => {
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 foo bar`), identity, columnMeasure(14));
    // Assert
    expect(lines(html).map((l) => l.attributes[TREE_NODE_ATTRIBUTE])).toEqual(["1", "1.1", "1.1"]);
  });

  it("wear the caller's decoration, by the node's index", () => {
    // Arrange
    const decorate = (node: number) =>
      node === 1 ? { lineClass: "picked", attributes: { "data-x": "y" }, labelClass: "picked-label" } : undefined;
    // Act
    const drawn = lines(renderTreeHtml(tree(`${R}\n└── 1.1 foo bar`), identity, columnMeasure(14), undefined, { decorate }));
    // Assert
    expect(drawn.map((l) => [l.classes.includes("picked"), l.attributes["data-x"] ?? null, l.labelClasses.includes("picked-label")])).toEqual([
      [false, null, false],
      [true, "y", true],
      [true, "y", false],
    ]);
  });

  it("stand with no blank line between roots when the caller says so", () => {
    // Arrange
    const twoRoots = graph([
      { label: "1", text: "a" },
      { label: "2", text: "b" },
    ]);
    // Act
    const html = renderTreeHtml(twoRoots, identity, columnMeasure(40), undefined, { rootGap: false });
    // Assert
    expect([html.includes("mp-blank"), renderTreeHtml(twoRoots, identity, columnMeasure(40)).includes("mp-blank")]).toEqual([false, true]);
  });
});

describe("renderTreeHtml", () => {
  it("renders a fitting branch as a prefix/content pair with real connectors", () => {
    // Act
    const html = renderTreeHtml(tree(`${R}\n├── 1.1 Detail\n└── 1.2 x`), identity, columnMeasure(100));
    // Assert
    expect(html).toContain(`<span class="mp-prefix"><span class="mp-connectors">├── </span><span class="mp-label" data-label="1.1">1.1</span> </span>`);
    expect(html).toContain(`<span class="mp-content">Detail</span>`);
  });

  it("emits real rail characters on a wrapped branch's continuation", () => {
    // Arrange — 1.1 has a child, so the wrap holds a rail; force a wrap at 15.
    const html = renderTreeHtml(tree(`${R}\n├── 1.1 aaaa bbbb cccc\n│   └── 1.1.1 x\n└── 1.2 y`), identity, columnMeasure(15));
    // Assert — the continuation prefix carries the ancestor rail plus 1.1's own
    // held-open child rail as REAL characters in the prefix span, no repaint.
    expect(html).toContain(`<span class="mp-prefix"><span class="mp-connectors">│   </span><span class="mp-label-pad mp-label-pad-ruled" style="width: 4ch">│   </span></span>`);
    expect(html).not.toContain("mp-rail");
  });

  it("renders blank lines as spacer rows", () => {
    // Act
    const html = renderTreeHtml(tree("1 🔧 A\n└── 1.1 a\n\n2 ✅ B\n└── 2.1 b"), identity, columnMeasure(100));
    // Assert
    expect(html).toContain(`class="mp-line mp-blank"`);
  });

  it("escapes markup in tree content", () => {
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 <img src=x>`), identity, columnMeasure(100));
    // Assert
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;img src=x&gt;");
  });

  it("routes content through the injected inline pass", () => {
    // Arrange
    const shout = (s: string): string => s.toUpperCase();
    // Act + Assert
    expect(renderTreeHtml(tree(`${R}\n└── 1.1 detail`), shout, columnMeasure(100))).toContain("DETAIL");
  });

  it("falls back to unwrapped lines and surfaces the issue when a prefix cannot fit", () => {
    // Arrange — a prefix wider than the width, and a spy for the issue callback.
    const issues: string[] = [];
    // Act
    const html = renderTreeHtml(tree(`${R}\n└── 1.1 a\n    └── 1.1.1 text`), identity, columnMeasure(10), (message) =>
      issues.push(renderMessage(message)),
    );
    // Assert — the tree is still drawn, and the refusal was surfaced, not swallowed.
    expect(html).toContain("text");
    expect(issues).toHaveLength(1);
    expect(issues[0]).toContain("could not be wrapped");
  });

  it("renders an interior fenced block as an opaque code block, not tree lines", () => {
    // Arrange — a code fence nested beneath 1.2, with a branch after it.
    const text = [
      "1 🔧 Made a file",
      "├── 1.1 File contents",
      "    ```python",
      '    if __name__ == "__main__":',
      "        main()",
      "    ```",
      "└── 1.2 Done",
    ].join("\n");
    // Act
    const html = renderTreeHtml(tree(text), identity, columnMeasure(100));
    // Assert — the code sits in a <pre><code>, not a tree line, and is NOT
    // markdown-parsed, so `__name__` stays literal and is never bolded.
    expect(html).toContain('<pre class="md-code">');
    expect(html).toContain("__name__");
    expect(html).not.toContain("<strong>");
    // The fence delimiters themselves never leak as tree lines.
    expect(html).not.toContain("```");
    // Branches around the code still render as tree lines.
    expect(html).toContain(`<span class="mp-prefix"><span class="mp-connectors">└── </span><span class="mp-label" data-label="1.2">1.2</span> </span>`);
  });

  it("renders a fence drawn behind its branch's rail as a code block with the rail stripped", () => {
    // Arrange — the delimiters and body all carry the `│   ` rail of 1.1.
    const text = [
      "1 🔧 Refused",
      "├── 1.1 The daemon logged the refusal",
      "│   ```json",
      '│   "cause": "unknown_repository"',
      "│   ```",
      "└── 1.2 Done",
    ].join("\n");
    // Act
    const html = renderTreeHtml(tree(text), identity, columnMeasure(100));
    // Assert — one code block holding the body without its rail, no delimiter
    // leaking as a tree line, and the branch after it still a tree line.
    expect(html).toMatch(/<pre class="md-code">(?:(?!<\/pre>).)*<code class="hljs lang-json">/);
    expect(html).not.toContain("```");
    expect(html).not.toMatch(/<code[^>]*>│/);
    expect(html).toContain(`<span class="mp-prefix"><span class="mp-connectors">└── </span><span class="mp-label" data-label="1.2">1.2</span> </span>`);
  });

  it("keeps a code body's own rail beyond its fence's indent", () => {
    // Arrange — an unrailed fence whose code is itself a drawn tree.
    const text = [R, "├── 1.1 Shape", "    ```", "    │   ├── x", "    ```", "└── 1.2 Done"].join("\n");
    // Act
    const html = renderTreeHtml(tree(text), identity, columnMeasure(100));
    // Assert
    expect(html).toContain("<code class=\"hljs\">│   ├── x</code>");
  });

  it("escapes an interior fenced block's markup rather than emitting it", () => {
    // Arrange — a language-less fence whose body carries a raw tag.
    const text = [R, "├── 1.1 Snippet", "    ```", "    <img src=x>", "    ```", "└── 1.2 Done"].join("\n");
    // Act
    const html = renderTreeHtml(tree(text), identity, columnMeasure(100));
    // Assert — the tag is escaped inside the code block, not rendered.
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;img src=x&gt;");
  });
});

/** LABEL as markReferences marks a citation of it. */
const cited = (label: string): string =>
  `<span class="${TREE_REFERENCE_CLASS}" ${TREE_REFERENCE_ATTRIBUTE}="${label}">${label}</span>`;

describe("markReferences", () => {
  const labels = new Set(["1", "1.2", "1.3.1"]);

  it.each([
    ["a parenthesized label of the tree", "the fix (1.3.1) holds", `the fix (${cited("1.3.1")}) holds`],
    ["a root's label", "see (1)", `see (${cited("1")})`],
    ["each label of a comma-joined citation", "(1.2, 1.3.1)", `(${cited("1.2")}, ${cited("1.3.1")})`],
    ["each label of an and-joined citation", "(1.2 and 1)", `(${cited("1.2")} and ${cited("1")})`],
    ["only the labels of a citation the tree holds", "(1.2, 4.5)", `(${cited("1.2")}, 4.5)`],
  ])("marks %s", (_name, html, marked) => {
    // Act + Assert
    expect(markReferences(html, labels)).toBe(marked);
  });

  it.each([
    ["a bare label of the tree, adding parentheses", "check out 1.3.1 entry", `check out (${cited("1.3.1")}) entry`],
    ["a bare label before a sentence period", "see 1.2.", `see (${cited("1.2")}).`],
    ["a bare label beside a parenthesized one", "1.2 and (1.3.1)", `(${cited("1.2")}) and (${cited("1.3.1")})`],
  ])("marks %s", (_name, html, marked) => {
    // Act + Assert
    expect(markReferences(html, labels)).toBe(marked);
  });

  it.each([
    ["a label the tree does not hold", "(4.5)"],
    ["a bare label the tree does not hold", "see 4.5 here"],
    ["a bare whole number naming a root", "pick 1 of them"],
    ["a bare label inside a longer dotted number", "version 1.2.9 ships"],
    ["a bare label glued to a word", "x1.2 and 1.2x"],
    ["parentheses holding more than labels", "(see 1.2)"],
    ["a citation inside code", "<code>(1.2)</code>"],
    ["a citation inside a link", `<a href="x">(1.2)</a>`],
    ["a label inside a tag's attribute", `<span title="(1.2)">x</span>`],
  ])("leaves %s unmarked", (_name, html) => {
    // Act + Assert
    expect(markReferences(html, labels)).toBe(html);
  });

  it("marks a citation after a closed code span", () => {
    // Act + Assert
    expect(markReferences("<code>x</code> (1.2)", labels)).toBe(`<code>x</code> (${cited("1.2")})`);
  });
});

/** A root 1 with children 1.1 and 1.2, 1.2's text TEXT. */
const citing = (text: string): ProseTree =>
  graph([
    { label: "1", text: "Root" },
    { parent: 0, label: "1.1", text: "Detail" },
    { parent: 0, label: "1.2", text },
  ]);

describe("renderTreeHtml's citations", () => {
  it("marks a citation of another node of the tree", () => {
    // Act
    const html = renderTreeHtml(citing("see (1.1)"), identity, columnMeasure(100));
    // Assert
    expect(html).toContain(`see (${cited("1.1")})`);
  });

  it("marks a citation after the inline pass, so a code span stays literal", () => {
    // Act
    const html = renderTreeHtml(citing("`(1.1)` and (1.1)"), inline, columnMeasure(100));
    // Assert
    expect(html.match(new RegExp(TREE_REFERENCE_CLASS, "g"))?.length).toBe(1);
  });

  it("marks a citation on a wrapped line without widening it", () => {
    // Act
    const html = renderTreeHtml(citing("aaaa bbbb (1.1)"), identity, columnMeasure(16));
    // Assert
    expect([html.includes(cited("1.1")), html.split(`${TREE_NODE_ATTRIBUTE}="1.2"`).length - 1]).toEqual([true, 3]);
  });
});

describe("renderTreeHtml's column budget", () => {
  it("exports no default width to fall back to", () => {
    // Act + Assert
    expect(Object.keys(metapromptTree)).not.toContain("DEFAULT_TREE_COLS");
  });

  it.each([
    { name: "zero", width: 0 },
    { name: "a negative width", width: -3 },
    { name: "a fractional width", width: 40.5 },
    { name: "NaN", width: Number.NaN },
  ])("refuses $name rather than guessing a width", ({ width }) => {
    // Act + Assert
    expect(() => renderTreeHtml(tree(`${R}\n└── 1.1 Detail`), identity, columnMeasure(width))).toThrow(RangeError);
  });

  it("records the refused width through the canonical logger", async () => {
    // Arrange
    const capture = captureLogRecords();
    // Act
    expect(() => renderTreeHtml(tree(`${R}\n└── 1.1 Detail`), identity, columnMeasure(0))).toThrow(RangeError);
    // Assert
    const record = await forwardedRecord(capture, "metaprompt-tree.invalid-width");
    expect([record.level.case, record.context]).toEqual(["error", expect.objectContaining({ width: 0 })]);
  });
});

describe("boxWideChars", () => {
  const box = (cluster: string): string => `<span class="${WIDE_CHAR_CLASS}">${cluster}</span>`;

  it.each([
    { name: "an astral emoji", html: "a 🔧 b", want: `a ${box("🔧")} b` },
    { name: "an emoji with its variation selector", html: "✏️x", want: `${box("✏️")}x` },
    { name: "a BMP emoji", html: "✅", want: box("✅") },
    { name: "a CJK ideograph", html: "中", want: box("中") },
    { name: "a zero-width-joined pair, joiner outside", html: "👨\u200d👩", want: `${box("👨")}\u200d${box("👩")}` },
    { name: "narrow text and box-drawing rails", html: "│   ├── 1.1 abc", want: "│   ├── 1.1 abc" },
    { name: "an emoji inside a tag's text, the tag untouched", html: "<code>🔧</code>", want: `<code>${box("🔧")}</code>` },
    { name: "an emoji-looking attribute, never split", html: '<a title="🔧">x</a>', want: '<a title="🔧">x</a>' },
  ])("boxes $name", ({ html, want }) => {
    // Act + Assert
    expect(boxWideChars(html)).toBe(want);
  });

  it("boxes exactly the characters the width model counts as two columns", () => {
    // Arrange
    const text = "1 🔧 ✏️ ✅ 中 a";
    // Act — the box count, times two, plus the narrow characters left outside.
    const boxed = boxWideChars(text);
    const boxes = boxed.split(`class="${WIDE_CHAR_CLASS}"`).length - 1;
    const outside = boxed.replace(new RegExp(`<span class="${WIDE_CHAR_CLASS}">[^<]*</span>`, "g"), "");
    // Assert
    expect(boxes * 2 + visibleWidth(outside)).toBe(visibleWidth(text));
  });

  it("draws a root line's emoji inside a two-column box", () => {
    // Act
    const html = renderTreeHtml(tree("1 🔧 Fixed it\n└── 1.1 x"), identity, columnMeasure(100));
    // Assert
    expect(html).toContain(`<span class="mp-content">${box("🔧")} Fixed it</span>`);
  });
});

describe("inline code keeps its runs of spaces", () => {
  const wrapped = (body: string, width: number): string[] => formatTree(tree(body), width).lines.map(lineText);

  it("keeps a run of spaces inside an inline-code span on an unwrapped line", () => {
    // Arrange
    const body = [R, "└── 1.1 Inline `a    b` here."].join("\n");

    // Act
    const lines = wrapped(body, 200);

    // Assert
    expect(lines[1]).toBe("└── 1.1 Inline `a    b` here.");
  });

  it("keeps the span whole, spaces and all, when its line wraps elsewhere", () => {
    // Arrange
    const body = [R, "└── 1.1 a long line of plain prose that has to wrap `x  y` and then more prose after it"].join("\n");

    // Act
    const lines = wrapped(body, 40);

    // Assert
    expect(lines.some((line) => line.includes("`x  y`"))).toBe(true);
  });

  it("still collapses runs of spaces outside any span", () => {
    // Arrange
    const body = [R, "└── 1.1 plain    prose"].join("\n");

    // Act
    const lines = wrapped(body, 200);

    // Assert
    expect(lines[1]).toBe("└── 1.1 plain prose");
  });

  it("reads an unmatched backtick as prose, so the rest of the line still wraps", () => {
    // Arrange
    const body = [R, "└── 1.1 a stray ` backtick followed by enough plain words to need a wrap here"].join("\n");

    // Act
    const lines = wrapped(body, 40);

    // Assert
    expect(lines.length).toBeGreaterThan(2);
    expect(lines.every((line) => line.length <= 40)).toBe(true);
  });
});

describe("renderTreeHtml wraps by the width a line draws", () => {
  const lineContents = (html: string): string[] =>
    [...html.matchAll(/<span class="mp-content">(.*?)<\/span><\/div>/g)].map((m) => m[1]);
  const drawn = (content: string): string => content.replace(/<[^>]*>/g, "");

  it.each([
    {
      name: "a ~/ code span file link",
      src: "└── 1.1 see `~/a/very/long/directory/path/to/b.ts:12` now",
      text: "see b.ts:12 now",
    },
    {
      name: "an explicit link whose text is a path",
      src: "└── 1.1 see [~/a/very/long/directory/b.ts](~/a/very/long/directory/b.ts) now",
      text: "see b.ts now",
    },
  ])("keeps a branch on one line when $name draws only its file name", ({ src, text }) => {
    // Arrange — "└── 1.1 " is 8 columns; the drawn text fits 8 + 16, the source does not.
    // Act
    const contents = lineContents(renderTreeHtml(tree(`${R}\n${src}`), inline, columnMeasure(24))).slice(1);
    // Assert
    expect(contents.map(drawn)).toEqual([text]);
  });

  it("wraps before a link rather than cutting its markdown apart", () => {
    // Act — the drawn "aaaa the long config" is 20 columns, wider than the 16-column field.
    const contents = lineContents(renderTreeHtml(tree(`${R}\n└── 1.1 aaaa [the long config](~/x.el)`), inline, columnMeasure(24))).slice(1);
    // Assert — the link is one whole anchor on the continuation, never a literal "[" or "](".
    expect(contents.map(drawn)).toEqual(["aaaa", "the long config"]);
    expect(contents[1]).toMatch(/^<a href="~\/x.el"[^>]*>the long config<\/a>$/);
  });

  it("draws a bold phrase that crosses no wrap with no literal asterisks", () => {
    // Act
    const contents = lineContents(renderTreeHtml(tree(`${R}\n└── 1.1 aaaa **bold words**`), inline, columnMeasure(18))).slice(1);
    // Assert
    expect(contents.join("")).not.toContain("*");
    expect(contents.join("")).toContain("<strong>bold words</strong>");
  });

  it("does not count a code span's backticks toward the width", () => {
    // Act — "abc defgh" draws 9 columns, exactly the field; with backticks it is 11.
    const contents = lineContents(renderTreeHtml(tree(`${R}\n└── 1.1 abc \`defgh\``), inline, columnMeasure(17))).slice(1);
    // Assert
    expect(contents).toEqual(["abc <code>defgh</code>"]);
  });

  it("runs a header line outside any branch through the inline pass", () => {
    // Act
    const html = renderTreeHtml(tree("Response (`x`)\n\n1 🔧 A\n└── 1.1 b"), inline, columnMeasure(40));
    // Assert
    expect(html).toContain("Response (<code>x</code>)");
  });
});

describe("renderTreeHtml breaks a word too wide for a whole line between its characters", () => {
  // "└── 1.1 " is 8 columns of a 24-column budget: a 16-column field.
  const URL = "https://example.com/abcdefghijklmnopqrstuvwxyz";
  const lineContents = (html: string): string[] =>
    [...html.matchAll(/<span class="mp-content">(.*?)<\/span><\/div>/g)].map((m) => m[1]);
  const drawn = (content: string): string => content.replace(/<[^>]*>/g, "");
  const render = (text: string, onIssue?: Parameters<typeof renderTreeHtml>[3]): string =>
    renderTreeHtml(tree(`${R}\n└── 1.1 ${text}`), inline, columnMeasure(24), onIssue);

  it("fills each line of the field with the word's characters", () => {
    // Act
    const contents = lineContents(render(URL)).slice(1);
    // Assert
    expect(contents.map(drawn)).toEqual(["https://example.", "com/abcdefghijkl", "mnopqrstuvwxyz"]);
  });

  it("hangs every later piece of the word under the branch's text, on a wrap line", () => {
    // Act
    const html = render(URL);
    // Assert — two wrap lines, each carrying the label pad that indents it under the text.
    expect(html.match(new RegExp(`class="${TREE_LABEL_PAD_CLASS}"`, "g"))).toHaveLength(2);
  });

  it("closes the link at each break and reopens it on the next line", () => {
    // Act
    const contents = lineContents(render(URL)).slice(1);
    // Assert
    expect(contents.every((c) => /^<a [^>]*>[^<]*<\/a>$/.test(c))).toBe(true);
  });

  it("starts the word on a line of its own after the words before it", () => {
    // Act
    const contents = lineContents(render(`see ${URL}`)).slice(1);
    // Assert
    expect(contents.map(drawn)[0]).toBe("see");
  });

  it("keeps the punctuation after the link with the link's last characters", () => {
    // Act
    const contents = lineContents(render(`${URL}.`)).slice(1);
    // Assert
    expect(contents.map(drawn)).toEqual(["https://example.", "com/abcdefghijkl", "mnopqrstuvwxyz."]);
  });

  it("joins the words after the broken word to its last line with a space", () => {
    // Act
    const contents = lineContents(render(`${URL} o`)).slice(1);
    // Assert
    expect(contents.map(drawn)[2]).toBe("mnopqrstuvwxyz o");
  });

  it("never breaks inside a character cluster", () => {
    // Act — each "🔧" is two columns: the 16-column field holds seven after "aa".
    const contents = lineContents(render(`aa${"🔧".repeat(9)}`)).slice(1);
    // Assert
    expect(contents.map(drawn)).toEqual([`aa${"🔧".repeat(7)}`, "🔧🔧"]);
  });

  it("reports no overflow for a word it could break", () => {
    // Arrange
    const issues: string[] = [];
    // Act
    render(URL, (message) => issues.push(renderMessage(message)));
    // Assert
    expect(issues).toEqual([]);
  });

  it("measures the characters of a word too wide for its line in one call after its words", () => {
    // Arrange
    const calls: TreeMeasureItem[][] = [];
    // Act
    renderTreeHtml(graph([{ label: "1", text: "x" }, { parent: 0, label: "1.1", text: "WWWWWWWWWWWWWWWWWWWW" }]), identity, pxMeasure(160, calls));
    // Assert
    expect([calls.length, calls[0].some((i) => i.html === "W"), calls[1]]).toEqual([2, false, [{ kind: "text", html: "W" }]]);
  });

  it("measures no character of a word that fits its line", () => {
    // Arrange
    const calls: TreeMeasureItem[][] = [];
    // Act
    renderTreeHtml(graph([{ label: "1", text: "x" }, { parent: 0, label: "1.1", text: "WWWW" }]), identity, pxMeasure(160, calls));
    // Assert
    expect(calls.flat().map((i) => i.html)).not.toContain("W");
  });

  it("measures the characters of a word its measure's reach would make too wide", () => {
    // Arrange — "WWWW" is 80px beside a 64px prefix: it fits 160px now, and not at twice the size.
    const calls: TreeMeasureItem[][] = [];
    // Act
    renderTreeHtml(graph([{ label: "1", text: "x" }, { parent: 0, label: "1.1", text: "WWWW" }]), identity, {
      ...pxMeasure(160, calls),
      reach: 2,
    });
    // Assert
    expect(calls.flat().map((i) => i.html)).toContain("W");
  });

  it("breaks by each character's drawn width, not its count", () => {
    // Act — 1.1's 64px prefix leaves 96px: four 20px "W"s per line, never nine 10px characters.
    const html = renderTreeHtml(graph([{ label: "1", text: "x" }, { parent: 0, label: "1.1", text: "WWWWWWWWWW" }]), identity, pxMeasure(160));
    // Assert
    expect(textsOf(html, "mp-content").slice(1)).toEqual(["WWWW", "WWWW", "WW"]);
  });
});

describe("closesLastUnit", () => {
  it.each([
    { name: "joins a close tag with no text pending to the last unit", tag: "</a>", pending: "", units: 1, joins: true },
    { name: "keeps a close tag with text pending in the pending unit", tag: "</a>", pending: "x", units: 1, joins: false },
    { name: "keeps a close tag before any unit in the first unit", tag: "</a>", pending: "", units: 0, joins: false },
    { name: "rides an open tag on the next unit", tag: '<a href="u">', pending: "", units: 1, joins: false },
  ])("$name", ({ tag, pending, units, joins }) => {
    // Act + Assert
    expect(closesLastUnit(tag, pending, units)).toBe(joins);
  });

  it("is the rule both a word split and a character split place a close tag by", () => {
    // Arrange — a close tag after a space (word split) and before a period (character split).
    const URL = "https://example.com/abcdefghijklmnopqrstuvwxyz";
    // Act
    const words = wrap(`${R}\n└── 1.1 <b>alpha beta gamma </b>x`, 18);
    const chars = renderTreeHtml(tree(`${R}\n└── 1.1 ${URL}.`), inline, columnMeasure(24));
    // Assert — each line closes the element its own text is in.
    expect([words.split("\n")[2] === "        <b>gamma</b> x", chars.includes("mnopqrstuvwxyz</a>.")]).toEqual([true, true]);
  });
});

describe("formatTree without an inline pass", () => {
  it("still wraps the raw markdown, backticks counted, as the daemon formatter does", () => {
    // Act
    const { lines } = formatTree(tree(`${R}\n└── 1.1 abc \`defgh\``), 17);
    // Assert
    expect(lines.map(lineText)).toEqual([R, "└── 1.1 abc", "        `defgh`"]);
  });
});

/**
 * A px measure for the wrap: every rails column 6px, every text column 10px
 * (a `W` 20px, the one glyph a proportional face draws wider), so a wrap that
 * counted characters instead of widths would break in the wrong place.
 */
function pxMeasure(budget: number, calls: TreeMeasureItem[][] = [], firstLineBudget: number = budget): TreeMeasure {
  return {
    unit: "px",
    budget,
    firstLineBudget,
    basis: "px",
    reach: 1,
    widths: (items) => {
      calls.push([...items]);
      return items.map((item) => {
        const text = metapromptTree.stripTags(item.html);
        if (item.kind === "rails") return visibleWidth(text) * 6;
        return [...text].reduce((px, ch) => px + (ch === "W" ? 20 : visibleWidth(ch) * 10), 0);
      });
    },
  };
}

/** Every drawn branch line of HTML, as (its node, its label start, its text end). */
function edges(html: string): [string, string | null, string][] {
  const attr = (tag: string, name: string): string | null => new RegExp(`${name}="([^"]*)"`).exec(tag)?.[1] ?? null;
  return [...html.matchAll(/<div class="mp-line"[^>]*>/g)]
    .map((m) => m[0])
    .filter((tag) => tag.includes(TREE_NODE_ATTRIBUTE))
    .map((tag) => [attr(tag, TREE_NODE_ATTRIBUTE) ?? "", attr(tag, TREE_LABEL_AT_ATTRIBUTE), attr(tag, TREE_TEXT_END_ATTRIBUTE) ?? ""]);
}

/** The text of every element of HTML wearing CLASSNAME alone, in order. */
function textsOf(html: string, className: string): string[] {
  return [...html.matchAll(new RegExp(`<span class="${className}">([^<]*)</span>`, "g"))].map((m) => m[1]);
}

describe("columnMeasure", () => {
  it("answers its budget in columns", () => {
    // Act
    const measure = columnMeasure(40);
    // Assert
    expect([measure.unit, measure.budget]).toEqual(["ch", 40]);
  });

  it("gives the first line the whole budget unless told", () => {
    // Act
    const measure = columnMeasure(40);
    // Assert
    expect(measure.firstLineBudget).toBe(40);
  });

  it("gives the first line the columns it is told", () => {
    // Act
    const measure = columnMeasure(40, 30);
    // Assert
    expect([measure.budget, measure.firstLineBudget]).toEqual([40, 30]);
  });

  it("measures every piece in rendered columns, markup and all", () => {
    // Act + Assert
    expect(columnMeasure(40).widths([{ kind: "rails", html: "│   " }, { kind: "text", html: "<b>a</b> &amp; 🔧" }])).toEqual([4, 6]);
  });
});

describe("renderTreeHtml wraps by its measure", () => {
  /** R's root, hand-built. */
  const ROOT: NodeSpec = { label: "1", text: "Root", marker: "🎯" };

  it("asks the measure once for every piece the tree can place", () => {
    // Arrange
    const calls: TreeMeasureItem[][] = [];
    // Act
    renderTreeHtml(graph([ROOT, { parent: 0, label: "1.1", text: "aaaa bbbb" }, { parent: 0, label: "1.2", text: "cccc" }]), identity, pxMeasure(400, calls));
    // Assert
    expect([calls.length, calls[0].some((i) => i.kind === "rails" && i.html === "├── "), calls[0].some((i) => i.html === "bbbb")]).toEqual([1, true, true]);
  });

  it("breaks a line where its drawn width runs out, not its character count", () => {
    // 1.1's prefix is 24px of rails and 40px of label: 64px. "WWW"
    // draws 60px and "aaa" 30px, so 64 + 60 + 10 + 30 = 164px does not fit
    // 160px, though the line's 12 characters would fit 16 columns.
    // Act
    const html = renderTreeHtml(graph([ROOT, { parent: 0, label: "1.1", text: "WWW aaa" }]), identity, pxMeasure(160));
    // Assert — 1.1's two lines (the root's text holds its boxed emoji, no plain run).
    expect(textsOf(html, "mp-content")).toEqual(["WWW", "aaa"]);
  });

  it("carries each line's label start and text end in the measure's unit", () => {
    // Act
    const html = renderTreeHtml(graph([ROOT, { parent: 0, label: "1.1", text: "WWW aaa" }]), identity, pxMeasure(160));
    // Assert — the root: no rails, "1 " 20px, "🎯 Root" 70px.
    expect(edges(html)).toEqual([
      ["1", "0px", "90px"],
      ["1.1", "24px", "124px"],
      ["1.1", null, "94px"],
    ]);
  });

  it("draws a wrap line's label pad exactly as wide as its head line's label", () => {
    // Act
    const html = renderTreeHtml(graph([ROOT, { parent: 0, label: "1.1", text: "WWW aaa" }, { parent: 1, label: "1.1.1", text: "x" }, { parent: 0, label: "1.2", text: "y" }]), identity, pxMeasure(160));
    // Assert — "1.1 " is 40px; the pad holds 1.1's held-open child rule.
    expect(html).toContain(`<span class="${TREE_LABEL_PAD_CLASS} mp-label-pad-ruled" style="width: 40px">│   </span>`);
  });

  it("sets only the connectors in the rail element", () => {
    // Act
    const html = renderTreeHtml(graph([ROOT, { parent: 0, label: "1.1", text: "x" }]), identity, pxMeasure(160));
    // Assert
    expect(textsOf(html, TREE_RAILS_CLASS)).toEqual(["", "└── "]);
  });

  it("refuses a measure that answers the wrong number of widths, recording it through the canonical logger", async () => {
    // Arrange
    const capture = captureLogRecords();
    const short: TreeMeasure = { unit: "px", budget: 160, firstLineBudget: 160, basis: "short", reach: 1, widths: () => [10] };
    // Act
    expect(() => renderTreeHtml(graph([ROOT, { parent: 0, label: "1.1", text: "x" }]), identity, short)).toThrow(/metaprompt tree measure/);
    // Assert
    const record = await forwardedRecord(capture, "metaprompt-tree.measure");
    expect(record).toMatchObject({ level: { case: "error" }, context: { answered: 1 } });
  });
});

describe("renderTreeHtml fits the tree's first line to its first-line budget", () => {
  // Every text column is 10px and "1 " is 20px, so a root's text has the
  // budget less 20px: "aaa bbb" draws 70px, each further word 40px more.

  it("wraps the first line short, and every later line at the whole budget", () => {
    // Act — 80px of text on the first line, 140px on the rest.
    const html = renderTreeHtml(graph([{ label: "1", text: "aaa bbb ccc ddd eee fff ggg" }]), identity, pxMeasure(160, [], 100));
    // Assert
    expect(textsOf(html, "mp-content")).toEqual(["aaa bbb", "ccc ddd eee", "fff ggg"]);
  });

  it("narrows only the tree's first line, never a later node's head line", () => {
    // Act — 1.1's prefix is 64px, so its "aaa bbb ccc" (110px) fits only 160px.
    const html = renderTreeHtml(graph([{ label: "1", text: "x" }, { parent: 0, label: "1.1", text: "aaa bbb ccc" }]), identity, pxMeasure(174, [], 60));
    // Assert
    expect(textsOf(html, "mp-content")).toEqual(["x", "aaa bbb ccc"]);
  });

  it("gives the first line to a header, which is drawn as it arrived", () => {
    // Act — the root's "aaa bbb ccc" (110px) would break at 80px.
    const html = renderTreeHtml(graph([{ label: "1", text: "aaa bbb ccc" }], "Response"), identity, pxMeasure(160, [], 100));
    // Assert
    expect(textsOf(html, "mp-content")).toEqual(["Response", "aaa bbb ccc"]);
  });

  it("starts a first word too wide for the first line, but not for a whole one, on the second line", () => {
    // Act — "WWWWW" draws 100px: past the first line's 80px, inside the rest's 140px.
    const html = renderTreeHtml(graph([{ label: "1", text: "WWWWW aaa" }]), identity, pxMeasure(160, [], 100));
    // Assert
    expect(textsOf(html, "mp-content")).toEqual(["", "WWWWW aaa"]);
  });

  it("reports no overflow for a first word that fits a whole line", () => {
    // Arrange
    const issues: string[] = [];
    // Act
    renderTreeHtml(graph([{ label: "1", text: "WWWWW aaa" }]), identity, pxMeasure(160, [], 100), (message) => issues.push(renderMessage(message)));
    // Assert
    expect(issues).toEqual([]);
  });

  it("draws the tree unwrapped, and says so, when its first line's room is taken by the label", () => {
    // Arrange
    const issues: Record<string, unknown>[] = [];
    // Act — "1 " alone is 20px, past the first line's 15px.
    const html = renderTreeHtml(graph([{ label: "1", text: "aaa bbb ccc ddd" }]), identity, pxMeasure(160, [], 15), (_m, context) => issues.push(context));
    // Assert
    expect([textsOf(html, "mp-content"), issues.map((c) => c.operation)]).toEqual([
      ["aaa bbb ccc ddd"],
      ["feed.cards.response.tree-unwrappable"],
    ]);
  });

  it.each([
    ["wider than the budget", 161],
    ["zero", 0],
    ["not a whole number", 99.5],
  ])("refuses a first-line budget %s", (_name, first) => {
    // Act + Assert
    expect(() => renderTreeHtml(graph([{ label: "1", text: "x" }]), identity, pxMeasure(160, [], first))).toThrow(RangeError);
  });

  it("records a refused first-line budget through the canonical logger", async () => {
    // Arrange
    const capture = captureLogRecords();
    // Act
    expect(() => renderTreeHtml(graph([{ label: "1", text: "x" }]), identity, pxMeasure(160, [], 200))).toThrow(/first-line budget/);
    // Assert
    const record = await forwardedRecord(capture, "metaprompt-tree.invalid-first-line-width");
    expect(record).toMatchObject({ level: { case: "error" }, context: { width: 160, first_width: 200, unit: "px" } });
  });
});

describe("cssLength", () => {
  it.each([
    [4, "ch", "4ch"],
    [88.5, "px", "88.5px"],
    [0, "px", "0px"],
  ] as const)("spells %s in %s as %s", (n, unit, want) => {
    // Act + Assert
    expect(cssLength(n, unit)).toBe(want);
  });
});

describe("textWidth", () => {
  it.each([
    { name: "plain ascii is its length", text: "abc def", want: 7 },
    { name: "latin letters past ascii are one column each", text: "caf\u00e9", want: 4 },
    { name: "a soft hyphen takes no column", text: "a\u00adb", want: 2 },
    { name: "a combining mark takes no column", text: "e\u0301", want: 1 },
    { name: "a wide character takes two", text: "\u6f22", want: 2 },
    { name: "an emoji selector widens the character before it", text: "\u270f\ufe0f", want: 2 },
  ])("$name", ({ text, want }) => {
    // Act + Assert
    expect(textWidth(text)).toBe(want);
  });
});

describe("citedLabels", () => {
  it.each([
    { name: "a parenthesized citation's labels", html: "see (1.2, 3)", want: ["1.2", "3"] },
    { name: "a bare dotted label", html: "see 2.1 here", want: ["2.1"] },
    { name: "nothing for a label in code", html: "<code>(1.2)</code>", want: [] },
    { name: "each label once", html: "(1.2) and (1.2)", want: ["1.2"] },
  ])("answers $name", ({ html, want }) => {
    // Act + Assert
    expect(citedLabels(html)).toEqual(want);
  });
});

/** The tree every kept-layout case draws first: a root over a branch, whose text cites a node not there yet. */
const KEPT: NodeSpec[] = [
  { label: "1", text: "the root of it" },
  { parent: 0, label: "1.1", text: "a branch citing (1.2) and running on past one line of it" },
];

describe("a tree drawn again over the layouts it kept", () => {
  /** What one draw of a kept tree is given. */
  interface Draw {
    readonly nodes?: NodeSpec[];
    readonly measure?: TreeMeasure;
    readonly options?: TreeRenderOptions;
    readonly inline?: (escaped: string) => string;
  }

  const draw = (layouts: TreeLayouts, { nodes = KEPT, measure = pxMeasure(300), options, inline: pass = identity }: Draw = {}) =>
    drawTreeRows(graph(nodes), pass, measure, undefined, options, layouts);

  /** A measure drawing every piece twice as wide as `pxMeasure`, and saying so. */
  const wider = (): TreeMeasure => {
    const base = pxMeasure(300);
    return { ...base, basis: "twice", widths: (items) => base.widths(items).map((px) => px * 2) };
  };

  it("answers the very rows it kept when nothing changed", () => {
    // Arrange
    const layouts = new TreeLayouts();
    const first = draw(layouts);
    // Act
    const again = draw(layouts);
    // Assert
    expect(again.every((row, i) => row === first[i])).toBe(true);
  });

  it("draws no unchanged text inline again", () => {
    // Arrange
    const layouts = new TreeLayouts();
    const pass = vi.fn(identity);
    draw(layouts, { inline: pass });
    pass.mockClear();
    // Act
    draw(layouts, { inline: pass, nodes: [...KEPT, { parent: 0, label: "1.2", text: "new" }] });
    // Assert
    expect(pass.mock.calls).toEqual([["new"]]);
  });

  it("measures no word of a row it kept", () => {
    // Arrange
    const layouts = new TreeLayouts();
    draw(layouts);
    const calls: TreeMeasureItem[][] = [];
    // Act
    draw(layouts, { measure: pxMeasure(300, calls) });
    // Assert — the space, the rails and the labels, which every row's place is read from.
    expect(calls.flat().map((i) => i.html)).toEqual([" ", "", "1 ", "\u2514\u2500\u2500 ", "1.1 "]);
  });

  it.each<{ name: string; next: Draw }>([
    { name: "a branch's text", next: { nodes: [KEPT[0], { ...KEPT[1], text: "other words" }] } },
    { name: "a branch's label", next: { nodes: [KEPT[0], { ...KEPT[1], label: "1.7" }] } },
    { name: "a branch's rails, and the citation of a later node", next: { nodes: [...KEPT, { parent: 0, label: "1.2", text: "cited" }] } },
    { name: "whether a branch has children", next: { nodes: [...KEPT, { parent: 1, label: "1.1.1", text: "child" }] } },
    { name: "the root's place, a header before it", next: { nodes: [{ label: "0", text: "ahead" }, { label: "1", text: "the root of it" }] } },
    { name: "the budget", next: { measure: pxMeasure(200) } },
    { name: "the first line's budget", next: { measure: pxMeasure(300, [], 100) } },
    { name: "the measured widths", next: { measure: wider() } },
    { name: "a budget too narrow to wrap", next: { measure: pxMeasure(30) } },
    { name: "the unit", next: { measure: columnMeasure(300) } },
    { name: "a node's decoration", next: { options: { decorate: (i) => (i === 1 ? { lineClass: "lit" } : undefined) } } },
    { name: "the inline pass", next: { inline: (s) => `<b>${s}</b>` } },
  ])("draws as a fresh draw does once $name changed", ({ next }) => {
    // Arrange
    const layouts = new TreeLayouts();
    draw(layouts);
    // Act
    const kept = rowsHtml(draw(layouts, next));
    // Assert
    expect(kept).toBe(rowsHtml(draw(new TreeLayouts(), next)));
  });

  it("fits a root again to the whole budget once a header is drawn before it", () => {
    // Arrange — the opening line alone has 100px.
    const layouts = new TreeLayouts();
    const measure = pxMeasure(300, [], 100);
    const alone = rowsHtml(draw(layouts, { measure, nodes: [KEPT[0]] }));
    const headed: Draw = { measure, nodes: [{ label: "0", text: "ahead" }, KEPT[0]] };
    // Act
    const kept = rowsHtml(draw(layouts, headed));
    // Assert
    expect([kept === rowsHtml(draw(new TreeLayouts(), headed)), kept.includes(alone)]).toEqual([true, false]);
  });

  it("draws a code block again when its run control is offered", () => {
    // Arrange
    const layouts = new TreeLayouts();
    const coded = graph(KEPT);
    coded.nodes[1].code.push(create(ProseTreeCodeSchema, { language: "bash", body: "ls" }));
    const of = (runControl: boolean, on: TreeLayouts): string =>
      rowsHtml(drawTreeRows(coded, identity, pxMeasure(300), undefined, { code: { runControl } }, on));
    of(false, layouts);
    // Act
    const offered = of(true, layouts);
    // Assert
    expect([offered === of(true, new TreeLayouts()), offered === of(false, new TreeLayouts())]).toEqual([true, false]);
  });

  it("says each row's elements as many as its HTML holds lines", () => {
    // Act
    const rows = draw(new TreeLayouts());
    // Assert
    expect(rows.map((row) => row.nodes)).toEqual(rows.map((row) => row.html.split('<div class="mp-line').length - 1));
  });

  it("reports a word no line holds on a draw that laid nothing out", () => {
    // Arrange — each "W" is 20px, and 1.1's 64px prefix leaves 10px.
    const layouts = new TreeLayouts();
    const nodes = [{ label: "1", text: "x" }, { parent: 0, label: "1.1", text: "W" }];
    const issues: unknown[] = [];
    const run = (): unknown => drawTreeRows(graph(nodes), identity, pxMeasure(74), (_message, context) => issues.push(context.overflows), {}, layouts);
    run();
    // Act
    run();
    // Assert
    expect(issues).toEqual([1, 1]);
  });

  it("keeps only the pieces of the rows the last draw drew", () => {
    // Arrange
    const layouts = new TreeLayouts();
    draw(layouts);
    // Act
    draw(layouts, { nodes: [{ label: "1", text: "alone" }] });
    // Assert
    expect(layouts.pieces().sort()).toEqual(
      [" ", "1 ", "alone"].map((html) => pieceKey({ kind: "text", html })).concat(pieceKey({ kind: "rails", html: "" })).sort(),
    );
  });
});
