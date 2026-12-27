/**
 * prompt-echo — HOW LONG A SUBMITTED PROMPT TOOK TO BE DRAWN.
 *
 * A prompt the person submits ends its wait at one of two draws in this page,
 * each a latency of its own in src/proto/vocab/latencies.json:
 *
 *   - `prompt_echo`: its user-prompt ROW, for a prompt that opened its turn at
 *     once. The daemon hands the start back as
 *     `WatchWebWorkspaceResponse.prompt_echo`;
 *   - `held_prompt_echo`: its CARD in the held section, for a prompt the queue
 *     held. The daemon hands the start back as
 *     `WatchWebWorkspaceResponse.held_prompt_echo`. Its row, drawn whenever its
 *     turn opens, is no part of either.
 *
 * Both start in Emacs, when the send command begins. Emacs stamps the instant
 * on the request, and the daemon keys it by the turn the prompt minted, which
 * is what the row and the card are stamped with.
 *
 * THE DRAW AND THE INSTANT TRAVEL DIFFERENT STREAMS, so either may arrive
 * first. Whichever comes first waits for the other under the turn; the pair
 * measures once, from the start to the FIRST draw, on the host's wall clock
 * (wall-latency.ts). A redraw measures nothing more.
 *
 * Both waits are bounded (`PROMPT_ECHO_MEMORY`): the page draws every prompt of
 * its history on boot, and an instant whose draw never comes (a prompt sent
 * into a subagent's feed) would otherwise wait forever. The oldest go first;
 * the latest prompt is the one being timed.
 */
import { ReportedLatencyKind } from "../../proto/gen/ts/zettel/v1/endpoint_report_latencies_pb";
import { createLogger } from "./log.js";
import { recordWallLatency, type RecordLatency } from "./wall-latency.js";

const log = createLogger("webapp.prompt-echo");

/** How many unpaired draws, and unpaired instants, are kept, per kind of draw. */
export const PROMPT_ECHO_MEMORY = 64;

/** The page's prompt echo timing. */
export interface PromptEcho {
  /** The daemon handed back when TURN's send command began, for its row's draw. */
  echoed(turn: string, submittedAtMs: number): void;
  /** The page drew the user-prompt row stamped with TURN. */
  drawn(turn: string): void;
  /** The daemon handed back when TURN's send command began, for its held card's draw. */
  heldEchoed(turn: string, submittedAtMs: number): void;
  /** The page drew the held card stamped with TURN. */
  heldDrawn(turn: string): void;
}

/** What one timed pair's record says. */
interface TimedPair {
  readonly [field: string]: string | number;
  readonly turn: string;
  /** Which half came first. */
  readonly first: "echo" | "draw";
  readonly seconds: number;
}

/** One kind of draw, paired by turn with the instant it is timed from. */
interface TurnPairing {
  readonly instant: (turn: string, submittedAtMs: number) => void;
  readonly drawn: (turn: string) => void;
}

/** Pair instants with draws, reporting each pair to TIMED and KIND's latency to RECORD. */
function createTurnPairing(
  kind: ReportedLatencyKind,
  wallNow: () => number,
  record: RecordLatency,
  timed: (pair: TimedPair) => void,
): TurnPairing {
  const instants = new Map<string, number>();
  const draws = new Map<string, number>();
  const measured = new Map<string, true>();

  /** Keep TURN's VALUE in INTO, dropping the oldest past the bound. */
  const remember = <V>(into: Map<string, V>, turn: string, value: V): void => {
    into.set(turn, value);
    if (into.size <= PROMPT_ECHO_MEMORY) return;
    into.delete(into.keys().next().value as string);
  };

  const measure = (turn: string, submittedAtMs: number, drawnAtMs: number, first: "echo" | "draw"): void => {
    remember(measured, turn, true);
    timed({ turn, first, seconds: (drawnAtMs - submittedAtMs) / 1000 });
    recordWallLatency(kind, submittedAtMs, drawnAtMs, record);
  };

  return {
    instant(turn, submittedAtMs) {
      if (measured.has(turn)) return;
      const drawnAt = draws.get(turn);
      if (drawnAt === undefined) {
        remember(instants, turn, submittedAtMs);
        return;
      }
      draws.delete(turn);
      measure(turn, submittedAtMs, drawnAt, "draw");
    },
    drawn(turn) {
      if (measured.has(turn) || draws.has(turn)) return;
      const now = wallNow();
      const submittedAt = instants.get(turn);
      if (submittedAt === undefined) {
        remember(draws, turn, now);
        return;
      }
      instants.delete(turn);
      measure(turn, submittedAt, now, "echo");
    },
  };
}

/** Time prompt echoes on WALLNOW, recording each through RECORD. */
export function createPromptEcho(wallNow: () => number, record: RecordLatency): PromptEcho {
  const rows = createTurnPairing(ReportedLatencyKind.PROMPT_ECHO, wallNow, record, (pair) => {
    log.debug("timed a prompt's echo", { operation: "latency.prompt-echo", context: pair });
  });
  const cards = createTurnPairing(ReportedLatencyKind.HELD_PROMPT_ECHO, wallNow, record, (pair) => {
    log.debug("timed a held prompt's first draw in the held section", {
      operation: "latency.held-prompt-echo",
      context: pair,
    });
  });
  return {
    echoed: rows.instant,
    drawn: rows.drawn,
    heldEchoed: cards.instant,
    heldDrawn: cards.drawn,
  };
}

let installed: PromptEcho | undefined;

/** Make ECHO the page's prompt echo timing; answers the uninstall. */
export function installPromptEcho(echo: PromptEcho): () => void {
  installed = echo;
  return () => {
    if (installed === echo) installed = undefined;
  };
}

/**
 * The feed drew a user-prompt row stamped with TURN. A page with no timing
 * installed (a test mounting the feed alone) times nothing.
 */
export function userPromptDrawn(turn: string | undefined): void {
  if (turn === undefined || turn === "") return;
  installed?.drawn(turn);
}

/** The held section drew TURN's card for the first time; as `userPromptDrawn`. */
export function heldPromptDrawn(turn: string): void {
  installed?.heldDrawn(turn);
}
