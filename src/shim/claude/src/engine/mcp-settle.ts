/**
 * engine/mcp-settle.ts — hold a resumed session's start until its MCP servers
 * have stopped connecting.
 *
 * WHY: the vendor renders every historic `deferred_tools_delta` announcement
 * from the tool definitions connected AT THE REQUEST. A request that leaves
 * while a server is still `pending` (the claude.ai connectors take seconds to
 * connect) renders each past announcement of that server's tools differently
 * (no `tool_addition` blocks, "available again" prose), so the prefix changes
 * at the first such message and everything after it is a cold cache write.
 * Measured 2026-12-01: a fork's first request left 17 s before its two
 * claude.ai connectors connected, changed 2 of 541 history messages, and read
 * 41,707 tokens while writing 373,148.
 *
 * The start's answer precedes every send, so settling here makes that race
 * structurally impossible: no prompt can reach a vendor whose servers are
 * still connecting, except when the bound fires, which is stated at ERROR.
 */
import { bindLog } from "../log.js";
import type { McpServerStatusLike } from "../sdk/types.js";

const LOGGER = bindLog("shim.engine.mcp-settle", { component: "shim-engine-mcp-settle", operation: "shim.engine.mcp_settle" });

/**
 * The longest a start waits for pending servers: 2.4 times the 17 s the
 * slowest measured connect took (the claude.ai connectors of the fork
 * `ceetriage-go-to-flow`, 2026-12-01 01:21:15 to 01:21:32 UTC).
 */
export const MCP_SETTLE_BOUND_MS = 40_000;

/**
 * THE STATUS IS POLLED BECAUSE THE VENDOR SENDS NO SIGNAL (Agent SDK 0.3.x,
 * read 2026-12-23): no `SDKMessage` states a server's connection, and
 * `system:init` lists the servers once, with the first turn, which is what the
 * wait holds back.
 *
 * The least time between two reads. A read costs the vendor about 2 ms (the
 * median start's two reads took 5 ms together, 227 starts of 2026-12-22 and
 * 23), so reading this often is under a tenth of its time. The 500 ms it
 * replaces was the whole wait of 19 of the 20 starts that found a server pending.
 */
export const MCP_SETTLE_POLL_MS = 25;

/**
 * The most time between two reads, so one slow answer (a loaded host, right
 * after the vendor went live) never costs the start more than this.
 */
export const MCP_SETTLE_POLL_MAX_MS = 250;

/**
 * How long to wait after a read that took READ_MS, WAITED_MS into the wait:
 * ten times the read, so a slow vendor is not kept busy answering, or a
 * twentieth of the wait, so a long one reads less often, within the two limits.
 */
export function settlePollMs(readMs: number, waitedMs: number): number {
  return Math.min(MCP_SETTLE_POLL_MAX_MS, Math.max(MCP_SETTLE_POLL_MS, Math.ceil(Math.max(10 * readMs, waitedMs / 20))));
}

/** What the wait needs that it does not own. */
export interface McpSettleDeps {
  /** `query.mcpServerStatus()`. */
  readonly read: () => Promise<McpServerStatusLike[]>;
  /** Resolves after MS; injected so a suite never waits on a clock. */
  readonly sleep: (ms: number) => Promise<void>;
  readonly nowMs: () => number;
  readonly boundMs?: number;
}

/** What became of one wait. THE KIND IS THE OUTCOME. */
export type McpSettleOutcome =
  | { readonly kind: "settled"; readonly waitedMs: number; readonly polls: number }
  | { readonly kind: "bound_exceeded"; readonly waitedMs: number; readonly polls: number; readonly pending: readonly string[] }
  | { readonly kind: "read_failed"; readonly waitedMs: number; readonly cause: string };

/** The names of the servers still connecting. */
export function pendingServers(statuses: readonly McpServerStatusLike[]): string[] {
  return statuses.filter((status) => status.status === "pending").map((status) => status.name);
}

/**
 * Wait until no server is `pending`, re-reading the status ({@link settlePollMs}). A read
 * that fails ends the wait as `read_failed`; the probe that states MCP health
 * reports that same failure as its own fault, so this records the outcome and
 * does not duplicate the fault.
 */
export async function awaitMcpSettled(deps: McpSettleDeps): Promise<McpSettleOutcome> {
  const boundMs = deps.boundMs ?? MCP_SETTLE_BOUND_MS;
  const beganMs = deps.nowMs();
  let polls = 0;
  for (;;) {
    let pending: string[];
    const readFrom = deps.nowMs();
    try {
      pending = pendingServers(await deps.read());
    } catch (err) {
      const cause = err instanceof Error ? err.message : String(err);
      LOGGER.error({ polls, cause, waited_ms: deps.nowMs() - beganMs }, "reading the MCP servers' status to wait for pending ones failed");
      return { kind: "read_failed", waitedMs: deps.nowMs() - beganMs, cause };
    }
    polls += 1;
    const waitedMs = deps.nowMs() - beganMs;
    if (pending.length === 0) {
      if (polls > 1) LOGGER.info({ waited_ms: waitedMs, polls }, "the MCP servers finished connecting");
      return { kind: "settled", waitedMs, polls };
    }
    if (waitedMs >= boundMs) {
      LOGGER.error(
        { waited_ms: waitedMs, bound_ms: boundMs, expected_ms: 17_000, polls, pending: pending.join(","), cause: "the servers did not finish connecting within the bound" },
        "MCP servers were still pending at the bound; the first request will leave with them unconnected and may miss the prompt cache",
      );
      return { kind: "bound_exceeded", waitedMs, polls, pending };
    }
    // NEVER PAST THE BOUND: the last read is made as it falls due.
    await deps.sleep(Math.min(settlePollMs(deps.nowMs() - readFrom, waitedMs), boundMs - waitedMs));
  }
}
