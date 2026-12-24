/**
 * THE PAGE THE WEBKIT STALL-CAUSE TEST DRIVES (stall-cause.webkit.test.ts).
 *
 * Bundled by that test and run in headless WebKit over the real stylesheet:
 * the real work ledger, render probe, worker heartbeat and stall probe, wired
 * as main.ts wires them. Only the work is made up: rows laid out in one frame,
 * and a stream frame that holds the main thread.
 */
import { bindLogContext, ForwardingLogger, setLogger } from "../../src/log.js";
import { pageFrame } from "../../src/frame.js";
import { installPageStallProbe } from "../../src/page-stall-probe.js";
import { createPageStart } from "../../src/page-start.js";
import { installRenderProbe } from "../../src/render-probe.js";
import { asWork, causeLabel, pageWork } from "../../src/work-ledger.js";
import { nextTask } from "../next-task.js";

/** What the ledger says of the engine's laying out one change. */
export interface Rendered {
  /** The cause charged longest from the change until the probe held it drawn. */
  readonly longest: string | null;
  /** What the ledger charged to rendering, and what to nothing. */
  readonly renderingMs: number;
  readonly unattributedMs: number;
  /** What the engine had still to lay out then, which reading a size forces. */
  readonly owedMs: number;
}

/** A `page.stall` record's cause, as the page wrote it. */
export interface StallRecord {
  readonly blocked_ms: number;
  readonly causes: readonly { cause: string; ms: number }[];
  readonly longest: { cause: string; ms: number } | null;
  readonly unattributed_ms: number;
  readonly starting: boolean;
}

/** What the test calls, on `window.stallCause`. */
export interface StallCausePage {
  /** Put ROWS new rows in the page from a frame's callback. */
  layOut(rows: number): Promise<Rendered>;
  /** Put ROWS new rows in the page from a stream's frame, outside every animation frame. */
  layOutFromAStream(rows: number): Promise<Rendered>;
  /** Hold the main thread MS at a time as a stream's frame, until the page records a stall. */
  block(ms: number): Promise<StallRecord>;
}

declare global {
  interface Window {
    stallCause: StallCausePage;
  }
}

/** Resolves once the page's next stall is recorded. */
let stallRecorded: ((record: StallRecord) => void) | null = null;

setLogger(
  new ForwardingLogger(
    () => Promise.resolve("accepted"),
    (_level, line) => {
      const { operation, context } = JSON.parse(line) as { operation: string; context: StallRecord };
      if (operation === "page.stall") stallRecorded?.(context);
    },
    {},
    "info",
  ),
);
bindLogContext({ connection_id: "webkit-stall-cause-page" });

const start = createPageStart();
installRenderProbe();
installPageStallProbe(document, start);
start.finish();

/** A box holding ROWS wrapped rows, costly to lay out. */
function rowsBox(rows: number): HTMLElement {
  const box = document.createElement("div");
  box.style.width = `${300 + Math.round(Math.random() * 100)}px`;
  for (let i = 0; i < rows; i++) {
    const row = document.createElement("p");
    row.textContent = `row ${i} of words that wrap over several lines `.repeat(6);
    box.append(row);
  }
  return box;
}

const layoutFrame = pageFrame("lay-out");

/** The first task the render probe charges to nothing: what it took for the rendering is over. */
async function renderingOver(): Promise<void> {
  do await nextTask();
  while (pageWork.standing() !== null);
}

/**
 * Have CHANGE put a box of ROWS rows in the page, and answer what the ledger
 * charged from then until the render probe held it drawn, and what the engine
 * had not laid out by then.
 */
function laidOut(rows: number, change: (put: () => void) => void): Promise<Rendered> {
  return new Promise((resolve) => {
    change(() => {
      const box = rowsBox(rows);
      document.body.append(box);
      const put = performance.now();
      // Once the probe says the rendering is over, whatever the layout still
      // owes is what the probe missed.
      queueMicrotask(() => {
        void renderingOver().then(() => {
          const answered = performance.now();
          const { causes, unattributedMs } = pageWork.attribute(put, answered);
          box.getBoundingClientRect();
          const owedMs = performance.now() - answered;
          box.remove();
          resolve({
            longest: causes.length === 0 ? null : causeLabel(causes[0]),
            renderingMs: causes.find(({ source }) => source === "rendering")?.ms ?? 0,
            unattributedMs,
            owedMs,
          });
        });
      });
    });
  });
}

window.stallCause = {
  layOut: (rows) => laidOut(rows, layoutFrame),
  layOutFromAStream: (rows) => laidOut(rows, (put) => asWork("stream", "WatchTest", put)()),
  block: async (ms) => {
    let recorded: StallRecord | null = null;
    stallRecorded = (record) => {
      recorded = record;
    };
    const hold = asWork("stream", "WatchTest", () => {
      const from = performance.now();
      while (performance.now() - from < ms);
    });
    while (recorded === null) {
      hold();
      await nextTask();
    }
    stallRecorded = null;
    return recorded;
  },
};
