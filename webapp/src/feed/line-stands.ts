/**
 * line-stands — WHETHER THE LINE A COLLAPSED BOX SHOWS IS THE ONE LAST MEASURED,
 * told from the text alone.
 *
 * A box collapsed to a few lines (a thinking bubble's three, an interim
 * response's one, a tool card's title) ends the last in `…`, and placing the `…` and fitting the box to the
 * line means laying the box out without them and reading the line back a
 * character at a time (bubble-more.ts, `refreshAllHasMore`). A thinking bubble's
 * line is full after its first few words, and every later push of the text
 * paid for that measuring again to arrive at the same line: two thirds of what
 * a push cost (WebKit, 2026-12-24: 4.1 of 6.1 ms).
 *
 * WHAT DECIDES THE LINE is everything up to the end of the first word past it.
 * That word did not fit, and while it and all before it read the same it still
 * does not, so the line ends where it ended. The text after it is on lines no
 * one sees. So the measurer remembers that much of the box's content
 * (`rememberLine`), its elements with their attributes included, and a change
 * that leaves it as it was leaves the line, the `…` and the width as they were
 * (`lineStands`).
 *
 * A LINE IS REMEMBERED ONLY WHEN THAT HOLDS, and is measured on every change as
 * before when it does not:
 *
 *   - the word past the line has ended (whitespace follows it): one still
 *     arriving can turn into markup and come out shorter;
 *   - nothing around the line is sized by the lines below it, as a table's
 *     columns are;
 *   - the box's own width does not wait on the lines below either: it is
 *     fitted to this line, or this line filled it and wrapped.
 *
 * The text itself is always drawn. Only the measuring is spared, so copying,
 * searching and opening the box never meet an older text than the newest.
 */
import { pageFontsArrived } from "../dom.js";
import { perDocument } from "../per-document.js";

/** The displays a line's own elements may have: none of them is sized by the content below the line. */
const PLAIN_DISPLAYS: ReadonlySet<string> = new Set(["block", "inline", "list-item", "flow-root"]);

/** What stood in a box when its line was measured. */
interface RememberedLine {
  /** How many of the box's characters decide the line. */
  readonly length: number;
  /** Those characters and the elements around them. */
  readonly content: string;
  /** What styles the box from outside its content. */
  readonly setting: string;
}

const remembered = new WeakMap<HTMLElement, RememberedLine>();

/** How many changes of a collapsed line's box asked for a measurement, which those of one frame share, and how many left the line standing. */
export interface LineTally {
  measured: number;
  stood: number;
}

const tallies = perDocument((): LineTally => ({ measured: 0, stood: 0 }));

/** DOC's tally since it was last taken, starting the next. */
export function takeLineTally(doc: Document): LineTally {
  const tally = tallies(doc);
  const taken = { ...tally };
  tally.measured = 0;
  tally.stood = 0;
  return taken;
}

/** What styles CLAMP's text from outside it: its bubble's kind, and the fonts the page has. */
function settingOf(clamp: HTMLElement): string {
  const bubble = clamp.closest<HTMLElement>(".bubble");
  return JSON.stringify([
    bubble?.className ?? "",
    bubble?.getAttribute("data-variant") ?? "",
    pageFontsArrived(clamp.ownerDocument),
  ]);
}

/** EL's own tag with its attributes. Written out rather than cloned, since a cloned image is loaded again. */
function tagOf(el: Element): string {
  return `<${el.tagName}${Array.from(el.attributes, ({ name, value }) => ` ${name}=${JSON.stringify(value)}`).join("")}>`;
}

/**
 * The first LENGTH characters of CLAMP's content with every element opened
 * before the last of them, or null when it holds fewer.
 */
function contentUpTo(clamp: HTMLElement, length: number): string | null {
  let content = "";
  let left = length;
  // Whether the content ended inside PARENT.
  const read = (parent: Element): boolean => {
    for (let node = parent.firstChild; node !== null; node = node.nextSibling) {
      if (node instanceof Text) {
        content += node.data.slice(0, left);
        left -= node.data.length;
        if (left <= 0) return true;
      } else if (node instanceof Element) {
        content += tagOf(node);
        if (read(node)) return true;
        content += "</>";
      }
    }
    return false;
  };
  return read(clamp) ? content : null;
}

/** The first word of CLAMP's text at or past its character FROM: the node it opens in, and where the space after it ends. */
function wordPast(clamp: HTMLElement, from: number): { readonly opens: Text; readonly end: number } | null {
  const texts = clamp.ownerDocument.createTreeWalker(clamp, NodeFilter.SHOW_TEXT);
  let opens: Text | null = null;
  let at = 0;
  for (let node = texts.nextNode() as Text | null; node !== null; at += node.data.length, node = texts.nextNode() as Text | null) {
    for (let i = Math.max(0, from - at); i < node.data.length; i++) {
      const space = /\s/u.test(node.data[i]);
      if (opens === null) {
        if (!space) opens = node;
      } else if (space) {
        return { opens, end: at + i + 1 };
      }
    }
  }
  return null;
}

/** The text node of CLAMP holding its character AT. */
function textAt(clamp: HTMLElement, at: number): Text | null {
  const texts = clamp.ownerDocument.createTreeWalker(clamp, NodeFilter.SHOW_TEXT);
  let left = at;
  for (let node = texts.nextNode() as Text | null; node !== null; node = texts.nextNode() as Text | null) {
    if (left < node.data.length) return node;
    left -= node.data.length;
  }
  return null;
}

/** The nearest element around NODE, CLAMP included, that is no part of a line. */
function blockAround(clamp: HTMLElement, node: Text, styleOf: (el: Element) => CSSStyleDeclaration): Element {
  let el = node.parentElement;
  while (el !== null && el !== clamp && styleOf(el).display === "inline") el = el.parentElement;
  return el ?? clamp;
}

/** Whether every element around NODE inside CLAMP is one the content below the line does not size. */
function plainlyLaid(clamp: HTMLElement, node: Text, styleOf: (el: Element) => CSSStyleDeclaration): boolean {
  for (let el = node.parentElement; el !== null && el !== clamp; el = el.parentElement) {
    if (!PLAIN_DISPLAYS.has(styleOf(el).display)) return false;
  }
  return true;
}

/**
 * Remember the line CLAMP shows, which holds the first SHOWN characters of its
 * text, when the text past it cannot move it (above). WIDTHSETTLED says the
 * box's width does not follow the lines below; otherwise the line must have
 * wrapped, which it does only in a box as wide as it can be.
 */
export function rememberLine(clamp: HTMLElement, shown: number, widthSettled: boolean): void {
  forgetLine(clamp);
  const view = clamp.ownerDocument.defaultView;
  if (view === null || shown === 0) return;
  const styleOf = (el: Element): CSSStyleDeclaration => view.getComputedStyle(el);
  const last = textAt(clamp, shown - 1);
  const word = wordPast(clamp, shown);
  if (last === null || word === null || !plainlyLaid(clamp, last, styleOf)) return;
  const content = contentUpTo(clamp, word.end);
  if (content === null) return;
  if (!widthSettled) {
    const block = blockAround(clamp, last, styleOf);
    const line = contentUpTo(clamp, shown) ?? "";
    const wrapped =
      block === blockAround(clamp, word.opens, styleOf) &&
      !styleOf(block).whiteSpace.startsWith("pre") &&
      !content.slice(line.length).includes("<BR");
    if (!wrapped) return;
  }
  remembered.set(clamp, { length: word.end, content, setting: settingOf(clamp) });
}

/** Forget CLAMP's line: it is not collapsed, or is about to be measured. */
export function forgetLine(clamp: HTMLElement): void {
  remembered.delete(clamp);
}

/** Whether CLAMP still shows the line it was last measured with, counted either way in the page's tally. */
export function lineStands(clamp: HTMLElement): boolean {
  const line = remembered.get(clamp);
  const stands =
    line !== undefined && line.content === contentUpTo(clamp, line.length) && line.setting === settingOf(clamp);
  const tally = tallies(clamp.ownerDocument);
  if (stands) tally.stood += 1;
  else tally.measured += 1;
  return stands;
}
