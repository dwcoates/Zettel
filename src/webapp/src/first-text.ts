/**
 * first-text — THE LAST LEG OF A TURN'S FIRST ANSWER: from the shim receiving
 * the turn's first response text to this page drawing it.
 *
 * `first_text_drawn` (src/proto/vocab/latencies.json) starts in the shim, when the
 * fragment reaches it from the vendor, and ends here. The instant travels with
 * the text: the daemon puts it on the one row push that first carries the text
 * (`WatchFeedResponse.first_text`), so nothing has to be paired. Both ends are
 * the host's wall clock (wall-latency.ts).
 *
 * A PAGE NOBODY SEES MEASURES NOTHING: a hidden web view is throttled, so its
 * draw says nothing about what a reader waited. A text that arrived while the
 * page was hidden and is drawn once it shows is the same, so the page must have
 * been seen from the receipt to the draw. History measures nothing by
 * construction, since only the live push carries the instant.
 */
import { ReportedLatencyKind } from "../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import { createLogger } from "./log.js";
import type { Presence } from "./presence.js";
import { recordWallLatency, type RecordLatency } from "./wall-latency.js";

const log = createLogger("webapp.first-text");

/** The page's first-text timing. */
export interface FirstTextTiming {
  /** The page drew a first text the shim received at RECEIVEDATMS. */
  readonly drawn: (receivedAtMs: number) => void;
  /** Stop following the page's presence. */
  readonly dispose: () => void;
}

/** Time first texts received and drawn while PRESENCE says the page is seen, on WALLNOW. */
export function createFirstTextTiming(
  presence: Pick<Presence, "seen" | "onChange">,
  wallNow: () => number,
  record: RecordLatency,
): FirstTextTiming {
  // When the page last came to be seen; null while it is not. A page seen from
  // its start has been seen for longer than any text it is handed.
  let seenSinceMs: number | null = presence.seen() ? Number.NEGATIVE_INFINITY : null;
  const stop = presence.onChange((seen) => {
    if (!seen) seenSinceMs = null;
    else seenSinceMs ??= wallNow();
  });
  return {
    drawn(receivedAtMs) {
      if (seenSinceMs === null || receivedAtMs < seenSinceMs) {
        log.debug("drew a turn's first text on a page nobody saw since it was received, so it is not timed", {
          operation: "latency.first-text-unseen",
          context: { received_at_ms: receivedAtMs, seen_since_ms: seenSinceMs },
        });
        return;
      }
      const drawnAtMs = wallNow();
      log.debug("timed a turn's first text", {
        operation: "latency.first-text",
        context: { seconds: (drawnAtMs - receivedAtMs) / 1000 },
      });
      recordWallLatency(ReportedLatencyKind.FIRST_TEXT_DRAWN, receivedAtMs, drawnAtMs, record);
    },
    dispose: stop,
  };
}

let installed: FirstTextTiming | undefined;

/** Make TIMING the page's first-text timing; answers what takes it down. */
export function installFirstTextTiming(timing: FirstTextTiming): () => void {
  installed = timing;
  return () => {
    timing.dispose();
    if (installed === timing) installed = undefined;
  };
}

/**
 * The feed drew the row push carrying a turn's first text, which the shim
 * received at RECEIVEDATMS. A page with no timing installed (a test mounting
 * the feed alone) times nothing.
 */
export function firstTextDrawn(receivedAtMs: number): void {
  installed?.drawn(receivedAtMs);
}
