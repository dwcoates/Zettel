/**
 * page-start — THE PAGE'S OWN START, noted in the work ledger by phase, and
 * whether it was still under way at some instant.
 *
 * The boot (main.ts) runs in long synchronous parts between its waits, and no
 * function a stall could name runs around them. So the boot says which phase
 * it is in: everything it runs outside a piece of its own is charged to that
 * phase (`boot` in work-ledger.ts) until it enters the next or steps out to
 * wait. The start is over when the page's conversation is first drawn.
 */
import { pageWork, type WorkLedger } from "./work-ledger.js";

/** The boot's phases, in the order it runs them. */
export type PageStartPhase =
  /**
   * The address, the transport, the logger and the shell. No stall's record
   * names it: the stall probes stand only from the next phase on.
   */
  | "runtime"
  /** The host's connection, the topbar, the app's context and its watchers. */
  | "context"
  /** Every component mounted after the adoption. */
  | "mount";

/** The page's start. */
export interface PageStart {
  /** The boot begins PHASE, ending the one it was in. */
  enter(phase: PageStartPhase): void;
  /** The boot steps out: it waits, or it is over. */
  leave(): void;
  /** The page's conversation is drawn: the start is over. */
  finish(): void;
  /** Whether the start was still under way at AT (monotonic ms). */
  under(at: number): boolean;
}

/** A start under way until it is finished, noting its phases in LEDGER. */
export function createPageStart(
  ledger: WorkLedger = pageWork,
  now: () => number = () => performance.now(),
): PageStart {
  let piece: number | null = null;
  let finishedAt: number | null = null;
  const leave = (): void => {
    if (piece === null) return;
    ledger.settle(piece);
    piece = null;
  };
  return {
    enter(phase) {
      leave();
      piece = ledger.stand(ledger.causeOf("boot", phase));
    },
    leave,
    finish() {
      finishedAt ??= now();
    },
    under: (at) => finishedAt === null || at < finishedAt,
  };
}
