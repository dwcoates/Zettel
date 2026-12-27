/**
 * The page module of the standing-line suite (line-stands.webkit.test.ts): two
 * thinking bubbles take the same arriving text, one kept by its own observers
 * and one measured afresh after every push, and the page answers where they
 * ever drew their collapsed line differently.
 */
import { installPageLogger } from "./page-log";
import { ELLIPSIS_CAP_LINES, ELLIPSIS_THREE_CAP_LINES, drawBubble } from "../../src/bubble/draw.js";
import { markdownSlot, unparsedProse } from "../../src/bubble/body.js";
import { BUBBLE_MORE_ELLIPSIS, refreshHasMore } from "../../src/feed/bubble-more.js";
import { takeLineTally } from "../../src/feed/line-stands.js";

installPageLogger("line-stands", "info");

/** What a set of texts' pushes came to. */
export interface Streamed {
  /** Per text, the pushes after which the kept bubble's line was not the measured one's. */
  differed: Record<string, { push: string; kept: string; measured: string }[]>;
  /** How many changes of a line were measured by the observers of either bubble, and how many left it standing. */
  measured: number;
  stood: number;
  /** The most lines each text's kept bubble showed after any push. */
  lines: Record<string, number>;
}

/** How a set of texts is streamed. */
export interface StreamOptions {
  /** How many characters each push adds. */
  step: number;
  kind: "thinking" | "interim";
  /** The feed's width in px once half the pushes are in; unchanged when omitted. */
  narrowedTo?: number;
}

/** Draw TEXT over PREVIOUS as a KIND bubble. */
function draw(text: string, kind: StreamOptions["kind"], previous: HTMLElement | undefined): HTMLElement {
  return drawBubble(
    {
      role: "response",
      variant: kind === "thinking" ? "thinking" : "response",
      hooks: ["assistant", kind === "thinking" ? "thinking-bubble" : "interim-response"],
      content: [markdownSlot("response-prose", unparsedProse(text))],
      capLines: kind === "thinking" ? ELLIPSIS_THREE_CAP_LINES : ELLIPSIS_CAP_LINES,
      more: BUBBLE_MORE_ELLIPSIS,
    },
    previous,
  ).bubble;
}

function boxOf(bubble: HTMLElement): HTMLElement {
  const box = bubble.querySelector<HTMLElement>(".bubble-scroll");
  if (box === null) throw new Error("a drawn thinking bubble has no box");
  return box;
}

/** How BUBBLE's collapsed line is drawn: its box's classes and width, and its body's. */
function drawnLine(bubble: HTMLElement): string {
  const box = boxOf(bubble);
  const body = box.querySelector<HTMLElement>(".bubble-body");
  return JSON.stringify([
    box.className,
    box.getAttribute("style") ?? "",
    body?.getAttribute("style") ?? "",
    box.getBoundingClientRect().width,
    bubble.getBoundingClientRect().height,
  ]);
}

/** How many lines of text BUBBLE's collapsed body stands at. */
function shownLines(bubble: HTMLElement): number {
  const body = boxOf(bubble).querySelector<HTMLElement>(".bubble-body");
  if (body === null) throw new Error("a drawn bubble has no body");
  return Math.round(body.clientHeight / parseFloat(getComputedStyle(body).lineHeight));
}

/** Let the observers' callbacks of the last push run. */
async function settled(): Promise<void> {
  for (let i = 0; i < 2; i++) await new Promise((resolve) => requestAnimationFrame(resolve));
}

/** Push every prefix of each of TEXTS, all of them side by side, into its two bubbles. */
export async function stream(texts: Record<string, string>, { step, kind, narrowedTo }: StreamOptions): Promise<Streamed> {
  const feed = document.getElementById("feed");
  if (feed === null) throw new Error("the page's shell did not mount");
  feed.replaceChildren();
  feed.style.width = "";
  const pairs = Object.entries(texts).map(([name, text]) => {
    const rows = ["kept", "measured"].map(() => {
      const row = document.createElement("article");
      row.className = "feed-item";
      feed.append(row);
      return { row, bubble: undefined as HTMLElement | undefined };
    });
    return { name, text, kept: rows[0], measured: rows[1] };
  });
  const out: Streamed = { differed: Object.fromEntries(pairs.map(({ name }) => [name, []])), measured: 0, stood: 0, lines: {} };
  takeLineTally(document);
  const longest = Math.max(...pairs.map(({ text }) => text.length));
  for (let length = step; length < longest + step; length += step) {
    if (narrowedTo !== undefined && length > longest / 2) feed.style.width = `${narrowedTo}px`;
    const drawn = pairs.map(({ name, text, ...rows }) => {
      const push = text.slice(0, length);
      const [kept, measured] = [rows.kept, rows.measured].map((side) => {
        const bubble = draw(push, kind, side.bubble);
        side.bubble = bubble;
        if (!bubble.isConnected) side.row.append(bubble);
        return bubble;
      });
      return { name, push, kept, measured };
    });
    await settled();
    for (const { measured } of drawn) refreshHasMore(boxOf(measured));
    await settled();
    for (const { name, push, kept, measured } of drawn) {
      const [a, b] = [drawnLine(kept), drawnLine(measured)];
      if (a !== b) out.differed[name].push({ push, kept: a, measured: b });
      out.lines[name] = Math.max(out.lines[name] ?? 0, shownLines(kept));
    }
  }
  const tally = takeLineTally(document);
  return { ...out, ...tally };
}
