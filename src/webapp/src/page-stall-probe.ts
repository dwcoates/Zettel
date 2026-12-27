/**
 * page-stall-probe — a workspace page's record of each stall of its own web
 * content process's main thread (`page.stall`), on its workspace's log.
 *
 * Each workspace page is a web view of its own, in a web content process of
 * its own (2026-12-14), so a page's stalls are its process's alone: the daemon
 * reads them against that page's own beat and names the page and its process's
 * footprint when they fall on WebKit's memory-pressure cycle
 * (src/daemon/internal/stallbeat). The probe is stall-probe.ts's.
 *
 * EACH RECORD SAYS WHAT HELD THE PAGE: the work the page's ledger timed inside
 * the blocked window, cause by cause, and the milliseconds it cannot account
 * for (stall-cause.ts), with whether the host showed the page and whether the
 * page was still starting when the block began.
 */
import { createLogger } from "./log.js";
import { pageSize } from "./page-size.js";
import { pagePresence, type Presence } from "./presence.js";
import { stallCause } from "./stall-cause.js";
import { workerHeartbeat, type Heartbeat } from "./stall-heartbeat.js";
import { installStallProbe } from "./stall-probe.js";
import { pageWork, type WorkLedger } from "./work-ledger.js";
import type { PageStart } from "./page-start.js";

const log = createLogger("webapp.page-stall-probe");

/** What the probe needs beyond the page, injectable for tests. */
export interface PageStallProbeEnv {
  readonly heartbeat: Heartbeat;
  /** Monotonic milliseconds, on LEDGER's clock. */
  readonly now: () => number;
  readonly ledger: Pick<WorkLedger, "attribute">;
  readonly presence: Pick<Presence, "shown">;
}

/** Probe the page DOC, whose start is START, for stalls of its own process; answers the stop. */
export function installPageStallProbe(
  doc: Document,
  start: Pick<PageStart, "under">,
  env: PageStallProbeEnv = {
    heartbeat: workerHeartbeat,
    now: () => performance.now(),
    ledger: pageWork,
    presence: pagePresence(),
  },
): () => void {
  return installStallProbe({ doc, now: env.now, heartbeat: env.heartbeat }, (late, { from, until }) => {
    const cause = stallCause(env.ledger.attribute(from, until));
    const { dom_nodes, feed_rows } = pageSize(doc);
    log.info("the page's web process's main thread was blocked {late}ms", {
      operation: "page.stall",
      context: {
        blocked_ms: late,
        dom_nodes,
        feed_rows,
        shown: env.presence.shown(),
        starting: start.under(from),
        ...cause,
      },
    }, { late });
  });
}
