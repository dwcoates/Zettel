/**
 * THE PAGE THE WEBKIT TAIL-FIRST TEST DRIVES (tail-first.webkit.test.ts).
 *
 * Bundled by that test into one script and run in headless WebKit, over the
 * REAL stylesheet, the REAL feed (its tail owner, its box observer, the page's
 * draw pace) and its real cards. Only the daemon is scripted: its newest page
 * holds `TURNS` turns, each with a run, a group, a nested row and a tree, so an
 * opening page is cut among all of them.
 *
 * WHAT IT MEASURES IS WHAT IS PAINTED: every sample is a painted frame's
 * (`paintedFrames`, painted-frames.ts), the frame the reader sees.
 */
import type { FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { mountFeed } from "../../src/feed/feed.js";
import { createRowRenderers } from "../../src/feed/row-renderers.js";
import {
  finalResponseRow,
  harness,
  openSuccess,
  page,
  responseRow,
  thinkingRow,
  tokenFor,
  toolCallRow,
  turnEndedRow,
  userPromptRow,
} from "../feed/harness.js";
import { countMeasuringPasses, type MeasuringPasses } from "./measuring-passes";
import { installPageLogger } from "./page-log";
import { paintedFrames } from "./painted-frames";

/** How many turns the page holds, and so how many rows. */
const TURNS = 6;

/** How many frames are sampled once every row stands: enough for whatever still moves to be seen. */
const FRAMES_AFTER = 10;

/** More frames than any opening takes, at one row a frame: past it, the rest is not coming. */
const FRAMES_AT_MOST = 400;

/** What one painted frame showed. */
export interface PaintedOpening {
  /** How many of the page's rows stood in it. */
  rows: number;
  /** The top of the row the reader is reading, down from the box's top, in CSS pixels. */
  readingTop: number;
  /** The top of the oldest row that stood, down from the box's top. */
  oldestTop: number;
}

/** One row as the settled feed draws it. */
export interface DrawnRow {
  id: string;
  /** Down from the feed's top, in CSS pixels. */
  top: number;
  height: number;
  /** What holds it: the feed's rows, a run, a group or a container's nest. */
  within: string;
  text: string;
}

/** What one opening painted, and what it left. */
export interface OpeningResult {
  /** How many rows the daemon's page holds. */
  page: number;
  /** Every frame painted from the first that shows a row. */
  frames: PaintedOpening[];
  /** The settled feed, row by row. */
  drawn: DrawnRow[];
  /** The settled feed's markup. */
  html: string;
  /** Where the settled view stands, and the farthest it could. */
  scrollTop: number;
  end: number;
  /** Every failure the page filed. */
  filed: string[];
  records: string[];
  /** How often the opening measured the feed's boxes. */
  measured: MeasuringPasses;
}

/** How the page is opened. */
export interface OpeningCase {
  /** Whether the page is placed whole, as one is in a feed with no height yet, rather than tail first. */
  whole: boolean;
  /** How far the reader scrolls up right after the first frame, in CSS pixels. */
  scrollUp: number;
}

declare global {
  interface Window {
    tailFirst: {
      /** Open the feed once, and sample it until it is still. */
      open(c: OpeningCase): Promise<OpeningResult>;
    };
  }
}

const written = installPageLogger("tail-first", "info");
const measured = countMeasuringPasses();
document.body.innerHTML = `
  <div id="main-col" style="height:100vh">
    <div id="feed-scroll" class="scroll-zone"><main id="feed"></main></div>
  </div>`;
const box = document.getElementById("feed-scroll") as HTMLElement;
const host = document.getElementById("feed") as HTMLElement;

/** A tree, which its bubble draws only once it stands in the document. */
const TREE = ["Response (✏️ changes made)", "", "1 🔧 Fixed it", "├── 1.1 Detail", "└── 1.2 More"].join("\n");

/** Turn N: a prompt, a long thought of one shown line, prose, a row nested in it, a group of three calls, a tree, and a run of two answers with its end. */
function turn(n: number): FeedRow[] {
  const id = (name: string): string => `t${n}-${name}`;
  const prose = `Turn ${n} reads the resolver and says **what** it found there. `.repeat(3 + (n % 3) * 4);
  return [
    userPromptRow(id("ask"), `Question ${n}`, id("turn")),
    thinkingRow(id("thought"), `Thought ${n}, about what the resolver does. `.repeat(40)),
    responseRow(id("prose"), prose, undefined, id("turn")),
    responseRow(id("nested"), "A row its container holds.", id("prose"), id("turn")),
    ...["a", "b", "c"].map((name) => toolCallRow(id(name), "returned", { turn: id("turn") })),
    responseRow(id("tree"), TREE, undefined, id("turn")),
    finalResponseRow(id("answer"), `${prose}\n\n- one\n- two`),
    finalResponseRow(id("more"), "And one thing more."),
    turnEndedRow(id("end"), id("turn"), "concluded", id("answer")),
  ];
}

const rowElements = (): HTMLElement[] => [...host.querySelectorAll<HTMLElement>("[data-feed-row]")];
const topIn = (el: HTMLElement): number => el.getBoundingClientRect().top - box.getBoundingClientRect().top;

/** The row the reader reads: the newest one whose top the view shows. */
function reading(): HTMLElement {
  const inView = rowElements().filter((el) => topIn(el) >= 0 && topIn(el) < box.clientHeight);
  const newest = inView.at(-1);
  if (newest === undefined) throw new Error("the view shows the top of no row");
  return newest;
}

window.tailFirst = {
  async open({ whole, scrollUp }) {
    const rows = Array.from({ length: TURNS }, (_, n) => turn(n)).flat();
    const h = harness({ openFeed: (req) => openSuccess(page(rows), tokenFor(req)) });
    if (whole) Object.defineProperty(box, "clientHeight", { configurable: true, get: () => 0 });
    mountFeed(host, h.ctx, {
      renderers: createRowRenderers(h.ctx),
      scrollBox: box,
    });
    const painted = paintedFrames();
    let read: HTMLElement | null = null;
    const sample = (): PaintedOpening | null => {
      const drawn = rowElements();
      if (drawn.length === 0) return null;
      // The rows stand, so the feed has its height back.
      Reflect.deleteProperty(box, "clientHeight");
      read ??= reading();
      return { rows: drawn.length, readingTop: topIn(read), oldestTop: topIn(drawn[0]) };
    };
    let openings: PaintedOpening[] = [];
    let after = 0;
    for (let i = 0; after < FRAMES_AFTER; i += 1) {
      if (i > FRAMES_AT_MOST) throw new Error(`only ${rowElements().length} of ${rows.length} rows stand after ${i} frames`);
      const frame = await painted(sample);
      if (frame === null) continue;
      openings.push(frame);
      if (frame.rows === rows.length) after += 1;
      if (openings.length === 1 && scrollUp > 0) {
        box.dispatchEvent(new WheelEvent("wheel", { deltaY: -scrollUp, bubbles: true }));
        box.scrollTop -= scrollUp;
        // What the reader reads is chosen again where they scrolled to, and the
        // scroll itself is no move of the view's own.
        read = null;
        openings = [frame, ...(await painted(() => [sample()])).filter((each) => each !== null)];
      }
    }
    const feedTop = host.getBoundingClientRect().top;
    return {
      page: rows.length,
      frames: openings,
      drawn: rowElements().map((el) => {
        const rect = el.getBoundingClientRect();
        return {
          id: el.getAttribute("data-feed-row") ?? "",
          top: rect.top - feedTop,
          height: rect.height,
          within: el.parentElement?.className ?? "",
          text: el.textContent ?? "",
        };
      }),
      html: host.innerHTML,
      scrollTop: box.scrollTop,
      end: box.scrollHeight - box.clientHeight,
      filed: h.sink.reported,
      records: written(),
      measured: measured(),
    };
  },
};
