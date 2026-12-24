/**
 * first-text — THE LAST LEG OF A TURN'S FIRST ANSWER: from the shim receiving
 * the turn's first response text to this page drawing it.
 *
 * `first_text_drawn` (proto/vocab/latencies.json) starts in the shim, when the
 * fragment reaches it from the vendor, and ends here. The instant travels with
 * the text: the daemon puts it on the one row push that first carries the text
 * (`WatchFeedResponse.first_text`), so nothing has to be paired. Both ends are
 * the host's wall clock (wall-latency.ts).
 *
 * A PAGE NOBODY SEES MEASURES NOTHING: a hidden web view is throttled, so its
 * draw says nothing about what a reader waited. History measures nothing by
 * construction, since only the live push carries the instant.
 */
import { ReportedLatencyKind } from "../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import { createLogger } from "./log.js";
import type { Presence } from "./presence.js";
import { recordWallLatency, type RecordLatency } from "./wall-latency.js";

const log = createLogger("webapp.first-text");

/** The page's first-text timing: told when it drew a text received at RECEIVEDATMS. */
export type FirstTextTiming = (receivedAtMs: number) => void;

/** Time first texts drawn while PRESENCE says the page is seen, on WALLNOW. */
export function createFirstTextTiming(
  presence: Pick<Presence, "seen">,
  wallNow: () => number,
  record: RecordLatency,
): FirstTextTiming {
  return (receivedAtMs) => {
    if (!presence.seen()) {
      log.debug("drew a turn's first text on a page nobody sees, so it is not timed", {
        operation: "latency.first-text-unseen",
        context: { received_at_ms: receivedAtMs },
      });
      return;
    }
    const drawnAtMs = wallNow();
    log.debug("timed a turn's first text", {
      operation: "latency.first-text",
      context: { seconds: (drawnAtMs - receivedAtMs) / 1000 },
    });
    recordWallLatency(ReportedLatencyKind.FIRST_TEXT_DRAWN, receivedAtMs, drawnAtMs, record);
  };
}

let installed: FirstTextTiming | undefined;

/** Make TIMING the page's first-text timing; answers the uninstall. */
export function installFirstTextTiming(timing: FirstTextTiming): () => void {
  installed = timing;
  return () => {
    if (installed === timing) installed = undefined;
  };
}

/**
 * The feed drew the row push carrying a turn's first text, which the shim
 * received at RECEIVEDATMS. A page with no timing installed (a test mounting
 * the feed alone) times nothing.
 */
export function firstTextDrawn(receivedAtMs: number): void {
  installed?.(receivedAtMs);
}
