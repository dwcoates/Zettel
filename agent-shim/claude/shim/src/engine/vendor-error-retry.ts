/**
 * engine/vendor-error-retry.ts — retrying a main-agent turn the vendor ended on
 * a retryable API failure, or on an exhausted usage allowance.
 *
 * ZETTEL OWNS THE RETRY CADENCE (owner ruling, 2026-10-20). The vendor
 * runs with its own in-process API retries OFF (sdk/real-query.ts sets
 * `CLAUDE_CODE_MAX_RETRIES=0`), so a failed API call ends the turn at once and
 * every retry is made here, where the footer can count down to it and the
 * user can ask for it now (shim.v1.RetryVendorErrorNow).
 *
 * THE RULE.
 *
 * - A RETRYABLE API FAILURE is retried every
 *   {@link VENDOR_ERROR_RETRY_INTERVAL_MS} for
 *   {@link VENDOR_ERROR_RETRY_WINDOW_MS}. It qualifies when the turn's
 *   terminal is `AgentFailure.api_request_failed` of a kind waiting can cure
 *   ({@link isRetryableApiFailure}): an overload, the API's own error, a
 *   connection that never reached the API, a failure with no status, or a
 *   status the vendor itself retries. The window is measured from the chain's first failure; a retry
 *   that would start past it is not made. A refusal of the request itself (a
 *   400, an auth, permission or billing refusal) is never retried.
 * - AN EXHAUSTED USAGE ALLOWANCE IS NEVER RETRIED ON THAT CADENCE: asking
 *   before the allowance resets cannot succeed. A usage-limit failure (a 429,
 *   `blocking_limit`, `rapid_refill_breaker`: the set the daemon's footer
 *   calls `usage_limit`) reads the account's usage windows afresh (the sample
 *   the footer's session and weekly figures are drawn from), and the retry is
 *   made at the moment the exhausted window resets: the five-hour session
 *   window, or a weekly one. Should the vendor still refuse once that moment
 *   has passed, the retry repeats every {@link VENDOR_ERROR_RETRY_INTERVAL_MS}
 *   for {@link USAGE_LIMIT_RETRY_TAIL_MS} after it. A 429 with no exhausted
 *   window on record is a passing rate limit, retried by the rule above.
 * - EVERY RETRY asks the main agent to continue, as an adopted turn of the
 *   shim's own (engine/session.ts `deliverShimPrompt`).
 * - THE SCHEDULE IS STATED, whole, every time it changes
 *   (conversation.v1.SessionVendorErrorRetry): the retry made next, when, and
 *   the failure it retries; the retry being made, stated at the code point
 *   that makes it, just before its prompt is delivered, so "retrying now" is
 *   the attempt itself and not a countdown reaching zero; the retry owed as
 *   soon as the main agent is free (below); or none, while no retry is due or
 *   the latest is running as a turn.
 * - A RETRY CAN BE MADE AT ONCE ({@link VendorErrorRetry.retryNow}): the
 *   pending one is delivered now instead of at its instant.
 * - A FAILURE THAT NEVER REACHED THE API WAITS FOR THE NETWORK, NOT A TIMER
 *   (2026-11-08). An `unreachable` failure, or any retryable failure that
 *   ends a turn while the session's network fault stands, is retried by no
 *   timer: the retry waits on a LATCH, {@link VendorErrorRetry.networkRecovered},
 *   which the session fires the moment the network fault resolves (the
 *   reachability probe's answer, or a request reaching the vendor). During
 *   the 14:00-14:16 DNS outage the 30s timer fired 32 retries per workspace,
 *   each an adopted turn that failed at once, so every workspace read as a
 *   running turn instead of its network fault, and held the user's prompts
 *   behind a turn they could never join. Waiting on the latch makes that
 *   impossible rather than rarer: while the fault stands no retry turn
 *   exists at all. The latch is guaranteed to have a firer: a retry that
 *   waits for the network stands the fault itself when it does not stand
 *   yet ({@link VendorErrorRetryDeps.network}), and a standing fault is
 *   probed until it resolves (engine/network-resume.ts). The wait counts
 *   against no window: the fault has none, and the vendor-error window
 *   restarts at the next failure that reached the API. A retry already
 *   waiting out its interval when the fault opens moves onto the latch too
 *   ({@link VendorErrorRetry.networkFaultOpened}), and so does one asking again
 *   for a busy main agent, whatever it waited for before.
 * - THE FAULT IS READ WHERE THE PROMPT IS HANDED OVER, NOT ONLY WHERE THE RETRY
 *   IS DECIDED (2026-12-26). A fault can resolve and open again, or open while a
 *   delivery waits for the send slot, and a retry decided before it was then
 *   sent into it and cost a turn. So a retry that comes due under a standing
 *   fault waits on the latch, and a delivery asks once more in the same step
 *   that submits its prompt. A usage-limit retry keeps its instant while the
 *   fault comes and goes, and is held to this only once that instant comes. The
 *   user's own ask ({@link VendorErrorRetry.retryNow}) is sent regardless: they
 *   may know better than the probe.
 * - A PROMPT SUBMITTED DURING THE WAIT TAKES THE SESSION (as below), and is
 *   sent at once: the daemon holds no prompt behind a retry Zettel owns
 *   (daemon resolve/footer/vendorblock.go). It fails the same way while the
 *   network is down, which opens a fresh chain waiting on the same latch, so
 *   the one retry made when the network returns continues the user's prompt.
 *   No retry turn ever stands for the prompt to be held behind.
 * - THE API COMING BACK MAKES THE RETRY AT ONCE
 *   ({@link VendorErrorRetry.networkRecovered}): a vendor-error retry waiting
 *   out its interval is made the moment the network probe reaches the API
 *   again, instead of at the interval's end (2026-10-21: the API answered 7s
 *   after the failure, and the retry waited 23s more). A usage-limit retry is
 *   not: reaching the API does not reset an allowance.
 * - A PROMPT TAKES THE RETRY'S PLACE ONLY ONCE THE VENDOR TOOK THE PROMPT
 *   ({@link VendorErrorRetry.yieldTo}). While its submission is awaited the
 *   chain is HELD: no timer and no latch stands, and no retry is stated. A
 *   prompt the vendor took ends the chain. A prompt it refused took nothing,
 *   so the chain goes on from where it stood: a retry due at an instant keeps
 *   that instant (or is made now, once it has passed), one waiting for the
 *   network waits again (or is made now, once the network is back), and one
 *   being delivered goes on being delivered. Ended at the submission instead,
 *   the retry the failed turn was promised was lost with a prompt that never
 *   ran, and the daemon awaited it until some later turn ended. A chain that
 *   opens while a submission is awaited (a prompt joining the turn that then
 *   fails) opens held, by the same rule.
 * - A ROLLBACK THAT DROPS THE FAILED TURN ENDS THE CHAIN
 *   ({@link VendorErrorRetry.rolledBack}), waiting, held or being delivered:
 *   the retry asks the main agent to go on where it left off, and the
 *   conversation no longer holds that place. The abandonment is stated, so the
 *   daemon stops awaiting the retry. A rollback that keeps the failed turn (it
 *   cuts before a turn that opened after it), and one that was refused or
 *   failed, leaves a waiting chain as it was. A turn running is interrupted by
 *   the rollback before the vendor judges the cut, and that end is the chain's
 *   when the turn is the retry, or one the vendor answered since the failure.
 * - THE CHAIN ENDS on the first retry turn that ends any other way (answered,
 *   interrupted, a failure neither rule retries), on a prompt someone else
 *   submits and the vendor takes (the session is theirs again; a prompt of
 *   theirs that fails the same way opens a fresh chain), on one typed on
 *   claude.ai, which the vendor has taken already when the shim hears of it
 *   ({@link VendorErrorRetry.promptTaken}), on a rollback past its failed
 *   turn, and at stand-down. A chain cut by the shim's stand-down or death
 *   while its retry is STATED is not lost: the daemon reads that statement,
 *   and a departure it did not leave to the user owes the workspace the failed
 *   turn's resumption, which the next session pays (daemon promptqueue
 *   `oweRetry`).
 * - AN ANSWER IN ANOTHER TURN WITHDRAWS THE SCHEDULE, NEVER THE WORK
 *   ({@link VendorErrorRetry.answered}, 2026-12-23). The vendor starts turns of
 *   its own, when background work ends, and the shim submits its network
 *   resume; neither is a prompt that takes the session. Sessions stopped on a
 *   weekly limit were resumed that way once the limit lifted, and each went on
 *   stating its retry for the limit's reset, two days out, while it worked.
 *   The first answer to the main agent proves the vendor serves it again, so
 *   whatever instant or latch the retry waited for is void and is stated no more.
 *   The turn may have answered only a notification, so the failed turn's work
 *   is still owed: the retry is made as soon as the main agent is free, asked
 *   for on the busy beat, and stated as OWED for all that time
 *   ({@link OwedRetry}). No fault stands, so nothing is drawn for it; it is
 *   stated because the debt lives in this process alone, and one stated nowhere
 *   was lost with it (2026-12-26). It waits on no
 *   turn's end being heard, so no ending the vendor omits can strand it. A
 *   turn that then fails retryably is the chain's next failure, and one that
 *   is interrupted or fails otherwise ends the chain, whose promised retry was
 *   never made, so the abandonment is stated and the withheld failure is drawn.
 *   A turn that fails before
 *   any answer leaves the schedule as it stood. A chain answered while it is
 *   held stays held: the prompt being submitted still decides first.
 * - ONE TIMER, and it exists only while a retry is due at an instant.
 */
import { create } from "@bufbuild/protobuf";
import { bindLog, type LogMessage } from "../log.js";
import { conversationv1, shimv1 } from "../proto.js";
import type { KeepaliveScheduler } from "./keepalive.js";
import type { ShimPromptDelivery } from "./shim-prompt.js";
import { vendorErrorRetryPrompt } from "./vendor-error-retry-prompt.js";

const LOGGER = bindLog("shim.engine.vendor-error-retry", { component: "shim-engine-vendor-error-retry", operation: "shim.engine.vendor_error_retry" });

/** How long after a failed turn the next retry is delivered (owner ruling, 2026-10-20). */
export const VENDOR_ERROR_RETRY_INTERVAL_MS = 30 * 1_000;

/** How long after the chain's first failure the shim keeps retrying. */
export const VENDOR_ERROR_RETRY_WINDOW_MS = 2 * 60 * 60 * 1_000;

/** How long after an exhausted window's reset the shim keeps retrying. */
export const USAGE_LIMIT_RETRY_TAIL_MS = 30 * 60 * 1_000;

/**
 * How soon a retry that found the main agent busy (a keep-alive, a turn the
 * vendor started on its own, a rollback) asks again.
 */
export const VENDOR_ERROR_RETRY_BUSY_MS = 5_000;

/**
 * The vendor's newest rate-limit event for one account window, as the session
 * last saw it (`rate_limit_event`'s `rate_limit_info`). No usage is sampled:
 * the event is the vendor's own statement that a window refused or allowed a
 * request, and when it resets.
 */
export interface RateLimitReading {
  /** The vendor's own name for the window (`seven_day`, `seven_day_opus`, ...). */
  readonly name: string;
  readonly status: "allowed" | "allowed_warning" | "rejected";
  /** When the window resets, epoch ms; absent when the event named none. */
  readonly resetsAtMs?: number;
}

/** The retry the chain makes next, as the session stream states it. */
export interface ScheduledRetry {
  /** Which retry of the chain it is, 1-based. */
  readonly attempt: number;
  /** When it is made, epoch ms. */
  readonly atMs: number;
  /** The failure it retries, in the vendor's words. */
  readonly status: string;
}

/** The retry being made now, stated just before its prompt is delivered. */
export interface AttemptingRetry {
  readonly attempting: true;
  /** Which retry of the chain it is, 1-based. */
  readonly attempt: number;
  /** The failure it retries, in the vendor's words. */
  readonly status: string;
}

/** The retry that waits for the network to return: it has no instant. */
export interface AwaitingNetworkRetry {
  readonly awaitingNetwork: true;
  /** Which retry of the chain it is, 1-based. */
  readonly attempt: number;
  /** The failure it retries, in the vendor's words. */
  readonly status: string;
}

/** The retry owed as soon as the main agent is free: what it waited for is void, and it has no instant. */
export interface OwedRetry {
  readonly owed: true;
  /** Which retry of the chain it is, 1-based. */
  readonly attempt: number;
  /** The failure it retries, in the vendor's words. */
  readonly status: string;
}

/**
 * A chain that ended before it made the retry its failed turn's terminal
 * promised (conversation.v1.SessionVendorErrorRetryAbandoned): the failure
 * stands, and the feed draws it.
 */
export interface AbandonedRetry {
  readonly abandoned: true;
  /** The failed turn whose terminal promised the retry. */
  readonly failedTurn: string;
  /** Why the retry was never made. */
  readonly cause: string;
}

/**
 * The retry as the session stream states it: scheduled, waiting for the
 * network, owed as soon as the main agent is free, being made, or abandoned.
 */
export type StatedRetry = ScheduledRetry | AwaitingNetworkRetry | OwedRetry | AttemptingRetry | AbandonedRetry;

/**
 * The retry a failed terminal promises (conversation.v1.AgentFailure
 * `retry_promised`): which retry of the chain follows it.
 */
export interface RetryPromise {
  readonly attempt: number;
}

/** What asking for the retry now came to (shim.v1.RetryVendorErrorNow). */
export type RetryNowOutcome =
  /** The retry was delivered: the main agent continues the failed turn. */
  | { readonly kind: "retried" }
  /** No retry was scheduled. */
  | { readonly kind: "nothing_scheduled" }
  /** The main agent was busy; the retry asks again shortly. */
  | { readonly kind: "busy"; readonly detail: string }
  /** The retry could not be made and the chain ended. */
  | { readonly kind: "ended"; readonly detail: string };

/** Everything {@link VendorErrorRetry} does not own. */
export interface VendorErrorRetryDeps {
  /**
   * Submits the retry prompt as the main agent's next turn. STILL_OWED is
   * asked at the point of submission: a chain that ended while the delivery
   * waited submits nothing.
   */
  readonly deliver: (prompt: string, stillOwed: () => boolean) => Promise<ShimPromptDelivery>;
  /** States the schedule on the session stream, whole: the next retry, the one being made, or none. */
  readonly state: (stated: StatedRetry | undefined) => void;
  /**
   * Told whenever a chain opens (true) or ends (false): while one stands the
   * failed turn's work is owed, which the session states as busy.
   */
  readonly standing: (stands: boolean) => void;
  /** The newest rate-limit event the session has seen for each window. */
  readonly readLimits: () => readonly RateLimitReading[];
  /** The session's network fault, which a retry waiting for the network waits on. */
  readonly network: {
    /** Whether the session's network fault stands. */
    readonly faultStands: () => boolean;
    /** Stand the network fault, so it is probed until it resolves and fires the latch. */
    readonly standFault: (detail: string) => void;
  };
  readonly nowMs: () => number;
  readonly scheduler: KeepaliveScheduler;
}

/** Which allowance an exhausted window is. */
export type AllowanceWindow = "session" | "weekly";

/** An exhausted usage window and when it resets. */
export interface ExhaustedWindow {
  readonly window: AllowanceWindow;
  /** The vendor's own name for the window (`five_hour`, `seven_day`, ...). */
  readonly name: string;
  readonly resetsAtMs: number;
}

/** The allowance a vendor window belongs to, absent for one no usage limit exhausts. */
function allowanceOf(name: string): AllowanceWindow | undefined {
  if (name === "five_hour") return "session";
  if (name.startsWith("seven_day")) return "weekly";
  return undefined;
}

/**
 * The refused window that resets LAST, or absence when no window's newest
 * event refused and is still to reset at NOW_MS. Every refused window must
 * reset before a request can be served, so the latest reset is the first
 * moment worth asking.
 */
export function exhaustedWindow(readings: readonly RateLimitReading[], nowMs: number): ExhaustedWindow | undefined {
  let latest: ExhaustedWindow | undefined;
  for (const reading of readings) {
    const window = allowanceOf(reading.name);
    if (window === undefined || reading.status !== "rejected" || reading.resetsAtMs === undefined) continue;
    if (reading.resetsAtMs <= nowMs) continue;
    if (latest === undefined || reading.resetsAtMs > latest.resetsAtMs) {
      latest = { window, name: reading.name, resetsAtMs: reading.resetsAtMs };
    }
  }
  return latest;
}

/** How a chain is retrying. */
type Mode =
  /** Every interval, until the window from the chain's first failure closes. */
  | { readonly kind: "vendor_error"; readonly sinceMs: number }
  /** At the exhausted window's reset, then every interval until the tail closes. */
  | { readonly kind: "usage_limit"; readonly window: ExhaustedWindow; readonly untilMs: number }
  /** When the session's network fault resolves: no timer, no window. */
  | { readonly kind: "network" };

/** What set a retry going. */
type Trigger =
  /** Its instant, or the busy beat, came. */
  | "due"
  /** The network fault resolved. */
  | "network"
  /** The user asked for it. */
  | "asked";

/** What a chain's next retry waits for. */
type Due =
  /** An instant, epoch ms. */
  | { readonly kind: "at"; readonly atMs: number }
  /** The session's network fault resolving. */
  | { readonly kind: "network" };

/** A chain held while prompts are being submitted in its retry's place. */
interface Hold {
  /** What the next retry waits for; absent while the latest one is being delivered or runs as a turn. */
  due?: Due;
  /** The chain's ending, when the retry being delivered came to nothing under the hold. */
  ending?: () => void;
}

/** One run of retries, from the first qualifying failure until it ends. */
interface Chain {
  /** Per-process generation, so every record names which chain. */
  readonly id: number;
  mode: Mode | undefined;
  /** How many retries this chain delivered. */
  retries: number;
  /** The latest failure the chain retries, in the vendor's words. */
  status: string;
  /** The shim turn the latest delivered retry opened, while it runs. */
  awaiting?: string;
  /** The chain's hold, while any submission is awaited ({@link VendorErrorRetry.submitting}). */
  held?: Hold;
  /**
   * The turns that run after the chain's latest failed turn: a rollback to
   * before one of them keeps the failed turn in the conversation.
   */
  readonly laterTurns: Set<string>;
  /**
   * Whether the vendor answered another turn since the failure, so the retry
   * waits only for the main agent to be free. Never set beside `awaiting`.
   */
  answered: boolean;
  /** Whether a retry's delivery is awaited: its outcome decides what comes next. */
  delivering: boolean;
  /**
   * The latest failed turn whose terminal promised a retry: the one an
   * abandonment names. Unset until a failure with a shim turn is promised.
   */
  promisedTurn?: string;
}

/** How a chain that may have promised a retry ends without making it. */
interface ChainAbandonment {
  /** The record's message. */
  readonly why: LogMessage;
  /** Why the retry was never made, stated on the abandonment. */
  readonly cause: string;
  /** The record's level. */
  readonly level: "info" | "error";
  /** The record's further fields. */
  readonly fields: Record<string, unknown>;
}

/** What one failed turn's terminal says to the retry. */
interface Failure {
  readonly turnId: string | undefined;
  /** Whether the failure is an API failure waiting can cure. */
  readonly retryable: boolean;
  /** Whether the failure is a usage limit. */
  readonly usageLimit: boolean;
  /** Whether the failure is a request that never reached the API. */
  readonly unreachable: boolean;
  /** The failure, in the vendor's words. */
  readonly status: string;
}

/** The shim's one vendor-error retry state. */
export class VendorErrorRetry {
  private chain: Chain | undefined;
  private nextChainId = 1;
  /** The one timer, with the instant it makes the retry at. */
  private timer: { readonly handle: unknown; readonly atMs: number } | undefined;
  /** The retry stated: the one the timer makes, the one the network's return makes, the one owed once the main agent is free, or the one being made. */
  private pending: StatedRetry | undefined;
  /** Whether the pending retry waits on the network latch rather than a timer. */
  private latched = false;
  private stopped = false;
  /**
   * The turns whose prompts the vendor has neither taken nor refused yet. A
   * chain stands held while there is any, whether it stood before the
   * submission started or opened during it: a prompt submitted while a turn
   * still runs is awaited when that turn fails.
   */
  private readonly submitting = new Set<string>();

  constructor(private readonly deps: VendorErrorRetryDeps) {}

  /** Whether a chain stands. */
  standing(): boolean {
    return this.chain !== undefined;
  }

  /** Whether a retry is scheduled at an instant. */
  scheduled(): boolean {
    return this.timer !== undefined;
  }

  /** Whether a retry waits for the network to return. */
  awaitingNetwork(): boolean {
    return this.latched;
  }

  /**
   * A non-keep-alive vendor turn ended. TURN_ID is the shim turn its result
   * answered (`undefined` for one that answered none of ours); FRAME is its
   * terminal.
   *
   * Answers the retry the terminal PROMISES, decided here before the terminal
   * is written, so the terminal itself states it (AgentFailure
   * `retry_promised`): set when a chain stands after the decision and the
   * failed turn is one of ours, so an abandonment can name it. Absent when
   * nothing retries the failure, the chain gave up at it, or the turn
   * answered none of ours.
   */
  turnEnded(turnId: string | undefined, frame: conversationv1.AgentFrame): RetryPromise | undefined {
    const decided = this.decide(turnId, frame);
    const chain = this.chain;
    // ONLY A RETRY BRANCH PROMISES, and only while its chain still stands: a
    // branch that gave up at this failure ended the chain.
    if (decided !== "retried" || chain === undefined || turnId === undefined) return undefined;
    chain.promisedTurn = turnId;
    const promise = { attempt: chain.retries + 1 };
    LOGGER.info(
      { chain: chain.id, turn_id: turnId, attempt: promise.attempt, decided },
      "the failed turn's terminal promises Zettel's retry; the feed draws no failure for it",
    );
    return promise;
  }

  /**
   * The retry rule for one ended turn. Answers `retried` when a retry branch
   * took the failure (which may still have given up at it), and otherwise
   * why no branch did.
   */
  private decide(turnId: string | undefined, frame: conversationv1.AgentFrame): string {
    if (this.stopped) return "stopped";
    // THE END OF THE TURN A SUBMISSION OPENED proves the vendor took its
    // prompt, even when it is read before the submission's own answer.
    if (turnId !== undefined) this.submissionTaken(turnId);
    const chain = this.chain;
    // ANOTHER TURN'S END says nothing about a standing chain: the retry it is
    // waiting to deliver, or the one it delivered, is still its own. Once the
    // vendor answered another turn, any turn's end is the chain's to read.
    if (chain !== undefined && !this.isChainsTurn(chain, turnId)) return "another_turn";
    const failure: Failure = {
      turnId,
      retryable: isRetryableApiFailure(frame),
      usageLimit: isUsageLimit(frame),
      unreachable: isUnreachable(frame),
      status: failureStatus(frame),
    };
    if (!failure.retryable && !failure.usageLimit) {
      if (chain === undefined) return "not_retried";
      // THE ANSWERED TURN COMPLETED, and the retry is still owed.
      if (chain.answered && completed(frame)) return "retry_owed";
      const failed = frame.result.case === "failure" ? `failure.${String(frame.result.value.failure.case)}` : undefined;
      this.endAtTurn(
        chain,
        LOGGER.message("the retried turn ended without a failure Zettel retries"),
        failed === undefined ? "was stopped" : `ended in ${failed}`,
        { turn_id: turnId, outcome: failed ?? "success" },
      );
      return "chain_ended";
    }
    const retrying = chain ?? this.open(failure);
    retrying.awaiting = undefined;
    retrying.answered = false;
    retrying.laterTurns.clear();
    // A NEWER FAILURE IS PROMISED A RETRY OF ITS OWN, so the ending an earlier
    // delivery left waiting on the hold no longer decides.
    if (retrying.held !== undefined) retrying.held.ending = undefined;
    retrying.status = failure.status;
    if (failure.usageLimit) {
      this.readAllowance(retrying, failure);
      return "retried";
    }
    // A FAILURE THE NETWORK CAUSED waits for the network: the turn's own
    // `unreachable` kind, or a standing fault. The fault is read here, after
    // the turn's every message was read for reach (engine/session.ts reads a
    // message's reach before its terminal), so a fault standing now means the
    // turn's last word was that the API could not be reached.
    const faultStands = this.deps.network.faultStands();
    if (failure.unreachable || faultStands) {
      this.awaitNetwork(retrying, failure, faultStands);
      return "retried";
    }
    this.retryVendorError(retrying, failure);
    return "retried";
  }

  /**
   * Someone else's prompt is submitted by SUBMISSION, as TURN_ID: the chain is
   * held from before it starts until it settles. Taken, the session is theirs
   * again and the chain ends; refused, the prompt took nothing, the chain goes
   * on, and the refusal is the caller's to answer.
   *
   * ONE CALL HOLDS AND SETTLES, so no submission can leave a chain held.
   */
  async yieldTo(turnId: string, submission: () => Promise<void>): Promise<void> {
    this.hold(turnId);
    try {
      await submission();
    } catch (err) {
      this.promptRefused(turnId, err instanceof Error ? err.message : String(err));
      throw err;
    }
    this.submissionTaken(turnId);
  }

  /** Note the prompt being submitted as TURN_ID, and hold the chain standing for it. */
  private hold(turnId: string): void {
    this.submitting.add(turnId);
    const chain = this.chain;
    if (chain === undefined) return;
    if (chain.held !== undefined) {
      LOGGER.debug({ chain: chain.id, turn_id: turnId, submissions: this.submitting.size }, "another prompt is being submitted while the retry chain is held");
      return;
    }
    const due = this.dueOf(chain);
    this.clearDue(chain);
    this.unschedule();
    chain.held = { due };
    LOGGER.debug(
      { chain: chain.id, turn_id: turnId, due: due?.kind ?? "", delivering: chain.delivering },
      "a prompt is being submitted; the retry chain is held until the vendor takes or refuses it",
    );
  }

  /** What CHAIN's next retry waits for, held or not, or absence when none is due. */
  private dueOf(chain: Chain): Due | undefined {
    if (chain.held !== undefined) return chain.held.due;
    if (this.latched) return { kind: "network" };
    return this.timer === undefined ? undefined : { kind: "at", atMs: this.timer.atMs };
  }

  /** The submission of TURN_ID, if it is still awaited, turns out taken. */
  private submissionTaken(turnId: string): void {
    if (this.submitting.has(turnId)) this.promptTaken(turnId);
  }

  /**
   * The vendor took someone else's prompt, as TURN_ID: the chain ends, held or
   * not. Called as a submission settles ({@link yieldTo}), and by the session
   * for a prompt typed on claude.ai, which stands in the vendor's transcript
   * before the shim hears of it. Another submission still awaited holds only a
   * chain that opens after this one.
   */
  promptTaken(turnId: string): void {
    this.submitting.delete(turnId);
    const chain = this.chain;
    if (chain === undefined) return;
    this.end(chain, LOGGER.message("a prompt was submitted; the retry chain yields to it"), { turn_id: turnId });
  }

  /**
   * The vendor refused the prompt submitted as TURN_ID for CAUSE: a chain held
   * for it alone goes on, and one another submission holds stays held. A retry
   * due now is made off a timer all the same, never from here: the refused
   * turn still holds the send slot, and leaves it in the caller's own handling
   * of the refusal.
   */
  private promptRefused(turnId: string, cause: string): void {
    if (!this.submitting.delete(turnId)) return;
    const chain = this.chain;
    const held = chain?.held;
    if (chain === undefined || held === undefined) return;
    if (this.submitting.size > 0) {
      LOGGER.debug(
        { chain: chain.id, turn_id: turnId, submissions: this.submitting.size, cause },
        "the vendor refused a prompt submitted in the retry's place; another submission still holds the retry chain",
      );
      return;
    }
    chain.held = undefined;
    LOGGER.info(
      { chain: chain.id, turn_id: turnId, due: held.due?.kind ?? "", delivering: chain.delivering, answered: chain.answered, cause },
      "the vendor refused the prompt submitted in the retry's place; the retry chain goes on",
    );
    if (held.ending !== undefined) {
      held.ending();
      return;
    }
    if (held.due === undefined) {
      // THE LATEST RETRY IS BEING DELIVERED, or runs as a turn whose end
      // decides what follows.
      if (chain.delivering) this.stateAttempt(chain);
      return;
    }
    const now = this.deps.nowMs();
    const atMs = held.due.kind === "at" ? held.due.atMs : now;
    // THE NETWORK IS READ AFRESH: its fault may have opened or resolved while
    // the chain was held, with no timer to move and no latch to fire.
    if (this.deps.network.faultStands() && chain.mode?.kind !== "usage_limit") {
      this.latch(chain);
      return;
    }
    this.schedule(chain, Math.max(0, atMs - now));
  }

  /** TURN_ID runs after whichever turn failed last: it opened since, or waited behind that turn. */
  turnFollows(turnId: string): void {
    this.chain?.laterTurns.add(turnId);
  }

  /**
   * The conversation WAS rolled back to just before the prompt of TO_BEFORE. The chain
   * ends when that dropped its failed turn, and stays when it did not.
   *
   * THE CUT TELLS, NEVER THE DROPPED TURNS' NAMES: the rollback's caller names
   * the prompts it knows, and a turn the vendor or the shim started is none of
   * them, though the cut drops it with the rest. The failed turn is kept only
   * when TO_BEFORE runs after it. No turn outlives a rollback, so a retry still
   * awaited as a turn went with the cut too.
   */
  rolledBack(toBefore: string): void {
    const chain = this.chain;
    if (chain === undefined) return;
    if (chain.awaiting === undefined && chain.laterTurns.has(toBefore)) {
      LOGGER.debug({ chain: chain.id, to_before: toBefore, failed_turn: chain.promisedTurn ?? "" }, "the rollback kept the failed turn; its retry stays");
      return;
    }
    const why = LOGGER.message("the conversation was rolled back past the failed turn; its retry has nothing left to continue");
    const cause = "the conversation was rolled back past the failed turn";
    this.abandon(chain, { why, cause, level: "info", fields: { to_before: toBefore } }, () => this.end(chain, why, { to_before: toBefore }));
  }

  /**
   * The vendor answered the main agent in TURN_ID. A retry waiting to be made
   * waits from now on only for the main agent to be free, and is stated so.
   * The retry's own turn needs nothing here: its schedule was withdrawn as it
   * was delivered.
   */
  answered(turnId: string): void {
    // AN ANSWER TO THE TURN A SUBMISSION OPENED proves the vendor took its
    // prompt, as that turn's end does.
    this.submissionTaken(turnId);
    const chain = this.chain;
    if (this.stopped || chain === undefined || chain.awaiting !== undefined || chain.answered) return;
    LOGGER.info(
      { chain: chain.id, turn_id: turnId, retries: chain.retries, mode: chain.mode?.kind ?? "" },
      "the vendor answered the main agent in another turn; the schedule is withdrawn and the retry waits for the main agent to be free",
    );
    chain.answered = true;
    // THE VENDOR SERVED, so the old window and allowance say nothing of the
    // next failure.
    chain.mode = undefined;
    this.clearDue(chain);
    if (chain.held === undefined) this.stateOwed(chain);
    if (!chain.delivering) this.setTimer(chain, VENDOR_ERROR_RETRY_BUSY_MS);
  }

  /** Whether TURN_ID's end is CHAIN's to read: its running retry's, or, once the vendor answered another turn, any turn's. */
  private isChainsTurn(chain: Chain, turnId: string | undefined): boolean {
    return chain.awaiting === undefined ? chain.answered : chain.awaiting === turnId;
  }

  /**
   * The shim itself concluded TURN_ID as stopped, since the vendor never
   * answered the stop: no terminal reaches {@link turnEnded}. The chain's own
   * retry, or any turn once the vendor answered another, ends the chain.
   */
  turnStopped(turnId: string): void {
    const chain = this.chain;
    if (chain === undefined || !this.isChainsTurn(chain, turnId)) return;
    this.endAtTurn(chain, LOGGER.message("the shim concluded the chain's stopped turn itself; the retry chain ends"), "was stopped", { turn_id: turnId });
  }

  /**
   * CHAIN ends with a turn whose end is its to read ({@link isChainsTurn}),
   * which ENDED as said. Its own retry ending made the promise good. A turn the
   * vendor answered instead leaves the retry unmade, so the abandonment is
   * stated: at INFO, since the stop is the user's act and a failure is that
   * turn's own to report.
   */
  private endAtTurn(chain: Chain, why: LogMessage, ended: string, fields: Record<string, unknown>): void {
    const cause = `a later turn the vendor answered ${ended} before the retry was made`;
    this.abandon(chain, { why, cause, level: "info", fields }, () => this.end(chain, why, fields));
  }

  /**
   * The vendor merged TURN_ID into another send's turn, so no terminal of its
   * own reaches {@link turnEnded}. A retry merged so was taken in by that
   * turn, and its chain ends; any other turn leaves the chain as it stands.
   */
  turnAbsorbed(turnId: string): void {
    const chain = this.chain;
    if (chain?.awaiting !== turnId) return;
    this.end(chain, LOGGER.message("the vendor merged the retry into another turn; the retry chain ends"), { turn_id: turnId });
  }

  /** Stand down: cancel the timer and abandon the chain. */
  stop(reason: string): void {
    if (this.stopped) return;
    this.stopped = true;
    const chain = this.chain;
    if (chain === undefined) return;
    const why = LOGGER.message("the shim is standing down; the failed turn keeps its failure");
    this.abandon(chain, { why, cause: reason, level: "info", fields: { reason } }, () => this.end(chain, why, { reason }));
  }

  /**
   * Make the pending retry NOW rather than at its instant (the user asked,
   * shim.v1.RetryVendorErrorNow). With none pending there is nothing to make:
   * no chain stands, a prompt being submitted holds it, or its latest retry is
   * already running as a turn.
   */
  async retryNow(): Promise<RetryNowOutcome> {
    const chain = this.chain;
    if (this.stopped || chain === undefined || (this.timer === undefined && !this.latched)) {
      LOGGER.info(
        { chain: chain?.id ?? 0, standing: chain !== undefined, awaiting: chain?.awaiting ?? "" },
        "a retry was asked for now, and none is scheduled",
      );
      return { kind: "nothing_scheduled" };
    }
    this.cancelTimer();
    this.latched = false;
    LOGGER.info({ chain: chain.id, attempt: chain.retries + 1 }, "a retry was asked for now; Zettel makes it at once");
    return this.retry(chain, "asked");
  }

  /**
   * The network probe reached the API again (engine/network-resume.ts
   * `recovered`). A retry waiting for the network is made now (the latch,
   * {@link networkFaultResolved}); a vendor-error retry waiting out its
   * interval is made now too; a usage-limit retry keeps its instant, and with
   * none pending there is nothing to make.
   */
  networkRecovered(): void {
    if (this.fireLatch("the reachability probe answered")) return;
    const chain = this.chain;
    if (chain?.held?.due?.kind === "at" && chain.mode?.kind === "vendor_error") {
      chain.held.due = { kind: "at", atMs: this.deps.nowMs() };
      LOGGER.debug({ chain: chain.id, turn_ids: [...this.submitting].join(",") }, "the API is reachable again; the held retry is due at once, should its prompt be refused");
      return;
    }
    if (this.stopped || chain === undefined || this.timer === undefined) return;
    if (chain.mode?.kind !== "vendor_error") {
      LOGGER.debug({ chain: chain.id, mode: chain.mode?.kind ?? "" }, "the API is reachable again; a usage-limit retry keeps its instant");
      return;
    }
    this.cancelTimer();
    LOGGER.info({ chain: chain.id, attempt: chain.retries + 1 }, "the API is reachable again; Zettel makes the scheduled retry at once");
    void this.retry(chain, "network");
  }

  /**
   * The session's network fault OPENED. A retry on a timer moves onto the
   * latch, whether it waits out its interval or asks again for a busy main
   * agent: its timer would fire one retry into the outage, which could only
   * fail unreachable and then wait on the latch anyway, and while it ran the
   * workspace read as a running turn instead of its network fault. The retry is
   * made when the fault resolves. A usage-limit retry keeps its instant, since
   * what it waits for is the allowance's reset, and a retry already running as
   * a turn, or one already on the latch, has no timer to move.
   */
  networkFaultOpened(): void {
    const chain = this.chain;
    if (this.stopped || chain === undefined || this.timer === undefined) return;
    if (chain.mode?.kind === "usage_limit") {
      LOGGER.debug({ chain: chain.id }, "the network fault opened; a usage-limit retry keeps its instant");
      return;
    }
    this.latch(chain);
    LOGGER.info(
      { chain: chain.id, attempt: chain.retries + 1 },
      "the network fault opened while a retry waited out its interval; Zettel makes it when the fault resolves, on no timer",
    );
  }

  /**
   * THE LATCH: the session's network fault resolved because a request
   * reached the vendor. Only a retry waiting for the network is made; a
   * vendor-error retry on its interval keeps it, since a request getting
   * through says nothing about the failure that interval waits out.
   */
  networkFaultResolved(): void {
    this.fireLatch("a request reached the vendor");
  }

  /**
   * Make the retry waiting for the network, EXACTLY ONCE: the latch is
   * cleared before the retry is made, so a second resolution finds nothing
   * waiting. Answers whether a retry was waiting.
   */
  private fireLatch(how: string): boolean {
    const chain = this.chain;
    if (this.stopped || chain === undefined || !this.latched) return false;
    this.latched = false;
    LOGGER.info(
      { chain: chain.id, attempt: chain.retries + 1, how },
      "the network fault resolved; Zettel makes the retry that waited for the network",
    );
    void this.retry(chain, "network");
    return true;
  }

  private open(failure: Failure): Chain {
    const opened: Chain = {
      id: this.nextChainId++,
      mode: undefined,
      retries: 0,
      status: failure.status,
      laterTurns: new Set(),
      answered: false,
      delivering: false,
    };
    this.chain = opened;
    this.deps.standing(true);
    LOGGER.info(
      { chain: opened.id, turn_id: failure.turnId ?? "", retryable: failure.retryable, usage_limit: failure.usageLimit },
      "the turn ended on a failure Zettel retries; a retry chain opened",
    );
    if (this.submitting.size > 0) {
      opened.held = {};
      LOGGER.debug(
        { chain: opened.id, turn_ids: [...this.submitting].join(",") },
        "the retry chain opened while a prompt was being submitted; it is held until the vendor takes or refuses that prompt",
      );
    }
    return opened;
  }

  /**
   * Wait for the network: no timer, the latch. When the fault does not stand
   * yet (the turn's `unreachable` kind decided first), stand it, so the probe
   * loop runs and the latch is certain to be fired by its answer.
   */
  private awaitNetwork(chain: Chain, failure: Failure, faultStands: boolean): void {
    if (!faultStands) {
      LOGGER.info(
        { chain: chain.id, turn_id: failure.turnId ?? "" },
        "the turn failed to reach the API while no network fault stood; the retry stands it so the API is probed",
      );
      this.deps.network.standFault(failure.status);
    }
    this.latch(chain);
    LOGGER.info(
      { chain: chain.id, turn_id: failure.turnId ?? "", retries: chain.retries, unreachable: failure.unreachable, fault_stood: faultStands },
      "the turn failed because the API could not be reached; Zettel retries it when the network fault resolves, on no timer",
    );
  }

  /**
   * Put CHAIN's next retry on the network latch: no timer, the network mode,
   * and the schedule stated as waiting for the network. The one way a retry
   * comes to wait for the network, whether its turn failed unreachable or the
   * fault opened while it waited out its interval.
   */
  private latch(chain: Chain): void {
    this.cancelTimer();
    chain.mode = { kind: "network" };
    if (chain.held !== undefined) {
      chain.held.due = { kind: "network" };
      return;
    }
    this.latched = true;
    this.pending = { awaitingNetwork: true, attempt: chain.retries + 1, status: chain.status };
    this.deps.state(this.pending);
  }

  /** The vendor-error cadence: every interval, inside the window. */
  private retryVendorError(chain: Chain, failure: Failure): void {
    if (chain.mode?.kind !== "vendor_error") {
      // A CHAIN THAT WAS WAITING ON AN ALLOWANCE and now fails some other way
      // starts the vendor-error window at this failure.
      chain.mode = { kind: "vendor_error", sinceMs: this.deps.nowMs() };
    }
    const now = this.deps.nowMs();
    const deadline = chain.mode.sinceMs + VENDOR_ERROR_RETRY_WINDOW_MS;
    if (now + VENDOR_ERROR_RETRY_INTERVAL_MS > deadline) {
      this.giveUp(
        chain,
        LOGGER.message("the vendor kept failing the turn for the whole retry window; Zettel stopped retrying and the turn keeps its failure"),
        `the next retry would start past the ${String(VENDOR_ERROR_RETRY_WINDOW_MS)}ms window`,
        { retried_for_ms: now - chain.mode.sinceMs, window_ms: VENDOR_ERROR_RETRY_WINDOW_MS },
      );
      return;
    }
    LOGGER.info(
      { chain: chain.id, turn_id: failure.turnId ?? "", retries: chain.retries, delay_ms: VENDOR_ERROR_RETRY_INTERVAL_MS },
      "the vendor failed the turn's API call; Zettel retries it after the interval",
    );
    this.arm(chain, VENDOR_ERROR_RETRY_INTERVAL_MS);
  }

  /**
   * The usage-limit schedule, read off the newest rate-limit event of each
   * window: the vendor's refusal names the window and its reset.
   */
  private readAllowance(chain: Chain, failure: Failure): void {
    const now = this.deps.nowMs();
    const exhausted = exhaustedWindow(this.deps.readLimits(), now);
    if (exhausted !== undefined) {
      chain.mode = { kind: "usage_limit", window: exhausted, untilMs: exhausted.resetsAtMs + USAGE_LIMIT_RETRY_TAIL_MS };
      LOGGER.info(
        {
          chain: chain.id,
          turn_id: failure.turnId ?? "",
          window: exhausted.window,
          vendor_window: exhausted.name,
          resets_at_ms: exhausted.resetsAtMs,
          delay_ms: exhausted.resetsAtMs - now,
        },
        "the usage allowance is exhausted; Zettel retries the turn when the window resets",
      );
      this.arm(chain, exhausted.resetsAtMs - now);
      return;
    }
    // THE RESET HAS COME and the vendor still refuses: the tail's cadence.
    if (chain.mode?.kind === "usage_limit") {
      if (now + VENDOR_ERROR_RETRY_INTERVAL_MS > chain.mode.untilMs) {
        this.giveUp(
          chain,
          LOGGER.message("the vendor kept refusing the turn's usage after the window reset; Zettel stopped retrying and the turn keeps its failure"),
          `the next retry would start past the ${String(USAGE_LIMIT_RETRY_TAIL_MS)}ms after the ${chain.mode.window.window} window reset`,
          { window: chain.mode.window.window, resets_at_ms: chain.mode.window.resetsAtMs },
        );
        return;
      }
      LOGGER.info(
        { chain: chain.id, turn_id: failure.turnId ?? "", window: chain.mode.window.window, delay_ms: VENDOR_ERROR_RETRY_INTERVAL_MS },
        "the usage window has reset but the vendor still refuses; Zettel retries after the interval",
      );
      this.arm(chain, VENDOR_ERROR_RETRY_INTERVAL_MS);
      return;
    }
    const detail = "no window's newest rate-limit event refused a request and is still to reset";
    if (failure.retryable) {
      LOGGER.info({ chain: chain.id, detail }, "the usage-limit failure names no exhausted allowance; it is retried as a vendor error");
      this.retryVendorError(chain, failure);
      return;
    }
    this.end(chain, LOGGER.message("the usage-limit failure names no exhausted allowance to wait for; the turn is not retried"), { detail });
  }

  /** Make CHAIN's next retry DELAY_MS from now: stated with its instant, or as owed once the vendor answered another turn since the failure. */
  private schedule(chain: Chain, delayMs: number): void {
    if (!chain.answered) {
      this.arm(chain, delayMs);
      return;
    }
    this.setTimer(chain, delayMs);
    if (chain.held === undefined) this.stateOwed(chain);
  }

  /** Make CHAIN's next retry DELAY_MS from now, and state it; a held chain states nothing until its hold ends. */
  private arm(chain: Chain, delayMs: number): void {
    const atMs = this.setTimer(chain, delayMs);
    if (chain.held !== undefined) return;
    this.pending = { attempt: chain.retries + 1, atMs, status: chain.status };
    this.deps.state(this.pending);
  }

  /**
   * The one timer: CHAIN's retry is made DELAY_MS from now, or, while a
   * submission holds the chain, that instant is noted for its refusal. It
   * states nothing, and answers the instant.
   */
  private setTimer(chain: Chain, delayMs: number): number {
    this.cancelTimer();
    const atMs = this.deps.nowMs() + delayMs;
    if (chain.held !== undefined) {
      chain.held.due = { kind: "at", atMs };
      return atMs;
    }
    const handle = this.deps.scheduler.setTimeout(() => {
      this.timer = undefined;
      void this.retry(chain, "due");
    }, delayMs);
    this.timer = { handle, atMs };
    return atMs;
  }

  /**
   * State CHAIN's retry as owed once the main agent is free, once however often
   * it is asked for: the busy beat changes nothing a reader acts on.
   */
  private stateOwed(chain: Chain): void {
    if (this.pending !== undefined && "owed" in this.pending) return;
    this.pending = { owed: true, attempt: chain.retries + 1, status: chain.status };
    this.deps.state(this.pending);
  }

  /** State the retry being delivered: still as owed once the vendor answered another turn, since no fault stands. */
  private stateAttempt(chain: Chain): void {
    if (chain.answered) {
      this.stateOwed(chain);
      return;
    }
    this.pending = { attempting: true, attempt: chain.retries + 1, status: chain.status };
    this.deps.state(this.pending);
  }

  /**
   * CHAIN's retry could not be made now: it waits for the network while the
   * fault stands, and otherwise asks again on the busy beat.
   */
  private askAgain(chain: Chain): void {
    if (this.deps.network.faultStands()) this.latch(chain);
    else this.schedule(chain, VENDOR_ERROR_RETRY_BUSY_MS);
  }

  /** Make CHAIN's next retry, set going by TRIGGER. */
  private async retry(chain: Chain, trigger: Trigger): Promise<RetryNowOutcome> {
    if (this.chain !== chain) return { kind: "nothing_scheduled" };
    // ONE DELIVERY AT A TIME: the one awaited decides what comes next.
    if (chain.delivering) return { kind: "busy", detail: "the retry is already being delivered" };
    // NO RETRY IS MADE INTO AN OUTAGE: it waits on the latch, stated as every
    // other retry that waits for the network is.
    if ((chain.answered || trigger === "due") && this.deps.network.faultStands()) {
      this.latch(chain);
      LOGGER.info({ chain: chain.id, trigger }, "the network fault stands; the owed retry waits for it to resolve");
      return { kind: "busy", detail: "the network fault stands" };
    }
    this.latched = false;
    const attempt = chain.retries + 1;
    // THE ATTEMPT IS STATED HERE, where it is made: the footer's "retrying
    // now" is this statement, not its countdown reaching zero (owner ruling,
    // 2026-10-21).
    this.stateAttempt(chain);
    let delivery: ShimPromptDelivery;
    // WHETHER THE FAULT WITHHELD THE PROMPT at the point of submission.
    const network = { withheld: false };
    const stillOwed = (): boolean => {
      if (this.chain !== chain) return false;
      network.withheld = trigger !== "asked" && this.deps.network.faultStands();
      return !network.withheld;
    };
    chain.delivering = true;
    try {
      delivery = await this.deps.deliver(vendorErrorRetryPrompt(attempt), stillOwed);
    } catch (err) {
      const cause = err instanceof Error ? err.message : String(err);
      if (this.chain !== chain) return { kind: "ended", detail: cause };
      const why = LOGGER.message("the vendor refused the retry prompt; Zettel stopped retrying and the turn keeps its failure");
      this.endDelivery(chain, cause, () =>
        this.abandon(chain, { why, cause, level: "error", fields: { attempt } }, () => this.giveUp(chain, why, cause, { attempt })),
      );
      return { kind: "ended", detail: cause };
    } finally {
      chain.delivering = false;
    }
    // A CHAIN ENDED WHILE THE DELIVERY WAS AWAITED (a prompt was submitted, the
    // shim stood down) is not revived by it.
    if (this.chain !== chain) {
      LOGGER.debug({ chain: chain.id, delivery: delivery.kind }, "the retry chain ended while its prompt was being delivered");
      return { kind: "ended", detail: "the retry chain ended while its prompt was being delivered" };
    }
    switch (delivery.kind) {
      case "delivered":
        chain.retries = attempt;
        chain.awaiting = delivery.turnId;
        // WHATEVER A TURN'S END ARMED MEANWHILE is this retry's now.
        chain.answered = false;
        this.clearDue(chain);
        this.unschedule();
        LOGGER.info(
          { chain: chain.id, attempt, turn_id: delivery.turnId, mode: chain.mode?.kind ?? "" },
          "delivered the retry; the main agent continues the failed turn",
        );
        return { kind: "retried" };
      case "busy":
        LOGGER.debug({ chain: chain.id, attempt, detail: delivery.detail }, "the main agent is busy; the retry asks again shortly");
        // A TURN THAT FAILED WHILE THE DELIVERY WAS AWAITED already decided
        // when the retry is made.
        if (this.dueOf(chain) === undefined) this.askAgain(chain);
        return { kind: "busy", detail: delivery.detail };
      case "unavailable":
        if (network.withheld) {
          LOGGER.info({ chain: chain.id, attempt }, "the network fault opened before the retry's prompt was submitted; the retry was not sent");
          if (this.dueOf(chain) === undefined) this.askAgain(chain);
          return { kind: "busy", detail: "the network fault stands" };
        }
        {
          const why = LOGGER.message("the session cannot take the retry prompt; the failed turn keeps its failure");
          this.endDelivery(chain, delivery.detail, () =>
            this.abandon(chain, { why, cause: delivery.detail, level: "error", fields: { attempt, detail: delivery.detail } }, () =>
              this.end(chain, why, { attempt, detail: delivery.detail }),
            ),
          );
        }
        return { kind: "ended", detail: delivery.detail };
    }
  }

  /**
   * End CHAIN, whose retry could not be delivered for CAUSE, by ENDING. While a
   * submission holds the chain its answer comes first: a prompt the vendor
   * takes is what continues the failed turn, and only a refused one leaves the
   * failure standing. CAUSE is recorded here when it waits, since a prompt
   * taken, a rollback or a stand-down ends the chain without running ENDING.
   */
  private endDelivery(chain: Chain, cause: string, ending: () => void): void {
    if (chain.held === undefined) {
      ending();
      return;
    }
    chain.held.ending = ending;
    LOGGER.info(
      { chain: chain.id, attempt: chain.retries + 1, turn_ids: [...this.submitting].join(","), cause },
      "the retry could not be delivered while a prompt is being submitted in its place; the retry chain ends should the vendor refuse that prompt",
    );
  }

  /** The chain ran out: ERROR, because the turn's work is left undone. CAUSE says what ran out. */
  private giveUp(chain: Chain, why: LogMessage, cause: string, fields: Record<string, unknown>): void {
    this.closeChain(undefined);
    LOGGER.error({ chain: chain.id, retries: chain.retries, mode: chain.mode?.kind ?? "", cause, ...fields }, why);
  }

  /**
   * The chain ends before making the retry its failed turn's terminal
   * promised: ERROR, because the turn's work is left undone. The abandonment
   * is STATED, naming that turn, so the feed draws the failure it withheld.
   * A chain whose latest retry already ran made its promise good, and one
   * that promised nothing has nothing to take back: each ends as UNPROMISED
   * says. A stand-down records at INFO, as its end always did: standing down
   * is the shim's own act, and the failure it leaves is drawn. So does a
   * rollback, which is the user's act and leaves no failure behind, and the end
   * of a later turn the vendor answered ({@link endAtTurn}).
   */
  private abandon(chain: Chain, ending: ChainAbandonment, unpromised: () => void): void {
    const { why, cause, level, fields } = ending;
    const promised = chain.awaiting === undefined ? chain.promisedTurn : undefined;
    if (promised === undefined) {
      unpromised();
      return;
    }
    this.closeChain({ abandoned: true, failedTurn: promised, cause });
    const abandoned = { chain: chain.id, retries: chain.retries, mode: chain.mode?.kind ?? "", failed_turn: promised, abandoned: true, ...fields };
    if (level === "error") LOGGER.error({ cause, ...abandoned }, why);
    else LOGGER.info({ cause, ...abandoned }, why);
  }

  private end(chain: Chain, why: LogMessage, fields: Record<string, unknown>): void {
    this.closeChain(undefined);
    LOGGER.info({ chain: chain.id, retries: chain.retries, mode: chain.mode?.kind ?? "", ...fields }, why);
  }

  /**
   * THE ONE WAY A CHAIN ENDS: its timer and latch are dropped, its last
   * statement made (ABANDONED, or that no retry is due), and its standing
   * withdrawn. Every ending (giving up, ending, abandoning) comes through
   * here, so none can leave a timer, a latch or a standing behind.
   */
  private closeChain(abandoned: AbandonedRetry | undefined): void {
    this.cancelTimer();
    this.latched = false;
    if (abandoned === undefined) {
      this.unschedule();
    } else {
      this.pending = abandoned;
      this.deps.state(abandoned);
    }
    this.chain = undefined;
    this.deps.standing(false);
  }

  private cancelTimer(): void {
    if (this.timer === undefined) return;
    this.deps.scheduler.clearTimeout(this.timer.handle);
    this.timer = undefined;
  }

  /** Drop whatever CHAIN's next retry waits for: the timer, the latch, or what its hold noted. */
  private clearDue(chain: Chain): void {
    this.cancelTimer();
    this.latched = false;
    if (chain.held !== undefined) chain.held.due = undefined;
  }

  /** State that no retry is due, once, when one was. */
  private unschedule(): void {
    if (this.pending === undefined) return;
    this.pending = undefined;
    this.deps.state(undefined);
  }

  /** What keeps this from being handed over now, or absence: a chain's next step is a timer of this process. */
  get uncarried(): string | undefined {
    return this.chain === undefined ? undefined : "a failed turn waits for its retry";
  }

  /** The state a detaching shim hands over (engine/carry.ts). */
  carry() {
    return { nextChainId: this.nextChainId };
  }

  /** Take over the state {@link carry} answered in the shim before this one. */
  adopt(carried: ReturnType<VendorErrorRetry["carry"]>): void {
    ({ nextChainId: this.nextChainId } = carried);
  }
}

/** Whether a terminal is a turn that ran to its end: a success nobody interrupted. */
function completed(frame: conversationv1.AgentFrame): boolean {
  return frame.result.case === "success" && frame.result.value.outcome.case !== "interrupted";
}

/**
 * The `unmodeled` types waiting can cure: a failure that stated no status
 * (the connection itself failed), a timeout or conflict, and every 5xx. The
 * set the vendor's own retry made, so turning its retries off retries nothing
 * less.
 */
function retryableUnmodeled(type: string): boolean {
  return type === "unknown" || type === "http_408" || type === "http_409" || /^http_5\d\d$/.test(type);
}

/**
 * Whether a terminal is an API failure waiting can cure. A refusal of the
 * request itself (malformed, too large, unauthorized, unpaid, a model that
 * does not exist, too much output asked for) fails the same way however
 * often it is sent, so it is never retried.
 */
export function isRetryableApiFailure(frame: conversationv1.AgentFrame): boolean {
  if (frame.result.case !== "failure") return false;
  const failure = frame.result.value.failure;
  if (failure.case !== "apiRequestFailed") return false;
  const kind = failure.value.kind;
  switch (kind.case) {
    case "overloaded":
    case "internal":
    case "rateLimited":
    case "unreachable":
      return true;
    case "unmodeled":
      return retryableUnmodeled(kind.value.type);
    case "invalidRequest":
    case "authenticationFailed":
    case "permissionDenied":
    case "notFound":
    case "requestTooLarge":
    case "billingError":
    case "oauthOrgNotAllowed":
    case "maxOutputTokens":
      return false;
    case undefined:
      throw new Error("an api_request_failed terminal carries no kind");
  }
}

/** The failure a terminal ended on, in the vendor's words, for the schedule's line. */
function failureStatus(frame: conversationv1.AgentFrame): string {
  if (frame.result.case !== "failure") return "";
  const failure = frame.result.value;
  if (failure.failure.case === "apiRequestFailed") return failure.failure.value.message;
  return failure.errors[failure.errors.length - 1] ?? failure.failure.case ?? "";
}

/** Whether a terminal is an API request that never reached the API. */
function isUnreachable(frame: conversationv1.AgentFrame): boolean {
  if (frame.result.case !== "failure") return false;
  const failure = frame.result.value.failure;
  return failure.case === "apiRequestFailed" && failure.value.kind.case === "unreachable";
}

/**
 * Whether a terminal is a usage limit: the set the daemon's footer resolves
 * to `vendor_fault · usage_limit` (daemon resolve/footer/chips.go).
 */
function isUsageLimit(frame: conversationv1.AgentFrame): boolean {
  if (frame.result.case !== "failure") return false;
  const failure = frame.result.value.failure;
  switch (failure.case) {
    case "apiRequestFailed":
      return failure.value.kind.case === "rateLimited";
    case "blockingLimit":
    case "rapidRefillBreaker":
      return true;
    default:
      return false;
  }
}

/**
 * Stamps PROMISE onto a failed terminal (AgentFailure.retry_promised). A
 * promise for a terminal that is no failure is a defect of the caller, and
 * throws.
 */
export function stampRetryPromise(frame: conversationv1.AgentFrame, promise: RetryPromise): void {
  if (frame.result.case !== "failure") {
    throw new Error(`a retry was promised to a terminal that is no failure (${String(frame.result.case)})`);
  }
  frame.result.value.retryPromised = create(conversationv1.AgentFailureRetryPromisedSchema, { attempt: promise.attempt });
}

/** The schedule as the session stream states it: the next retry, the one waiting for the network, the one owed once the main agent is free, the one being made, an abandoned one, or none. */
export function vendorErrorRetryUpdate(stated: StatedRetry | undefined): conversationv1.SessionUpdate {
  return create(conversationv1.SessionUpdateSchema, {
    update: {
      case: "vendorErrorRetry",
      value: create(conversationv1.SessionVendorErrorRetrySchema, { stated: statedArm(stated) }),
    },
  });
}

/** The `SessionVendorErrorRetry.stated` arm for STATED; unset when none is pending. */
function statedArm(stated: StatedRetry | undefined): conversationv1.SessionVendorErrorRetry["stated"] {
  if (stated === undefined) return { case: undefined };
  if ("abandoned" in stated) {
    return {
      case: "abandoned",
      value: create(conversationv1.SessionVendorErrorRetryAbandonedSchema, {
        failedTurn: create(conversationv1.TurnIdSchema, { value: stated.failedTurn }),
        cause: stated.cause,
      }),
    };
  }
  if ("attempting" in stated) {
    return {
      case: "attempting",
      value: create(conversationv1.SessionVendorErrorRetryAttemptingSchema, { attempt: stated.attempt, status: stated.status }),
    };
  }
  if ("awaitingNetwork" in stated) {
    return {
      case: "awaitingNetwork",
      value: create(conversationv1.SessionVendorErrorRetryAwaitingNetworkSchema, { attempt: stated.attempt, status: stated.status }),
    };
  }
  if ("owed" in stated) {
    return {
      case: "owed",
      value: create(conversationv1.SessionVendorErrorRetryOwedSchema, { attempt: stated.attempt, status: stated.status }),
    };
  }
  return {
    case: "scheduled",
    value: create(conversationv1.SessionVendorErrorRetryScheduledSchema, {
      attempt: stated.attempt,
      nextAttemptAtMs: BigInt(stated.atMs),
      status: stated.status,
    }),
  };
}

/** shim.v1.RetryVendorErrorNow's answer for OUTCOME. */
export function retryVendorErrorNowResponse(outcome: RetryNowOutcome): shimv1.RetryVendorErrorNowResponse {
  const arm = ((): shimv1.RetryVendorErrorNowResponse["outcome"] => {
    switch (outcome.kind) {
      case "retried":
        return { case: "retried", value: create(shimv1.RetryVendorErrorNowRetriedSchema, {}) };
      case "nothing_scheduled":
        return { case: "nothingScheduled", value: create(shimv1.RetryVendorErrorNowNothingScheduledSchema, {}) };
      case "busy":
        return { case: "busy", value: create(shimv1.RetryVendorErrorNowBusySchema, { detail: outcome.detail }) };
      case "ended":
        return { case: "ended", value: create(shimv1.RetryVendorErrorNowEndedSchema, { detail: outcome.detail }) };
    }
  })();
  return create(shimv1.RetryVendorErrorNowResponseSchema, { outcome: arm });
}
