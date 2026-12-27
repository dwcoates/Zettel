/**
 * stream-cost — HOW MUCH MAIN-THREAD WORK EACH OF THIS PAGE'S STREAMS COSTS,
 * and how big each component's drawing is, one record per window.
 *
 * Every workspace page in the webhost shares one WebKit process and one main
 * thread, so the work one page does on a push delays every other page. Which
 * component that work belongs to (the sidebar, the topbar, the footer, the
 * feed) decides whether keeping every page live is affordable, and the
 * process-wide CPU samples cannot split it. Every stream frame runs through
 * `watchStream`, which times its handling (the strict check and the
 * component's draw) and records it here; once a window, the page states the
 * totals per stream with each component's DOM size beside them, the nearest
 * thing to its memory the page can count.
 *
 * ONE RECORD PER WINDOW, AND NONE FOR AN IDLE ONE: a page whose streams carried
 * nothing in a window says nothing, except its first window, which always
 * records the page's DOM sizes.
 *
 * A PUSH IS COUNTED WHETHER OR NOT IT WAS DRAWN: once, when it is drawn or
 * when a newer state replaces it undrawn (feed/feed-delivery.ts). `pushes` is
 * both and `superseded` the second, so `pushes - superseded` is the draws, and
 * `ms` is what those cost. A push still waiting when its watch is cancelled is
 * neither, and in no total.
 *
 * THE SLOWEST PUSH SAYS WHAT IT WAS (`slowest`), on a stream that can tell
 * (`WatchStreamOptions.describe`): the kind of thing it carried and its size
 * on the wire, never a word of it. A maximum alone cannot say whether a long
 * response or a page's own work took the time.
 *
 * The decode of a frame happens in the transport, before `watchStream` sees
 * it, and is not in these totals.
 */
import { createLogger } from "./log.js";

const log = createLogger("webapp.stream-cost");

/** How long one window lasts. */
export const STREAM_COST_WINDOW_MS = 60_000;

/** The page regions whose DOM size is recorded, by component. */
export const STREAM_COST_REGIONS: Readonly<Record<string, string>> = Object.freeze({
  sidebar: "#ws-sidebar",
  topbar: "#topbar",
  feed: "#feed-scroll",
  footer: "#footer",
});

/** What the meter needs from its environment, injectable for tests. */
export interface StreamCostEnv {
  /** Monotonic milliseconds. */
  readonly now: () => number;
  /** Run FN every MS milliseconds; answers the stop. */
  readonly every: (fn: () => void, ms: number) => () => void;
  /** The element count of each component's region, and of the whole page. */
  readonly nodes: () => Record<string, number>;
  /**
   * How many changes of a collapsed line's box were measured, and how many
   * left the line standing and were not, since it was last asked:
   * a window with no record leaves its count to the next
   * (feed/line-stands.ts).
   */
  readonly lines: () => { measured: number; stood: number };
  /** Whether the webhost shows the page. */
  readonly presence: () => { shown: boolean };
}

/** What one push was, without any of its text. */
export interface PushShape {
  /** The kind of thing it carried, such as "activity.response". */
  readonly kind: string;
  /** Its size as the wire carries it. */
  readonly bytes: number;
}

/** The meter `watchStream` records into. */
export interface StreamCostMeter {
  /**
   * One frame of STREAM took MS of main-thread work. SHAPE says what it was,
   * and is asked only when the frame is its window's slowest so far.
   */
  record(stream: string, ms: number, shape?: () => PushShape): void;
  /** One frame of STREAM arrived and was replaced by a newer one, undrawn. */
  superseded(stream: string): void;
  /** State the window now and start the next. */
  flush(): void;
  /** Stop the window timer. */
  dispose(): void;
}

/** One stream's totals in a window. */
interface StreamTotals {
  /** Every push drawn or superseded. */
  pushes: number;
  /** The pushes a newer state replaced before they were drawn. */
  superseded: number;
  ms: number;
  max_ms: number;
  /** What the push that took `max_ms` was, where the stream can tell. */
  slowest?: PushShape;
}

/** Round MS to a tenth of a millisecond, for the record. */
function tenths(ms: number): number {
  return Math.round(ms * 10) / 10;
}

/** The element count of every region of DOC, and of the whole page. */
export function regionNodes(doc: Document): Record<string, number> {
  const counts: Record<string, number> = { page: doc.getElementsByTagName("*").length };
  for (const [component, selector] of Object.entries(STREAM_COST_REGIONS)) {
    counts[component] = doc.querySelector(selector)?.getElementsByTagName("*").length ?? 0;
  }
  return counts;
}

/** Meter this page's streams over ENV, stating one window every STREAM_COST_WINDOW_MS. */
export function createStreamCostMeter(env: StreamCostEnv): StreamCostMeter {
  let totals = new Map<string, StreamTotals>();
  let started = env.now();
  let first = true;

  const flush = (): void => {
    const at = env.now();
    const window = totals;
    totals = new Map();
    const wasFirst = first;
    first = false;
    const windowMs = at - started;
    started = at;
    if (window.size === 0 && !wasFirst) return;
    const streams: Record<string, StreamTotals> = {};
    let total = 0;
    for (const [name, t] of window) {
      streams[name] = { ...t, ms: tenths(t.ms), max_ms: tenths(t.max_ms) };
      total += t.ms;
    }
    log.info("the page's stream work over the last window", {
      operation: "page.stream-cost",
      context: {
        window_ms: Math.round(windowMs),
        total_ms: tenths(total),
        streams,
        lines: env.lines(),
        nodes: env.nodes(),
        ...env.presence(),
      },
    });
  };

  /** STREAM's totals in this window, begun at nothing. */
  const totalsOf = (stream: string): StreamTotals => {
    let t = totals.get(stream);
    if (t === undefined) {
      t = { pushes: 0, superseded: 0, ms: 0, max_ms: 0 };
      totals.set(stream, t);
    }
    return t;
  };

  const stop = env.every(flush, STREAM_COST_WINDOW_MS);

  return {
    record(stream, ms, shape) {
      const t = totalsOf(stream);
      t.pushes += 1;
      t.ms += ms;
      if (ms <= t.max_ms) return;
      t.max_ms = ms;
      if (shape !== undefined) t.slowest = shape();
    },
    superseded(stream) {
      const t = totalsOf(stream);
      t.pushes += 1;
      t.superseded += 1;
    },
    flush,
    dispose: stop,
  };
}
