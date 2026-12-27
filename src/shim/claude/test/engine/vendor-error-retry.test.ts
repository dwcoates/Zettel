/**
 * test/engine/vendor-error-retry.test.ts — which failed turns are retried,
 * the vendor-error cadence and its window, the schedule stated on the session
 * stream, the retry asked for now, the usage-limit wait for the
 * exhausted window's reset and its tail, and how a chain ends.
 *
 * No clock and no vendor: the scheduler is fired by hand, `nowMs` is a
 * variable, and delivery and the usage reading are scripted.
 */
import { overTheWire } from "../over-the-wire.js";
import { readFileSync } from "node:fs";
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import {
  USAGE_LIMIT_RETRY_TAIL_MS,
  VENDOR_ERROR_RETRY_BUSY_MS,
  VENDOR_ERROR_RETRY_INTERVAL_MS,
  VENDOR_ERROR_RETRY_WINDOW_MS,
  VendorErrorRetry,
  exhaustedWindow,
  isRetryableApiFailure,
  retryVendorErrorNowResponse,
  stampRetryPromise,
  vendorErrorRetryUpdate,
  type StatedRetry,
  type RateLimitReading,
} from "../../src/engine/vendor-error-retry.js";
import { isVendorErrorRetryPrompt, vendorErrorRetryPrompt } from "../../src/engine/vendor-error-retry-prompt.js";
import type { ShimPromptDelivery } from "../../src/engine/shim-prompt.js";
import { conversationv1, shimv1 } from "../../src/proto.js";
import { ManualScheduler } from "./fakes.js";
import { logRecordsSince, logSinkMark, type LogRecord } from "../log-records.js";

const MINUTE = 60_000;
const START = 1_000_000_000;

// ---------------------------------------------------------------------------
// Builders
// ---------------------------------------------------------------------------

function frame(result: conversationv1.AgentFrame["result"]): conversationv1.AgentFrame {
  return create(conversationv1.AgentFrameSchema, { result });
}

function failed(failure: conversationv1.AgentFailure["failure"]): conversationv1.AgentFrame {
  return frame({ case: "failure", value: create(conversationv1.AgentFailureSchema, { failure }) });
}

function apiFailed(kind: conversationv1.ApiRequestFailed["kind"]): conversationv1.AgentFrame {
  return failed({
    case: "apiRequestFailed",
    value: create(conversationv1.ApiRequestFailedSchema, { message: "API Error", kind }),
  });
}

const unmodeled = (type: string): conversationv1.AgentFrame =>
  apiFailed({ case: "unmodeled", value: create(conversationv1.ApiUnmodeledErrorSchema, { type }) });

const OVERLOADED = apiFailed({ case: "overloaded", value: create(conversationv1.ApiOverloadedSchema, {}) });
const UNREACHABLE = apiFailed({ case: "unreachable", value: create(conversationv1.ApiUnreachableSchema, { code: "ENOTFOUND" }) });
const RATE_LIMITED = apiFailed({ case: "rateLimited", value: create(conversationv1.ApiRateLimitedSchema, {}) });
const INVALID_REQUEST = apiFailed({ case: "invalidRequest", value: create(conversationv1.ApiInvalidRequestSchema, {}) });
const BLOCKING_LIMIT = failed({ case: "blockingLimit", value: create(conversationv1.AgentStoppedAtBlockingLimitSchema, {}) });
const MODEL_ERROR = failed({ case: "modelError", value: create(conversationv1.AgentModelErrorSchema, {}) });
const COMPLETED = frame({
  case: "success",
  value: create(conversationv1.AgentSuccessSchema, {
    outcome: { case: "completed", value: create(conversationv1.AgentCompletedSchema, {}) },
  }),
});

interface WindowAt {
  readonly utilization: number;
  readonly resetsAtMs: number;
}

/** Each window's newest rate-limit event: a window at its limit refused the request. */
function usage(windows: Partial<Record<"five_hour" | "seven_day" | "seven_day_opus", WindowAt>>): readonly RateLimitReading[] {
  return Object.entries(windows).map(([name, at]) => ({
    name,
    status: at.utilization >= 100 ? "rejected" : "allowed",
    resetsAtMs: at.resetsAtMs,
  }));
}

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

interface Harness {
  readonly retry: VendorErrorRetry;
  readonly scheduler: ManualScheduler;
  readonly clock: { now: number };
  readonly prompts: string[];
  /** Every schedule the chain stated, in order. */
  readonly states: (StatedRetry | undefined)[];
  /** The last statement standing when each prompt was delivered. */
  readonly statedAtDelivery: (StatedRetry | undefined)[];
  delivery: ShimPromptDelivery | Error | Promise<ShimPromptDelivery>;
  /** Whether the latest delivery's prompt is still owed, as the deliverer asks it. */
  stillOwed: () => boolean;
  reading: readonly RateLimitReading[];
  readings: number;
  /** Every standing the chain told, in order: true as one opens, false as it ends. */
  readonly standings: boolean[];
  /** Whether the session's network fault stands, as the retry reads it. */
  faultStanding: boolean;
  /** Every network fault the retry stood, by its detail. */
  readonly stoodFaults: string[];
}

function harness(): Harness {
  const scheduler = new ManualScheduler();
  const clock = { now: START };
  const prompts: string[] = [];
  const states: (StatedRetry | undefined)[] = [];
  const statedAtDelivery: (StatedRetry | undefined)[] = [];
  const standings: boolean[] = [];
  const h: Harness = {
    standings,
    scheduler,
    clock,
    prompts,
    states,
    statedAtDelivery,
    delivery: { kind: "delivered", turnId: "retry-1" },
    stillOwed: () => false,
    reading: usage({}),
    readings: 0,
    faultStanding: false,
    stoodFaults: [],
    retry: new VendorErrorRetry({
      deliver: (prompt, stillOwed) => {
        prompts.push(prompt);
        h.stillOwed = stillOwed;
        statedAtDelivery.push(states.at(-1));
        const answer = h.delivery;
        return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
      },
      state: (scheduled) => {
        states.push(scheduled);
      },
      standing: (stands) => {
        standings.push(stands);
      },
      readLimits: () => {
        h.readings += 1;
        return h.reading;
      },
      network: {
        faultStands: () => h.faultStanding,
        standFault: (detail) => {
          h.stoodFaults.push(detail);
          h.faultStanding = true;
        },
      },
      nowMs: () => clock.now,
      scheduler,
    }),
  };
  return h;
}

/** Let every queued promise continuation run. */
async function settle(): Promise<void> {
  for (let i = 0; i < 10; i++) await Promise.resolve();
}

/** A turn the vendor failed with TERMINAL. */
async function failedTurnEnds(h: Harness, turnId: string | undefined, terminal = OVERLOADED): Promise<void> {
  h.retry.turnEnded(turnId, terminal);
  await settle();
}

/** Fire the pending retry and let its delivery settle. */
async function fire(h: Harness): Promise<void> {
  h.scheduler.fireTimeout();
  await settle();
}

/** A submission the vendor takes at once. */
const taken = (): Promise<void> => Promise.resolve();

const REFUSAL = "the vendor held the message";

/** A prompt being submitted in the retry's place, until the test settles it. */
interface Submission {
  /** The vendor takes the prompt. */
  readonly take: () => Promise<void>;
  /** The vendor refuses the prompt, as {@link REFUSAL}. */
  readonly refuse: () => Promise<void>;
  /** What the submission came to for its caller. */
  readonly answer: Promise<string>;
}

/** Submit TURN_ID's prompt, leaving the vendor's answer to the test. */
function submitting(h: Harness, turnId: string): Submission {
  let resolve: () => void = () => undefined;
  let reject: (cause: Error) => void = () => undefined;
  const vendor = new Promise<void>((onTaken, onRefused) => {
    resolve = onTaken;
    reject = onRefused;
  });
  const answer = h.retry.yieldTo(turnId, () => vendor).then(
    () => "taken",
    (err: unknown) => (err instanceof Error ? err.message : String(err)),
  );
  return {
    take: async () => {
      resolve();
      await settle();
    },
    refuse: async () => {
      reject(new Error(REFUSAL));
      await settle();
    },
    answer,
  };
}

/** A delivery left to the test: set it as the harness's, and settle it with `land`. */
function heldDelivery(h: Harness): { readonly land: (delivery: ShimPromptDelivery | Error) => Promise<void> } {
  let resolve: (delivery: ShimPromptDelivery) => void = () => undefined;
  let reject: (cause: Error) => void = () => undefined;
  h.delivery = new Promise<ShimPromptDelivery>((onLanded, onFailed) => {
    resolve = onLanded;
    reject = onFailed;
  });
  return {
    land: async (delivery) => {
      if (delivery instanceof Error) reject(delivery);
      else resolve(delivery);
      await settle();
    },
  };
}

const recordsSaying = (records: LogRecord[], message: string): LogRecord[] =>
  records.filter((record) => record.message === message);

// ---------------------------------------------------------------------------
// The prompt
// ---------------------------------------------------------------------------

describe("the retry prompt", () => {
  it("is recognized as the shim's own", () => {
    // Act
    const prompt = vendorErrorRetryPrompt(3);

    // Assert
    expect(isVendorErrorRetryPrompt(prompt)).toBe(true);
  });

  it("names its attempt", () => {
    // Act
    const prompt = vendorErrorRetryPrompt(3);

    // Assert
    expect(prompt).toContain("automatic retry 3");
  });

  it("does not claim an ordinary prompt", () => {
    // Act
    const claimed = isVendorErrorRetryPrompt("continue please");

    // Assert
    expect(claimed).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// The exhausted window
// ---------------------------------------------------------------------------

describe("exhaustedWindow", () => {
  const cases: { name: string; usage: readonly RateLimitReading[]; expected: ReturnType<typeof exhaustedWindow> }[] = [
    {
      name: "an exhausted session window answers its reset",
      usage: usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } }),
      expected: { window: "session", name: "five_hour", resetsAtMs: START + 76 * MINUTE },
    },
    {
      name: "an exhausted weekly window answers its reset",
      usage: usage({
        five_hour: { utilization: 20, resetsAtMs: START + 60 * MINUTE },
        seven_day: { utilization: 100, resetsAtMs: START + 3 * 24 * 60 * MINUTE },
      }),
      expected: { window: "weekly", name: "seven_day", resetsAtMs: START + 3 * 24 * 60 * MINUTE },
    },
    {
      name: "a model's weekly window counts as weekly",
      usage: usage({ seven_day_opus: { utilization: 100, resetsAtMs: START + 90 * MINUTE } }),
      expected: { window: "weekly", name: "seven_day_opus", resetsAtMs: START + 90 * MINUTE },
    },
    {
      name: "of two exhausted windows the later reset answers",
      usage: usage({
        five_hour: { utilization: 100, resetsAtMs: START + 60 * MINUTE },
        seven_day: { utilization: 100, resetsAtMs: START + 600 * MINUTE },
      }),
      expected: { window: "weekly", name: "seven_day", resetsAtMs: START + 600 * MINUTE },
    },
    {
      name: "a window whose newest event allowed the request is not exhausted",
      usage: usage({ five_hour: { utilization: 99.9, resetsAtMs: START + 60 * MINUTE } }),
      expected: undefined,
    },
    {
      name: "an exhausted window whose reset has passed is not waited for",
      usage: usage({ five_hour: { utilization: 100, resetsAtMs: START - MINUTE } }),
      expected: undefined,
    },
    {
      name: "a session that saw no rate-limit event has no exhausted window",
      usage: [],
      expected: undefined,
    },
  ];

  it.each(cases)("$name", ({ usage: sampled, expected }) => {
    // Act
    const exhausted = exhaustedWindow(sampled, START);

    // Assert
    expect(exhausted).toEqual(expected);
  });
});

// ---------------------------------------------------------------------------
// Which failures open a chain
// ---------------------------------------------------------------------------

describe("a failed turn", () => {
  it("opens a chain on a retryable API failure", async () => {
    // Arrange
    const h = harness();

    // Act
    await failedTurnEnds(h, "turn-1");

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("opens no chain for an API refusal of the request itself", () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.turnEnded("turn-1", INVALID_REQUEST);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it("opens no chain for a failure that is not an API failure", () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.turnEnded("turn-1", MODEL_ERROR);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it("opens no chain for a completed turn", () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.turnEnded("turn-1", COMPLETED);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it("records the chain opening", async () => {
    // Arrange
    const h = harness();
    const before = logSinkMark();

    // Act
    await failedTurnEnds(h, "turn-1");

    // Assert
    const opened = recordsSaying(logRecordsSince(before), "the turn ended on a failure Zettel retries; a retry chain opened");
    expect(opened.map((record) => record.context["turn_id"])).toEqual(["turn-1"]);
  });
});

// ---------------------------------------------------------------------------
// The vendor-error cadence
// ---------------------------------------------------------------------------

describe("the vendor-error cadence", () => {
  it("delivers the first retry when the interval elapses", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await fire(h);

    // Assert
    expect(h.prompts).toEqual([vendorErrorRetryPrompt(1)]);
  });

  it("schedules the next retry when the retried turn fails the same way", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now += 10 * MINUTE;

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("numbers each delivered retry", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    await failedTurnEnds(h, "retry-1");
    h.delivery = { kind: "delivered", turnId: "retry-2" };

    // Act
    await fire(h);

    // Assert
    expect(h.prompts).toEqual([vendorErrorRetryPrompt(1), vendorErrorRetryPrompt(2)]);
  });

  it("ends the chain when the retried turn is answered", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.turnEnded("retry-1", COMPLETED);

    // Assert
    expect({ standing: h.retry.standing(), scheduled: h.retry.scheduled() }).toEqual({ standing: false, scheduled: false });
  });

  it("tells its standing as a chain opens and as it ends", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.turnEnded("retry-1", COMPLETED);

    // Assert: open once, then ended -- never ended while it stood between attempts.
    expect(h.standings).toEqual([true, false]);
  });

  it("tells its end when it gives up", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now += VENDOR_ERROR_RETRY_WINDOW_MS;

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    expect(h.standings).toEqual([true, false]);
  });

  it("ends the chain when the retried turn fails on a refusal", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.turnEnded("retry-1", INVALID_REQUEST);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it("is not moved by another turn's end while the retry runs", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.turnEnded("vendor-turn", COMPLETED);
    h.retry.turnEnded("retry-1", COMPLETED);

    // Assert: the retry's own end still ended it, as answered.
    expect(h.retry.standing()).toBe(false);
  });

  it("keeps waiting for the retry it delivered when another turn ends first", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.turnEnded("vendor-turn", COMPLETED);

    // Assert
    expect(h.retry.standing()).toBe(true);
  });

  it("is not moved by another turn's end while the retry waits to be delivered", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    h.retry.turnEnded("vendor-turn", COMPLETED);

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("measures the window from the chain's first failure", async () => {
    // Arrange: the chain's first failure is two hours ago, less a few seconds.
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now += VENDOR_ERROR_RETRY_WINDOW_MS - 5_000;

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    expect(h.scheduler.pendingTimeout()).toBeUndefined();
  });

  it("makes the last retry that starts inside the window", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now += VENDOR_ERROR_RETRY_WINDOW_MS - VENDOR_ERROR_RETRY_INTERVAL_MS;

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("gives up at ERROR once the window is spent", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now += VENDOR_ERROR_RETRY_WINDOW_MS;
    const before = logSinkMark();

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the vendor kept failing the turn for the whole retry window; Zettel stopped retrying and the turn keeps its failure",
    );
    expect(records.map((record) => ({ level: record.level, retries: record.context["retries"] }))).toEqual([
      { level: "error", retries: 1 },
    ]);
  });

  it("leaves no chain once the window is spent", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now += VENDOR_ERROR_RETRY_WINDOW_MS;

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    expect(h.retry.standing()).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// Delivery
// ---------------------------------------------------------------------------

describe("delivering a retry", () => {
  it("asks again shortly while the main agent is busy", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = { kind: "busy", detail: "a keep-alive turn is open" };

    // Act
    await fire(h);

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_BUSY_MS);
  });

  it("ends the chain when the session can never take the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = { kind: "unavailable", detail: "the session is standing down" };

    // Act
    await fire(h);

    // Assert
    expect({ standing: h.retry.standing(), scheduled: h.retry.scheduled() }).toEqual({ standing: false, scheduled: false });
  });

  it("gives up at ERROR when the vendor refuses the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the prompt queue is closed");
    const before = logSinkMark();

    // Act
    await fire(h);

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the vendor refused the retry prompt; Zettel stopped retrying and the turn keeps its failure",
    );
    expect(records.map((record) => ({ level: record.level, cause: record.context["cause"] }))).toEqual([
      { level: "error", cause: "the prompt queue is closed" },
    ]);
  });

  it("leaves no chain when the vendor refuses the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the prompt queue is closed");

    // Act
    await fire(h);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it("is not revived by a delivery that lands after the chain ended", async () => {
    // Arrange
    const scheduler = new ManualScheduler();
    let release: (delivery: ShimPromptDelivery) => void = () => undefined;
    const pending = new Promise<ShimPromptDelivery>((resolve) => {
      release = resolve;
    });
    const retry = new VendorErrorRetry({
      deliver: () => pending,
      state: () => undefined,
      standing: () => undefined,
      readLimits: () => [],
      network: { faultStands: () => false, standFault: () => undefined },
      nowMs: () => START,
      scheduler,
    });
    retry.turnEnded("turn-1", OVERLOADED);
    scheduler.fireTimeout();
    await retry.yieldTo("turn-2", taken);

    // Act
    release({ kind: "delivered", turnId: "retry-1" });
    await settle();

    // Assert
    expect(retry.standing()).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// The usage-limit wait
// ---------------------------------------------------------------------------

describe("a usage-limit failure", () => {
  it("retries when the exhausted session window resets", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });

    // Act
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(76 * MINUTE);
  });

  it("retries when the exhausted weekly window resets", async () => {
    // Arrange
    const h = harness();
    const weeklyReset = START + 2 * 24 * 60 * MINUTE;
    h.reading = usage({
        five_hour: { utilization: 30, resetsAtMs: START + 60 * MINUTE },
        seven_day: { utilization: 100, resetsAtMs: weeklyReset },
      });

    // Act
    h.retry.turnEnded("turn-1", RATE_LIMITED);
    await settle();

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(weeklyReset - START);
  });

  it("waits for the reset of a 429 with an exhausted window", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });

    // Act
    await failedTurnEnds(h, "turn-1", RATE_LIMITED);

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(76 * MINUTE);
  });

  it("reads the account's usage after the failure", async () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    expect(h.readings).toBe(1);
  });

  it("does not read the usage for a failure that is not a usage limit", async () => {
    // Arrange
    const h = harness();

    // Act
    await failedTurnEnds(h, "turn-1");

    // Assert
    expect(h.readings).toBe(0);
  });

  it("retries every interval after the reset while the vendor still refuses", async () => {
    // Arrange
    const h = harness();
    const reset = START + 76 * MINUTE;
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: reset } });
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();
    h.clock.now = reset;
    await fire(h);

    // Act
    h.retry.turnEnded("retry-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("gives up at ERROR once the tail after the reset is spent", async () => {
    // Arrange
    const h = harness();
    const reset = START + 76 * MINUTE;
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: reset } });
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();
    h.clock.now = reset + USAGE_LIMIT_RETRY_TAIL_MS - VENDOR_ERROR_RETRY_INTERVAL_MS / 2;
    await fire(h);
    const before = logSinkMark();

    // Act
    h.retry.turnEnded("retry-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the vendor kept refusing the turn's usage after the window reset; Zettel stopped retrying and the turn keeps its failure",
    );
    expect(records.map((record) => ({ level: record.level, window: record.context["window"] }))).toEqual([
      { level: "error", window: "session" },
    ]);
  });

  it("waits for a later reset the fresh reading names", async () => {
    // Arrange: the session window resets, and the weekly one is now the exhausted one.
    const h = harness();
    const reset = START + 76 * MINUTE;
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: reset } });
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();
    h.clock.now = reset;
    await fire(h);
    const weeklyReset = reset + 24 * 60 * MINUTE;
    h.reading = usage({ seven_day: { utilization: 100, resetsAtMs: weeklyReset } });

    // Act
    h.retry.turnEnded("retry-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(weeklyReset - reset);
  });

  it("retries a 429 with no exhausted window as a vendor error", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 40, resetsAtMs: START + 60 * MINUTE } });

    // Act
    await failedTurnEnds(h, "turn-1", RATE_LIMITED);

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("does not retry a blocking limit with no exhausted window", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 40, resetsAtMs: START + 60 * MINUTE } });

    // Act
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    expect({ standing: h.retry.standing(), scheduled: h.retry.scheduled() }).toEqual({ standing: false, scheduled: false });
  });

  it("records why it is not retried when no rate-limit event refused a request", async () => {
    // Arrange
    const h = harness();
    h.reading = [];
    const before = logSinkMark();

    // Act
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the usage-limit failure names no exhausted allowance to wait for; the turn is not retried",
    );
    expect(records.map((record) => record.context["detail"])).toEqual([
      "no window's newest rate-limit event refused a request and is still to reset",
    ]);
  });

  it("is not scheduled once a prompt is submitted after the usage-limit failure", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);

    // Act
    await h.retry.yieldTo("turn-2", taken);
    await settle();

    // Assert
    expect(h.scheduler.pendingTimeout()).toBeUndefined();
  });
});

// ---------------------------------------------------------------------------
// How a chain ends
// ---------------------------------------------------------------------------

describe("ending a chain", () => {
  it("yields to a submitted prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await h.retry.yieldTo("turn-2", taken);

    // Assert
    expect({ standing: h.retry.standing(), scheduled: h.retry.scheduled() }).toEqual({ standing: false, scheduled: false });
  });

  it("opens a fresh chain when the submitted prompt fails the same way", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await h.retry.yieldTo("turn-2", taken);

    // Act
    await failedTurnEnds(h, "turn-2");

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("cancels the pending retry at stand-down", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    h.retry.stop("the session stood down");

    // Assert
    expect(h.scheduler.pendingTimeout()).toBeUndefined();
  });

  it("records the abandoned chain at stand-down", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const before = logSinkMark();

    // Act
    h.retry.stop("the session stood down");

    // Assert
    const records = recordsSaying(logRecordsSince(before), "the shim is standing down; the failed turn keeps its failure");
    expect(records.map((record) => record.context["reason"])).toEqual(["the session stood down"]);
  });

  it("opens nothing after stand-down", async () => {
    // Arrange
    const h = harness();
    h.retry.stop("the session stood down");

    // Act
    await failedTurnEnds(h, "turn-1");

    // Assert
    expect(h.retry.standing()).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// A prompt submitted in the retry's place
// ---------------------------------------------------------------------------

describe("a prompt submitted in the retry's place", () => {
  const TAKEN = "a prompt was submitted; the retry chain yields to it";
  const REFUSED = "the vendor refused the prompt submitted in the retry's place; the retry chain goes on";
  const FIRST: StatedRetry = { attempt: 1, atMs: START + VENDOR_ERROR_RETRY_INTERVAL_MS, status: "API Error" };
  const AWAITING: StatedRetry = { awaitingNetwork: true, attempt: 1, status: "API Error" };
  const ATTEMPTING: StatedRetry = { attempting: true, attempt: 1, status: "API Error" };
  const OWED: StatedRetry = { owed: true, attempt: 1, status: "API Error" };

  /** A chain whose first retry waits out its interval. */
  async function scheduledChain(): Promise<Harness> {
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    return h;
  }

  /** A chain whose first retry waits for the network. */
  async function latchedChain(): Promise<Harness> {
    const h = harness();
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    return h;
  }

  /** A chain whose first retry is being delivered, its delivery left to the test. */
  async function deliveringChain(): Promise<{ h: Harness; land: (delivery: ShimPromptDelivery | Error) => Promise<void> }> {
    const h = await scheduledChain();
    const { land } = heldDelivery(h);
    await fire(h);
    return { h, land };
  }

  describe("while the vendor has not answered", () => {
    it("stands no timer", async () => {
      // Arrange
      const h = await scheduledChain();

      // Act
      submitting(h, "turn-2");

      // Assert
      expect(h.scheduler.pendingTimeout()).toBeUndefined();
    });

    it("states that no retry is due", async () => {
      // Arrange
      const h = await scheduledChain();

      // Act
      submitting(h, "turn-2");

      // Assert
      expect(h.states).toEqual([FIRST, undefined]);
    });

    it("keeps the chain standing", async () => {
      // Arrange
      const h = await scheduledChain();

      // Act
      submitting(h, "turn-2");

      // Assert
      expect([h.retry.standing(), h.standings]).toEqual([true, [true]]);
    });

    it("makes no retry off the latch when the network fault resolves", async () => {
      // Arrange
      const h = await latchedChain();
      submitting(h, "turn-2");

      // Act
      h.faultStanding = false;
      h.retry.networkFaultResolved();
      await settle();

      // Assert
      expect(h.prompts).toEqual([]);
    });

    it("makes no retry asked for now", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      const outcome = await h.retry.retryNow();

      // Assert
      expect([outcome, h.prompts]).toEqual([{ kind: "nothing_scheduled" }, []]);
    });

    it("records the hold", async () => {
      // Arrange
      const h = await scheduledChain();
      const before = logSinkMark();

      // Act
      submitting(h, "turn-2");

      // Assert
      const records = recordsSaying(
        logRecordsSince(before),
        "a prompt is being submitted; the retry chain is held until the vendor takes or refuses it",
      );
      expect(records.map(({ level, context }) => [level, context["turn_id"], context["due"]])).toEqual([["debug", "turn-2", "at"]]);
    });
  });

  describe("taken by the vendor", () => {
    it("ends the chain", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");

      // Act
      await submission.take();

      // Assert
      expect([await submission.answer, h.retry.standing(), h.standings]).toEqual(["taken", false, [true, false]]);
    });

    it("records the end with its turn", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      const before = logSinkMark();

      // Act
      await submission.take();

      // Assert
      expect(recordsSaying(logRecordsSince(before), TAKEN).map(({ level, context }) => [level, context["turn_id"]])).toEqual([["info", "turn-2"]]);
    });

    it("is proven by its turn's end, whose own failure opens a fresh chain", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      const promise = h.retry.turnEnded("turn-2", OVERLOADED);

      // Assert
      expect([promise, h.standings]).toEqual([{ attempt: 1 }, [true, false, true]]);
    });

    it("leaves the fresh chain alone when the submission answers after its turn's end", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.retry.turnEnded("turn-2", OVERLOADED);

      // Act
      await submission.take();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
    });
  });

  describe("refused by the vendor", () => {
    it("is answered to its caller as the vendor's refusal", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");

      // Act
      await submission.refuse();

      // Assert
      expect(await submission.answer).toBe(REFUSAL);
    });

    it("is answered the same with no chain standing", async () => {
      // Arrange
      const h = harness();
      const submission = submitting(h, "turn-2");

      // Act
      await submission.refuse();

      // Assert
      expect([await submission.answer, h.states]).toEqual([REFUSAL, []]);
    });

    it("leaves a scheduled retry its own instant", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.clock.now = START + 10_000;

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_INTERVAL_MS - 10_000, FIRST]);
    });

    it("leaves a usage-limit retry at its window's reset when the probe answered during the submission", async () => {
      // Arrange
      const h = harness();
      h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });
      await failedTurnEnds(h, "turn-1", BLOCKING_LIMIT);
      const submission = submitting(h, "turn-2");
      h.retry.networkRecovered();

      // Act
      await submission.refuse();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(76 * MINUTE);
    });

    it("makes a retry whose instant passed during the submission due at once", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.clock.now = START + VENDOR_ERROR_RETRY_INTERVAL_MS + 1;

      // Act
      await submission.refuse();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(0);
    });

    it("delivers the retry it left standing", async () => {
      // Arrange
      const h = await scheduledChain();
      await submitting(h, "turn-2").refuse();

      // Act
      await fire(h);

      // Assert
      expect(h.prompts).toEqual([vendorErrorRetryPrompt(1)]);
    });

    it("leaves a usage-limit retry at its window's reset, whatever the network does", async () => {
      // Arrange
      const h = harness();
      h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });
      await failedTurnEnds(h, "turn-1", BLOCKING_LIMIT);
      const submission = submitting(h, "turn-2");
      h.faultStanding = true;

      // Act
      await submission.refuse();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(76 * MINUTE);
    });

    it("leaves a retry waiting for the network on the latch", async () => {
      // Arrange
      const h = await latchedChain();
      const submission = submitting(h, "turn-2");

      // Act
      await submission.refuse();

      // Assert
      expect([h.retry.awaitingNetwork(), h.scheduler.pendingTimeout(), h.states.at(-1)]).toEqual([true, undefined, AWAITING]);
    });

    it("makes the retry that waited for the network due at once when the fault resolved during the submission", async () => {
      // Arrange
      const h = await latchedChain();
      const submission = submitting(h, "turn-2");
      h.faultStanding = false;
      h.retry.networkFaultResolved();

      // Act
      await submission.refuse();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(0);
    });

    it("moves a scheduled retry onto the latch when the fault opened during the submission", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.faultStanding = true;
      h.retry.networkFaultOpened();

      // Act
      await submission.refuse();

      // Assert
      expect([h.retry.awaitingNetwork(), h.scheduler.pendingTimeout()]).toEqual([true, undefined]);
    });

    it("makes a scheduled retry due at once when the probe answered during the submission", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.retry.networkRecovered();

      // Act
      await submission.refuse();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(0);
    });

    it("records the probe's answer that made the held retry due", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");
      const before = logSinkMark();

      // Act
      h.retry.networkRecovered();

      // Assert
      const records = recordsSaying(
        logRecordsSince(before),
        "the API is reachable again; the held retry is due at once, should its prompt be refused",
      );
      expect(records.map(({ level, context }) => [level, context["turn_ids"]])).toEqual([["debug", "turn-2"]]);
    });

    it("leaves a retry running as a turn to that turn's end", async () => {
      // Arrange
      const h = await scheduledChain();
      await fire(h);
      await submitting(h, "turn-2").refuse();

      // Act
      await failedTurnEnds(h, "retry-1");

      // Assert
      expect(h.states.at(-1)).toEqual({ attempt: 2, atMs: START + VENDOR_ERROR_RETRY_INTERVAL_MS, status: "API Error" });
    });

    it("schedules the next retry when the running one failed during the submission", async () => {
      // Arrange
      const h = await scheduledChain();
      await fire(h);
      const submission = submitting(h, "turn-2");
      await failedTurnEnds(h, "retry-1");

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([
        VENDOR_ERROR_RETRY_INTERVAL_MS,
        { attempt: 2, atMs: START + VENDOR_ERROR_RETRY_INTERVAL_MS, status: "API Error" },
      ]);
    });

    it("records the refusal, its cause and what the retry waits for", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      const before = logSinkMark();

      // Act
      await submission.refuse();

      // Assert
      expect(
        recordsSaying(logRecordsSince(before), REFUSED).map(({ level, context }) => [level, context["turn_id"], context["cause"], context["due"]]),
      ).toEqual([["info", "turn-2", REFUSAL, "at"]]);
    });
  });

  describe("over a retry being delivered", () => {
    it("states the attempt again when the prompt is refused first", async () => {
      // Arrange
      const { h } = await deliveringChain();

      // Act
      await submitting(h, "turn-2").refuse();

      // Assert
      expect(h.states).toEqual([FIRST, ATTEMPTING, undefined, ATTEMPTING]);
    });

    it("never delivers the retry a second time", async () => {
      // Arrange
      const { h, land } = await deliveringChain();
      await submitting(h, "turn-2").refuse();

      // Act
      await land({ kind: "delivered", turnId: "retry-1" });

      // Assert
      expect([h.prompts.length, h.scheduler.pendingTimeout(), h.states.at(-1)]).toEqual([1, undefined, undefined]);
    });

    it("asks again shortly when the main agent was busy during the submission", async () => {
      // Arrange
      const { h, land } = await deliveringChain();
      const submission = submitting(h, "turn-2");
      await land({ kind: "busy", detail: "a turn is starting" });

      // Act
      await submission.refuse();

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_BUSY_MS);
    });

    it("stands no timer for a busy main agent before the vendor answers the prompt", async () => {
      // Arrange
      const { h, land } = await deliveringChain();
      submitting(h, "turn-2");

      // Act
      await land({ kind: "busy", detail: "a turn is starting" });

      // Assert
      expect(h.scheduler.pendingTimeout()).toBeUndefined();
    });

    const failures: { name: string; delivery: ShimPromptDelivery | Error; cause: string; message: string }[] = [
      {
        name: "the vendor refused the retry prompt",
        delivery: new Error("the prompt queue is closed"),
        cause: "the prompt queue is closed",
        message: "the vendor refused the retry prompt; Zettel stopped retrying and the turn keeps its failure",
      },
      {
        name: "the session cannot take the retry prompt",
        delivery: { kind: "unavailable", detail: "no query runs" },
        cause: "no query runs",
        message: "the session cannot take the retry prompt; the failed turn keeps its failure",
      },
    ];

    it.each(failures)("states the retry abandoned once the prompt is refused too, when $name", async ({ delivery, cause }) => {
      // Arrange
      const { h, land } = await deliveringChain();
      const submission = submitting(h, "turn-2");
      await land(delivery);

      // Act
      await submission.refuse();

      // Assert
      expect([h.states.at(-1), h.standings]).toEqual([{ abandoned: true, failedTurn: "turn-1", cause }, [true, false]]);
    });

    it.each(failures)("records the abandonment at ERROR when $name", async ({ delivery, cause, message }) => {
      // Arrange
      const { h, land } = await deliveringChain();
      const submission = submitting(h, "turn-2");
      await land(delivery);
      const before = logSinkMark();

      // Act
      await submission.refuse();

      // Assert
      expect(recordsSaying(logRecordsSince(before), message).map(({ level, context }) => [level, context["failed_turn"], context["cause"]])).toEqual([
        ["error", "turn-1", cause],
      ]);
    });

    it.each(failures)("records at once, before the prompt is answered, that $name", async ({ delivery, cause }) => {
      // Arrange
      const { h, land } = await deliveringChain();
      submitting(h, "turn-2");
      const before = logSinkMark();

      // Act
      await land(delivery);

      // Assert
      const records = recordsSaying(
        logRecordsSince(before),
        "the retry could not be delivered while a prompt is being submitted in its place; the retry chain ends should the vendor refuse that prompt",
      );
      expect(records.map(({ level, context }) => [level, context["turn_ids"], context["attempt"], context["cause"]])).toEqual([
        ["info", "turn-2", 1, cause],
      ]);
    });

    it.each(failures)("states nothing abandoned when the vendor takes the prompt, though $name", async ({ delivery }) => {
      // Arrange
      const { h, land } = await deliveringChain();
      const submission = submitting(h, "turn-2");
      await land(delivery);

      // Act
      await submission.take();

      // Assert
      expect([h.states.at(-1), h.standings]).toEqual([undefined, [true, false]]);
    });
  });

  describe("before the running turn it joined failed", () => {
    it("holds the chain that turn's failure opens", async () => {
      // Arrange
      const h = harness();
      submitting(h, "turn-2");

      // Act
      await failedTurnEnds(h, "turn-1");

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.states]).toEqual([true, undefined, []]);
    });

    it("schedules the retry once the vendor refuses it", async () => {
      // Arrange
      const h = harness();
      const submission = submitting(h, "turn-2");
      await failedTurnEnds(h, "turn-1");

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_INTERVAL_MS, FIRST]);
    });

    it("ends the chain once the vendor takes it", async () => {
      // Arrange
      const h = harness();
      const submission = submitting(h, "turn-2");
      await failedTurnEnds(h, "turn-1");

      // Act
      await submission.take();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.standings]).toEqual([false, undefined, [true, false]]);
    });

    it("opens an unheld chain when the vendor answered it first", async () => {
      // Arrange
      const h = harness();
      await submitting(h, "turn-2").refuse();

      // Act
      await failedTurnEnds(h, "turn-1");

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
    });

    it("does not hold the chain its own turn's failure opens", async () => {
      // Arrange
      const h = harness();
      submitting(h, "turn-1");

      // Act
      await failedTurnEnds(h, "turn-1");

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
    });

    it("records the hold with its turn", async () => {
      // Arrange
      const h = harness();
      submitting(h, "turn-2");
      const before = logSinkMark();

      // Act
      await failedTurnEnds(h, "turn-1");

      // Assert
      const records = recordsSaying(
        logRecordsSince(before),
        "the retry chain opened while a prompt was being submitted; it is held until the vendor takes or refuses that prompt",
      );
      expect(records.map(({ level, context }) => [level, context["turn_ids"]])).toEqual([["debug", "turn-2"]]);
    });
  });

  describe("beside another", () => {
    it("keeps the chain held when the second is refused first", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      await submitting(h, "turn-3").refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.states.at(-1)]).toEqual([true, undefined, undefined]);
    });

    it("keeps the chain held when the first is refused first", async () => {
      // Arrange
      const h = await scheduledChain();
      const first = submitting(h, "turn-2");
      submitting(h, "turn-3");

      // Act
      await first.refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout()]).toEqual([true, undefined]);
    });

    it("lets the chain go on once both are refused", async () => {
      // Arrange
      const h = await scheduledChain();
      const first = submitting(h, "turn-2");
      const second = submitting(h, "turn-3");
      await second.refuse();

      // Act
      await first.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_INTERVAL_MS, FIRST]);
    });

    it("ends the chain as soon as either is taken", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      await submitting(h, "turn-3").take();

      // Assert
      expect([h.retry.standing(), h.standings]).toEqual([false, [true, false]]);
    });

    it("brings nothing back when one is refused after the other was taken", async () => {
      // Arrange
      const h = await scheduledChain();
      const first = submitting(h, "turn-2");
      await submitting(h, "turn-3").take();

      // Act
      await first.refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout()]).toEqual([false, undefined]);
    });

    it("records the second submission's hold", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");
      const before = logSinkMark();

      // Act
      submitting(h, "turn-3");

      // Assert
      const records = recordsSaying(logRecordsSince(before), "another prompt is being submitted while the retry chain is held");
      expect(records.map(({ level, context }) => [level, context["turn_id"], context["submissions"]])).toEqual([["debug", "turn-3", 2]]);
    });

    it("records the refusal another submission outlives", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");
      const second = submitting(h, "turn-3");
      const before = logSinkMark();

      // Act
      await second.refuse();

      // Assert
      const records = recordsSaying(
        logRecordsSince(before),
        "the vendor refused a prompt submitted in the retry's place; another submission still holds the retry chain",
      );
      expect(records.map(({ level, context }) => [level, context["turn_id"], context["submissions"], context["cause"]])).toEqual([
        ["debug", "turn-3", 1, REFUSAL],
      ]);
    });
  });

  describe("while the vendor answers another turn", () => {
    /** A chain held for turn-2's prompt, whose main agent the vendor then answers in a turn of its own. */
    async function answeredWhileHeld(): Promise<{ h: Harness; submission: Submission }> {
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.retry.answered("vendor-turn");
      return { h, submission };
    }

    it("stays held", async () => {
      // Act
      const { h } = await answeredWhileHeld();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.states.at(-1)]).toEqual([true, undefined, undefined]);
    });

    it("asks for the retry again, stated as owed, once refused", async () => {
      // Arrange
      const { h, submission } = await answeredWhileHeld();

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_BUSY_MS, OWED]);
    });

    it("ends the chain once taken", async () => {
      // Arrange
      const { h, submission } = await answeredWhileHeld();

      // Act
      await submission.take();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.standings]).toEqual([false, undefined, [true, false]]);
    });

    it("leaves an owed retry already asked for its own instant once refused", async () => {
      // Arrange: the answer came first, and two seconds of its beat had passed.
      const h = await scheduledChain();
      h.retry.answered("vendor-turn");
      h.clock.now += 2_000;
      const submission = submitting(h, "turn-2");

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_BUSY_MS - 2_000, OWED]);
    });

    it("schedules the retry of that turn's own failure once refused", async () => {
      // Arrange
      const { h, submission } = await answeredWhileHeld();
      await failedTurnEnds(h, "vendor-turn");

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_INTERVAL_MS, FIRST]);
    });

    it("brings nothing back when that turn was stopped before the refusal", async () => {
      // Arrange
      const { h, submission } = await answeredWhileHeld();
      h.retry.turnStopped("vendor-turn");

      // Act
      await submission.refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout()]).toEqual([false, undefined]);
    });

    it("is proven taken by an answer to its own turn", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      h.retry.answered("turn-2");

      // Assert
      expect([h.retry.standing(), h.standings]).toEqual([false, [true, false]]);
    });
  });

  describe("over a retry being delivered while the vendor answers another turn", () => {
    /** {@link deliveringChain}, held for turn-2's prompt, with a turn of the vendor's own answered meanwhile. */
    async function answeredOverDelivery(): Promise<{ h: Harness; submission: Submission; land: (delivery: ShimPromptDelivery | Error) => Promise<void> }> {
      const { h, land } = await deliveringChain();
      const submission = submitting(h, "turn-2");
      h.retry.answered("vendor-turn");
      return { h, submission, land };
    }

    it("states the retry owed, not attempted, once refused", async () => {
      // Arrange
      const { h, submission } = await answeredOverDelivery();

      // Act
      await submission.refuse();

      // Assert
      expect([h.states.at(-1), h.scheduler.pendingTimeout()]).toEqual([OWED, undefined]);
    });

    it("asks again, stated as owed, when the main agent was busy during the submission", async () => {
      // Arrange
      const { h, submission, land } = await answeredOverDelivery();
      await land({ kind: "busy", detail: "a StartTurn is being processed" });

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_BUSY_MS, OWED]);
    });

    it("keeps the schedule that turn's own failure set when the delivery returns busy", async () => {
      // Arrange
      const { h, submission, land } = await answeredOverDelivery();
      await failedTurnEnds(h, "vendor-turn");
      await land({ kind: "busy", detail: "a StartTurn is being processed" });

      // Act
      await submission.refuse();

      // Assert
      expect([h.scheduler.pendingTimeout()?.delayMs, h.states.at(-1)]).toEqual([VENDOR_ERROR_RETRY_INTERVAL_MS, FIRST]);
    });

    it("schedules the retry of that turn's own failure though the earlier delivery came to nothing", async () => {
      // Arrange
      const { h, submission, land } = await answeredOverDelivery();
      await land({ kind: "unavailable", detail: "no vendor query is accepting prompts" });
      await failedTurnEnds(h, "vendor-turn");

      // Act
      await submission.refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout()?.delayMs]).toEqual([true, VENDOR_ERROR_RETRY_INTERVAL_MS]);
    });
  });

  describe("beside one the vendor already took", () => {
    it("ends a chain that is not held", async () => {
      // Arrange
      const h = await scheduledChain();

      // Act
      h.retry.promptTaken("remote-turn");

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.states.at(-1)]).toEqual([false, undefined, undefined]);
    });

    it("ends the held chain at once", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      h.retry.promptTaken("remote-turn");

      // Assert
      expect([h.retry.standing(), h.standings]).toEqual([false, [true, false]]);
    });

    it("brings nothing back when it is refused afterwards", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.retry.promptTaken("remote-turn");

      // Act
      await submission.refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout()]).toEqual([false, undefined]);
    });

    it("still holds the chain the other prompt's own failure opens", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");
      h.retry.promptTaken("remote-turn");

      // Act
      await failedTurnEnds(h, "remote-turn");

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout()]).toEqual([true, undefined]);
    });

    it("no longer owes a retry being delivered", async () => {
      // Arrange
      const { h } = await deliveringChain();
      const before = h.stillOwed();

      // Act
      h.retry.promptTaken("remote-turn");

      // Assert
      expect([before, h.stillOwed()]).toEqual([true, false]);
    });
  });

  describe("cut by a stand-down", () => {
    it("states the held retry abandoned", async () => {
      // Arrange
      const h = await scheduledChain();
      submitting(h, "turn-2");

      // Act
      h.retry.stop("the session stood down");

      // Assert
      expect([h.states.at(-1), h.standings]).toEqual([
        { abandoned: true, failedTurn: "turn-1", cause: "the session stood down" },
        [true, false],
      ]);
    });

    it("brings nothing back when the vendor refuses the prompt afterwards", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.retry.stop("the session stood down");
      const stated = h.states.length;

      // Act
      await submission.refuse();

      // Assert
      expect([h.retry.standing(), h.scheduler.pendingTimeout(), h.states.length]).toEqual([false, undefined, stated]);
    });

    it("states nothing more when the vendor takes the prompt afterwards", async () => {
      // Arrange
      const h = await scheduledChain();
      const submission = submitting(h, "turn-2");
      h.retry.stop("the session stood down");
      const stated = h.states.length;

      // Act
      await submission.take();

      // Assert
      expect(h.states.length).toBe(stated);
    });
  });
});

// ---------------------------------------------------------------------------
// Another turn the vendor answers while the retry waits
// ---------------------------------------------------------------------------

describe("another turn the vendor answers", () => {
  const INTERRUPTED = frame({
    case: "success",
    value: create(conversationv1.AgentSuccessSchema, {
      outcome: { case: "interrupted", value: create(conversationv1.AgentInterruptedSchema, {}) },
    }),
  });

  const TWO_DAYS = 2 * 24 * 60 * MINUTE;

  /** What {@link answeredAfterWeeklyLimit}'s chain states from the answer on. */
  const OWED_FOR_LIMIT: StatedRetry = { owed: true, attempt: 1, status: "blockingLimit" };

  /** A chain waiting two days for the weekly window's reset, whose main agent the vendor then answers in another turn. */
  async function answeredAfterWeeklyLimit(): Promise<Harness> {
    const h = harness();
    h.reading = usage({ seven_day: { utilization: 100, resetsAtMs: START + TWO_DAYS } });
    await failedTurnEnds(h, "turn-1", BLOCKING_LIMIT);
    h.retry.answered("vendor-turn");
    return h;
  }

  it("states the retry owed in its schedule's place and keeps the chain", async () => {
    // Arrange and act
    const h = await answeredAfterWeeklyLimit();

    // Assert
    expect({ standing: h.retry.standing(), stated: h.states.at(-1), delay: h.scheduler.pendingTimeout()?.delayMs }).toEqual({
      standing: true,
      stated: OWED_FOR_LIMIT,
      delay: VENDOR_ERROR_RETRY_BUSY_MS,
    });
  });

  it("records the withdrawal once however often the vendor answers", async () => {
    // Arrange
    const before = logSinkMark();
    const h = await answeredAfterWeeklyLimit();

    // Act
    h.retry.answered("vendor-turn");

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the vendor answered the main agent in another turn; the schedule is withdrawn and the retry waits for the main agent to be free",
    );
    expect(records.map((record) => record.context["turn_id"])).toEqual(["vendor-turn"]);
  });

  it("states nothing new while it asks a busy main agent, and that none is due once it delivers", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    const stated = h.states.length;
    h.delivery = { kind: "busy", detail: "the vendor-started turn is running" };
    await fire(h);
    await fire(h);

    // Act
    h.retry.turnEnded("vendor-turn", COMPLETED);
    h.delivery = { kind: "delivered", turnId: "retry-1" };
    await fire(h);

    // Assert
    expect({ stated: h.states.slice(stated), prompts: h.prompts.length, scheduled: h.retry.scheduled() }).toEqual({
      stated: [undefined],
      prompts: 3,
      scheduled: false,
    });
  });

  it("ends the chain when the retry made after the answer completes", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    await fire(h);

    // Act
    await failedTurnEnds(h, "retry-1", COMPLETED);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it("waits for the reset again when the turn ends in the usage limit", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();

    // Act
    const promise = h.retry.turnEnded("vendor-turn", BLOCKING_LIMIT);

    // Assert
    expect({ promise, delay: h.scheduler.pendingTimeout()?.delayMs, stated: h.states.at(-1) }).toEqual({
      promise: { attempt: 1 },
      delay: TWO_DAYS,
      stated: { attempt: 1, atMs: START + TWO_DAYS, status: "blockingLimit" },
    });
  });

  it("starts a fresh vendor-error window at a failure after the answer", async () => {
    // Arrange: the answered turn runs past the first failure's window.
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.answered("vendor-turn");
    h.clock.now = START + VENDOR_ERROR_RETRY_WINDOW_MS;

    // Act
    await failedTurnEnds(h, "vendor-turn");

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  // A stop result that names no turn is how the vendor answers a stop of a
  // turn it started itself.
  it.each([
    { name: "is interrupted, its end naming no turn", turnId: undefined, terminal: INTERRUPTED },
    { name: "fails on a refusal nothing retries", turnId: "vendor-turn", terminal: INVALID_REQUEST },
  ])("ends the chain when the turn $name", async ({ turnId, terminal }) => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();

    // Act
    await failedTurnEnds(h, turnId, terminal);

    // Assert
    expect(h.retry.standing()).toBe(false);
  });

  it.each([
    { name: "is interrupted", terminal: INTERRUPTED, cause: "a later turn the vendor answered was stopped before the retry was made" },
    {
      name: "fails on a refusal nothing retries",
      terminal: INVALID_REQUEST,
      cause: `a later turn the vendor answered ended in failure.${String(INVALID_REQUEST.result.case === "failure" ? INVALID_REQUEST.result.value.failure.case : "")} before the retry was made`,
    },
  ])("states the promised retry abandoned when the turn $name", async ({ terminal, cause }) => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();

    // Act
    await failedTurnEnds(h, "vendor-turn", terminal);

    // Assert
    expect(h.states.at(-1)).toEqual({ abandoned: true, failedTurn: "turn-1", cause });
  });

  it("records the abandonment at INFO with both turns when the turn is interrupted", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    const before = logSinkMark();

    // Act
    await failedTurnEnds(h, "vendor-turn", INTERRUPTED);

    // Assert
    const records = recordsSaying(logRecordsSince(before), "the retried turn ended without a failure Zettel retries");
    expect(records.map(({ level, context }) => ({ level, failed: context["failed_turn"], turn: context["turn_id"] }))).toEqual([
      { level: "info", failed: "turn-1", turn: "vendor-turn" },
    ]);
  });

  it("abandons nothing when the retry made after the answer is interrupted", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    await fire(h);

    // Act
    await failedTurnEnds(h, "retry-1", INTERRUPTED);

    // Assert
    expect(h.states.at(-1)).toBeUndefined();
  });

  it("takes a retry waiting for the network off the latch", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    h.retry.answered("vendor-turn");

    // Act
    h.retry.networkFaultResolved();
    await settle();

    // Assert
    expect({ latched: h.retry.awaitingNetwork(), prompts: h.prompts }).toEqual({ latched: false, prompts: [] });
  });

  it("waits on the latch instead of retrying into a network fault", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    h.faultStanding = true;

    // Act
    await fire(h);

    // Assert
    expect({ prompts: h.prompts, latched: h.retry.awaitingNetwork(), stated: h.states.at(-1) }).toEqual({
      prompts: [],
      latched: true,
      stated: { awaitingNetwork: true, attempt: 1, status: "blockingLimit" },
    });
  });

  it("states the retry owed again once the latch fires while the main agent is busy", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    h.faultStanding = true;
    await fire(h);
    h.faultStanding = false;
    h.delivery = { kind: "busy", detail: "the vendor-started turn is running" };

    // Act
    h.retry.networkFaultResolved();
    await settle();

    // Assert
    expect({ stated: h.states.at(-1), delay: h.scheduler.pendingTimeout()?.delayMs }).toEqual({
      stated: OWED_FOR_LIMIT,
      delay: VENDOR_ERROR_RETRY_BUSY_MS,
    });
  });

  it("does not touch the retry that is running as a turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.answered("retry-1");

    // Assert
    expect({ standing: h.retry.standing(), scheduled: h.retry.scheduled() }).toEqual({ standing: true, scheduled: false });
  });

  it("states the retry owed while its delivery is awaited", async () => {
    // Arrange
    const h = await answeredAfterWeeklyLimit();
    heldDelivery(h);

    // Act
    await fire(h);

    // Assert
    expect(h.statedAtDelivery).toEqual([OWED_FOR_LIMIT]);
  });

  it("states nothing when no chain stands", () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.answered("turn-1");

    // Assert
    expect(h.states).toEqual([]);
  });

  describe("while a retry's delivery is awaited", () => {
    /** A retry whose delivery is awaited until RELEASE, with another turn answered meanwhile. */
    async function delivering(): Promise<{ h: Harness; release: (delivery: ShimPromptDelivery) => Promise<void> }> {
      const h = harness();
      await failedTurnEnds(h, "turn-1");
      const { land } = heldDelivery(h);
      await fire(h);
      h.retry.answered("vendor-turn");
      return { h, release: land };
    }

    const BUSY: ShimPromptDelivery = { kind: "busy", detail: "the vendor-started turn is running" };

    it("asks again, stated as owed, once a busy delivery returns", async () => {
      // Arrange
      const { h, release } = await delivering();
      const during = h.retry.scheduled();

      // Act
      await release(BUSY);

      // Assert
      expect({ during, delay: h.scheduler.pendingTimeout()?.delayMs, stated: h.states.at(-1) }).toEqual({
        during: false,
        delay: VENDOR_ERROR_RETRY_BUSY_MS,
        stated: { owed: true, attempt: 1, status: "API Error" },
      });
    });

    it("keeps the schedule the turn's own failure set when the delivery returns busy", async () => {
      // Arrange
      const { h, release } = await delivering();
      await failedTurnEnds(h, "vendor-turn");

      // Act
      await release(BUSY);

      // Assert
      expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
    });

    it("drops the schedule the turn's own failure set when the delivery lands", async () => {
      // Arrange
      const { h, release } = await delivering();
      await failedTurnEnds(h, "vendor-turn");

      // Act
      await release({ kind: "delivered", turnId: "retry-1" });

      // Assert
      expect({ standing: h.retry.standing(), scheduled: h.retry.scheduled() }).toEqual({ standing: true, scheduled: false });
    });

    it("no longer owes the prompt once the turn is interrupted", async () => {
      // Arrange
      const { h } = await delivering();
      const before = h.stillOwed();

      // Act
      await failedTurnEnds(h, "vendor-turn", INTERRUPTED);

      // Assert
      expect([before, h.stillOwed()]).toEqual([true, false]);
    });
  });
});

describe("a turn the vendor merged into another", () => {
  it.each([
    { name: "its own retry", answered: false, turnId: "retry-1", stands: false },
    { name: "an answered turn", answered: true, turnId: "vendor-turn", stands: true },
  ])("leaves the chain standing: $stands for $name", async ({ answered, turnId, stands }) => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    if (answered) h.retry.answered("vendor-turn");
    else await fire(h);

    // Act
    h.retry.turnAbsorbed(turnId);

    // Assert
    expect(h.retry.standing()).toBe(stands);
  });
});

describe("a stopped turn the shim concludes itself", () => {
  it.each([
    { name: "its own retry", answered: false, turnId: "retry-1", stands: false },
    { name: "a turn the vendor answered", answered: true, turnId: "vendor-turn", stands: false },
    { name: "another turn while the retry runs", answered: false, turnId: "turn-2", stands: true },
  ])("leaves the chain standing: $stands for $name", async ({ answered, turnId, stands }) => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    if (answered) h.retry.answered("vendor-turn");
    else await fire(h);

    // Act
    h.retry.turnStopped(turnId);

    // Assert
    expect(h.retry.standing()).toBe(stands);
  });

  it("states the promised retry abandoned when the vendor answered that turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.answered("vendor-turn");

    // Act
    h.retry.turnStopped("vendor-turn");

    // Assert
    expect(h.states.at(-1)).toEqual({
      abandoned: true,
      failedTurn: "turn-1",
      cause: "a later turn the vendor answered was stopped before the retry was made",
    });
  });

  it("abandons nothing when the turn is its own retry", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.turnStopped("retry-1");

    // Assert
    expect(h.states.at(-1)).toBeUndefined();
  });
});

// ---------------------------------------------------------------------------
// Which API failures waiting can cure
// ---------------------------------------------------------------------------

describe("isRetryableApiFailure", () => {
  const api = (kind: conversationv1.ApiRequestFailed["kind"]): conversationv1.AgentFrame => apiFailed(kind);
  const cases: { name: string; frame: conversationv1.AgentFrame; expected: boolean }[] = [
    { name: "an overload", frame: OVERLOADED, expected: true },
    { name: "the API's own error", frame: api({ case: "internal", value: create(conversationv1.ApiInternalSchema, {}) }), expected: true },
    { name: "a rate limit", frame: RATE_LIMITED, expected: true },
    { name: "a connection that never reached the API", frame: api({ case: "unreachable", value: create(conversationv1.ApiUnreachableSchema, { code: "ECONNRESET" }) }), expected: true },
    { name: "a failure that stated no status", frame: unmodeled("unknown"), expected: true },
    { name: "a 502", frame: unmodeled("http_502"), expected: true },
    { name: "a 408", frame: unmodeled("http_408"), expected: true },
    { name: "a 409", frame: unmodeled("http_409"), expected: true },
    { name: "an unmodeled class with no status", frame: unmodeled("new_vendor_class"), expected: false },
    { name: "a 418", frame: unmodeled("http_418"), expected: false },
    { name: "a malformed request", frame: INVALID_REQUEST, expected: false },
    {
      name: "a rejected credential",
      frame: api({ case: "authenticationFailed", value: create(conversationv1.ApiAuthenticationFailedSchema, {}) }),
      expected: false,
    },
    { name: "a billing refusal", frame: api({ case: "billingError", value: create(conversationv1.ApiBillingErrorSchema, {}) }), expected: false },
    { name: "a request too large", frame: api({ case: "requestTooLarge", value: create(conversationv1.ApiRequestTooLargeSchema, {}) }), expected: false },
    { name: "a failure that is not an API failure", frame: MODEL_ERROR, expected: false },
    { name: "a completed turn", frame: COMPLETED, expected: false },
  ];

  it.each(cases)("$name: $expected", ({ frame: terminal, expected }) => {
    // Act
    const retryable = isRetryableApiFailure(terminal);

    // Assert
    expect(retryable).toBe(expected);
  });

  it("throws on an API failure that carries no kind", () => {
    // Arrange
    const kindless = failed({ case: "apiRequestFailed", value: create(conversationv1.ApiRequestFailedSchema, { message: "x" }) });

    // Act, Assert
    expect(() => isRetryableApiFailure(kindless)).toThrow("an api_request_failed terminal carries no kind");
  });
});

// ---------------------------------------------------------------------------
// The stated schedule
// ---------------------------------------------------------------------------

describe("the stated schedule", () => {
  it("states the first retry, its instant and the failure it retries", async () => {
    // Arrange
    const h = harness();

    // Act
    await failedTurnEnds(h, "turn-1");

    // Assert
    expect(h.states).toEqual([{ attempt: 1, atMs: START + VENDOR_ERROR_RETRY_INTERVAL_MS, status: "API Error" }]);
  });

  it("states the retry being made just before its prompt is delivered", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await fire(h);

    // Assert
    expect(h.statedAtDelivery).toEqual([{ attempting: true, attempt: 1, status: "API Error" }]);
  });

  it("states the retry being made when it is asked for now", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await h.retry.retryNow();

    // Assert
    expect(h.statedAtDelivery).toEqual([{ attempting: true, attempt: 1, status: "API Error" }]);
  });

  it("states the next schedule after an attempt that found the main agent busy", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = { kind: "busy", detail: "a keep-alive is running" };

    // Act
    await fire(h);

    // Assert
    expect(h.states.slice(1)).toEqual([
      { attempting: true, attempt: 1, status: "API Error" },
      { attempt: 1, atMs: START + VENDOR_ERROR_RETRY_BUSY_MS, status: "API Error" },
    ]);
  });

  it("states the promised retry abandoned after an attempt the vendor refused", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the input stream is closed");

    // Act
    await fire(h);

    // Assert: no retry is due, and the failure turn-1 was promised a retry for
    // stands (conversation.v1.SessionVendorErrorRetryAbandoned).
    expect(h.states.slice(1)).toEqual([
      { attempting: true, attempt: 1, status: "API Error" },
      { abandoned: true, failedTurn: "turn-1", cause: "the input stream is closed" },
    ]);
  });

  it("states that none is due once the retry is delivered", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await fire(h);

    // Assert
    expect(h.states.at(-1)).toBeUndefined();
  });

  it("states the next attempt's number after a retried turn fails", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    await failedTurnEnds(h, "retry-1");

    // Assert
    const last = h.states.at(-1);
    expect(last !== undefined && "attempt" in last ? last.attempt : undefined).toBe(2);
  });

  it("states that none is due when a submitted prompt ends the chain", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await h.retry.yieldTo("turn-2", taken);

    // Assert
    expect(h.states).toEqual([{ attempt: 1, atMs: START + VENDOR_ERROR_RETRY_INTERVAL_MS, status: "API Error" }, undefined]);
  });

  it("states the window's reset as the instant of a usage-limit retry", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });

    // Act
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Assert
    expect(h.states.at(-1)).toMatchObject({ atMs: START + 76 * MINUTE });
  });

  it("states nothing for a failure it does not retry", () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.turnEnded("turn-1", INVALID_REQUEST);

    // Assert
    expect(h.states).toEqual([]);
  });
});

// ---------------------------------------------------------------------------
// The API reachable again
// ---------------------------------------------------------------------------

describe("networkRecovered", () => {
  it("makes a vendor-error retry waiting out its interval at once", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect([h.prompts.length, h.scheduler.pendingTimeout()]).toEqual([1, undefined]);
  });

  it("leaves a usage-limit retry at its window's reset", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect([h.prompts.length, h.scheduler.pendingTimeout()?.delayMs]).toEqual([0, 76 * MINUTE]);
  });

  it("makes nothing when no retry is pending", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect(h.prompts).toHaveLength(1);
  });
});

describe("the network latch", () => {
  it("leaves an unreachable failure and a fault opened over an interval in the same latched state", async () => {
    // Arrange: one chain latched by its unreachable failure, one moved onto
    // the latch when the fault opened over its interval.
    const unreachable = harness();
    unreachable.faultStanding = true;
    const moved = harness();
    await failedTurnEnds(moved, "turn-1");

    // Act
    await failedTurnEnds(unreachable, "turn-1", UNREACHABLE);
    moved.retry.networkFaultOpened();

    // Assert
    const latched = (h: Harness): unknown[] => [h.scheduler.pendingTimeout(), h.retry.awaitingNetwork(), h.states.at(-1)];
    expect(latched(moved)).toEqual(latched(unreachable));
  });
});

describe("networkFaultOpened", () => {
  it("cancels the timer of a vendor-error retry waiting out its interval", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect([h.scheduler.pendingTimeout(), h.retry.awaitingNetwork()]).toEqual([undefined, true]);
  });

  it("states the moved retry as waiting for the network", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect(h.states.at(-1)).toEqual({ awaitingNetwork: true, attempt: 1, status: "API Error" });
  });

  it("makes the moved retry when the network fault resolves", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.networkFaultOpened();

    // Act
    h.retry.networkFaultResolved();
    await settle();

    // Assert
    expect(h.prompts).toHaveLength(1);
  });

  it("logs the move at info", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const before = logSinkMark();

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect(
      recordsSaying(
        logRecordsSince(before),
        "the network fault opened while a retry waited out its interval; Zettel makes it when the fault resolves, on no timer",
      ).map((record) => record.level),
    ).toEqual(["info"]);
  });

  it("leaves a usage-limit retry at its window's reset", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });
    h.retry.turnEnded("turn-1", BLOCKING_LIMIT);
    await settle();

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect([h.scheduler.pendingTimeout()?.delayMs, h.retry.awaitingNetwork()]).toEqual([76 * MINUTE, false]);
  });

  it("cancels the busy beat of a retry whose network fault resolved and opened again", async () => {
    // Arrange: the latch fired into a busy main agent.
    const h = harness();
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    h.faultStanding = false;
    h.delivery = { kind: "busy", detail: "a keep-alive is running" };
    h.retry.networkFaultResolved();
    await settle();
    const askedAgainIn = h.scheduler.pendingTimeout()?.delayMs;
    h.faultStanding = true;

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect([askedAgainIn, h.scheduler.pendingTimeout(), h.retry.awaitingNetwork()]).toEqual([VENDOR_ERROR_RETRY_BUSY_MS, undefined, true]);
  });

  it("cancels the busy beat of a retry owed since the vendor answered another turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.answered("vendor-turn");
    h.faultStanding = true;

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect([h.scheduler.pendingTimeout(), h.retry.awaitingNetwork()]).toEqual([undefined, true]);
  });

  it("does nothing while the latest retry runs as a turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    const stated = h.states.length;

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect([h.retry.awaitingNetwork(), h.states.length]).toEqual([false, stated]);
  });

  it("does nothing after stand-down", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.stop("test");

    // Act
    h.retry.networkFaultOpened();

    // Assert
    expect(h.retry.awaitingNetwork()).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// A retry due, or being delivered, while the network fault stands
// ---------------------------------------------------------------------------

describe("a retry under a standing network fault", () => {
  const WITHHELD: ShimPromptDelivery = { kind: "unavailable", detail: "the prompt was withdrawn while its delivery waited" };
  const NOT_SENT = "the network fault opened before the retry's prompt was submitted; the retry was not sent";

  /** A chain whose retry was being delivered when the network fault opened: its delivery, left to the test, and whether the prompt was owed before and after. */
  async function faultDuringDelivery(): Promise<{ h: Harness; owed: boolean[]; land: (delivery: ShimPromptDelivery | Error) => Promise<void> }> {
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const { land } = heldDelivery(h);
    await fire(h);
    const before = h.stillOwed();
    h.faultStanding = true;
    h.retry.networkFaultOpened();
    return { h, owed: [before, h.stillOwed()], land };
  }

  it("is not sent when its usage window's reset comes, and waits for the network", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 76 * MINUTE } });
    await failedTurnEnds(h, "turn-1", BLOCKING_LIMIT);
    h.faultStanding = true;

    // Act
    await fire(h);

    // Assert
    expect([h.prompts, h.retry.awaitingNetwork()]).toEqual([[], true]);
  });

  it("is not to be submitted once the fault opened while its delivery waited", async () => {
    // Act
    const { owed } = await faultDuringDelivery();

    // Assert
    expect(owed).toEqual([true, false]);
  });

  it("waits for the network once its delivery withheld the prompt, and abandons nothing", async () => {
    // Arrange
    const { h, land } = await faultDuringDelivery();

    // Act
    await land(WITHHELD);

    // Assert
    expect({ latched: h.retry.awaitingNetwork(), timer: h.scheduler.pendingTimeout(), stated: h.states.at(-1) }).toEqual({
      latched: true,
      timer: undefined,
      stated: { awaitingNetwork: true, attempt: 1, status: "API Error" },
    });
  });

  it("asks again shortly when the fault that withheld the prompt resolved before the delivery returned", async () => {
    // Arrange
    const { h, land } = await faultDuringDelivery();
    h.faultStanding = false;

    // Act
    await land(WITHHELD);

    // Assert
    expect([h.retry.awaitingNetwork(), h.scheduler.pendingTimeout()?.delayMs]).toEqual([false, VENDOR_ERROR_RETRY_BUSY_MS]);
  });

  it("records at INFO that the prompt was not sent", async () => {
    // Arrange
    const { land } = await faultDuringDelivery();
    const before = logSinkMark();

    // Act
    await land(WITHHELD);

    // Assert
    expect(recordsSaying(logRecordsSince(before), NOT_SENT).map(({ level, context }) => [level, context["attempt"]])).toEqual([["info", 1]]);
  });

  it("waits for the network instead of asking a busy main agent again", async () => {
    // Arrange
    const { h, land } = await faultDuringDelivery();

    // Act
    await land({ kind: "busy", detail: "a keep-alive is running" });

    // Assert
    expect([h.retry.awaitingNetwork(), h.scheduler.pendingTimeout()]).toEqual([true, undefined]);
  });

  it("waits for the network once the vendor refused the prompt submitted in its place", async () => {
    // Arrange
    const { h, land } = await faultDuringDelivery();
    const submission = submitting(h, "turn-2");
    await land(WITHHELD);

    // Act
    await submission.refuse();

    // Assert
    expect([h.retry.standing(), h.retry.awaitingNetwork()]).toEqual([true, true]);
  });

  it("is submitted all the same when the user asked for it", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    heldDelivery(h);

    // Act
    void h.retry.retryNow();
    await settle();

    // Assert
    expect([h.prompts.length, h.stillOwed()]).toEqual([1, true]);
  });
});

// ---------------------------------------------------------------------------
// The retry that waits for the network (the latch)
// ---------------------------------------------------------------------------

describe("a failure that never reached the API", () => {
  it("schedules no timer for an unreachable failure", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;

    // Act
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Assert
    expect([h.scheduler.pendingTimeout(), h.retry.awaitingNetwork()]).toEqual([undefined, true]);
  });

  it("schedules no timer for a retryable failure while the network fault stands", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;

    // Act
    await failedTurnEnds(h, "turn-1", unmodeled("unknown"));

    // Assert
    expect([h.scheduler.pendingTimeout(), h.retry.awaitingNetwork()]).toEqual([undefined, true]);
  });

  it("keeps the interval for a vendor error while no network fault stands", async () => {
    // Arrange
    const h = harness();

    // Act
    await failedTurnEnds(h, "turn-1", OVERLOADED);

    // Assert
    expect([h.scheduler.pendingTimeout()?.delayMs, h.retry.awaitingNetwork()]).toEqual([VENDOR_ERROR_RETRY_INTERVAL_MS, false]);
  });

  it("delivers no retry however long the fault stands", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Act
    h.clock.now += 3 * VENDOR_ERROR_RETRY_WINDOW_MS;
    await settle();

    // Assert
    expect(h.prompts).toEqual([]);
  });

  it("stands the network fault when the unreachable failure found none standing", async () => {
    // Arrange
    const h = harness();

    // Act
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Assert
    expect(h.stoodFaults).toEqual(["API Error"]);
  });

  it("stands no second fault when one already stands", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;

    // Act
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Assert
    expect(h.stoodFaults).toEqual([]);
  });

  it("states the retry as waiting for the network, with no instant", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;

    // Act
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Assert
    expect(h.states).toEqual([{ awaitingNetwork: true, attempt: 1, status: "API Error" }]);
  });

  it("makes the retry exactly once when the probe answers", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Act
    h.retry.networkRecovered();
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect(h.prompts).toEqual([vendorErrorRetryPrompt(1)]);
  });

  it("makes the retry when a request reaching the vendor resolves the fault", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Act
    h.retry.networkFaultResolved();
    await settle();

    // Assert
    expect(h.prompts).toEqual([vendorErrorRetryPrompt(1)]);
  });

  it("leaves a vendor error on its interval when a request reaches the vendor", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1", OVERLOADED);

    // Act
    h.retry.networkFaultResolved();
    await settle();

    // Assert
    expect([h.prompts.length, h.scheduler.pendingTimeout()?.delayMs]).toEqual([0, VENDOR_ERROR_RETRY_INTERVAL_MS]);
  });

  it("states the retry being made when the latch fires", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect(h.statedAtDelivery).toEqual([{ attempting: true, attempt: 1, status: "API Error" }]);
  });

  it("waits on the latch again when the retried turn fails to reach the API", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    h.retry.networkRecovered();
    await settle();

    // Act
    await failedTurnEnds(h, "retry-1", UNREACHABLE);

    // Assert
    expect([h.scheduler.pendingTimeout(), h.states.at(-1)]).toEqual([undefined, { awaitingNetwork: true, attempt: 2, status: "API Error" }]);
  });

  it("starts a fresh vendor-error window at the first failure that reached the API", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    h.clock.now += 3 * VENDOR_ERROR_RETRY_WINDOW_MS;
    h.faultStanding = false;
    h.retry.networkRecovered();
    await settle();

    // Act
    await failedTurnEnds(h, "retry-1", OVERLOADED);

    // Assert
    expect(h.scheduler.pendingTimeout()?.delayMs).toBe(VENDOR_ERROR_RETRY_INTERVAL_MS);
  });

  it("yields to a prompt submitted while it waits, and the prompt's own failure waits on the latch", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    await h.retry.yieldTo("turn-2", taken);

    // Act
    await failedTurnEnds(h, "turn-2", UNREACHABLE);
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect({ prompts: h.prompts, states: h.states.slice(1, 3) }).toEqual({
      prompts: [vendorErrorRetryPrompt(1)],
      states: [undefined, { awaitingNetwork: true, attempt: 1, status: "API Error" }],
    });
  });

  it("makes nothing on the latch once a submitted prompt ended the chain", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    await h.retry.yieldTo("turn-2", taken);

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect(h.prompts).toEqual([]);
  });

  it("makes nothing on the latch after stand-down", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    h.retry.stop("the session stood down");

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    expect(h.prompts).toEqual([]);
  });

  it("is made at once when asked for now", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect({ outcome, prompts: h.prompts, latched: h.retry.awaitingNetwork() }).toEqual({
      outcome: { kind: "retried" },
      prompts: [vendorErrorRetryPrompt(1)],
      latched: false,
    });
  });

  it("records the wait with the network cause", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    const before = logSinkMark();

    // Act
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the turn failed because the API could not be reached; Zettel retries it when the network fault resolves, on no timer",
    );
    expect(records.map((record) => [record.level, record.context["unreachable"], record.context["fault_stood"]])).toEqual([["info", true, true]]);
  });

  it("records the latch firing and what fired it", async () => {
    // Arrange
    const h = harness();
    h.faultStanding = true;
    await failedTurnEnds(h, "turn-1", UNREACHABLE);
    const before = logSinkMark();

    // Act
    h.retry.networkRecovered();
    await settle();

    // Assert
    const records = recordsSaying(logRecordsSince(before), "the network fault resolved; Zettel makes the retry that waited for the network");
    expect(records.map((record) => [record.context["attempt"], record.context["how"]])).toEqual([[1, "the reachability probe answered"]]);
  });
});

// ---------------------------------------------------------------------------
// The retry asked for now
// ---------------------------------------------------------------------------

describe("retryNow", () => {
  it("delivers the pending retry at once", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect({ outcome, prompts: h.prompts }).toEqual({ outcome: { kind: "retried" }, prompts: [vendorErrorRetryPrompt(1)] });
  });

  it("cancels the timer it overtook", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await h.retry.retryNow();

    // Assert
    expect(h.scheduler.pendingTimeout()).toBeUndefined();
  });

  it("makes nothing when no chain stands", async () => {
    // Arrange
    const h = harness();

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect({ outcome, prompts: h.prompts }).toEqual({ outcome: { kind: "nothing_scheduled" }, prompts: [] });
  });

  it("makes nothing while the latest retry runs as a turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect({ outcome, prompts: h.prompts.length }).toEqual({ outcome: { kind: "nothing_scheduled" }, prompts: 1 });
  });

  it("makes nothing after stand-down", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.stop("the session stood down");

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect(outcome).toEqual({ kind: "nothing_scheduled" });
  });

  it("answers busy and asks again shortly when the main agent is busy", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = { kind: "busy", detail: "a keep-alive turn is open" };

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect({ outcome, delay: h.scheduler.pendingTimeout()?.delayMs }).toEqual({
      outcome: { kind: "busy", detail: "a keep-alive turn is open" },
      delay: VENDOR_ERROR_RETRY_BUSY_MS,
    });
  });

  it("answers ended when the session cannot take the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = { kind: "unavailable", detail: "the session is standing down" };

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect({ outcome, standing: h.retry.standing() }).toEqual({
      outcome: { kind: "ended", detail: "the session is standing down" },
      standing: false,
    });
  });

  it("answers ended when the vendor refuses the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the prompt queue is closed");

    // Act
    const outcome = await h.retry.retryNow();

    // Assert
    expect(outcome).toEqual({ kind: "ended", detail: "the prompt queue is closed" });
  });

  it("records the retry asked for now", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const before = logSinkMark();

    // Act
    await h.retry.retryNow();

    // Assert
    const records = recordsSaying(logRecordsSince(before), "a retry was asked for now; Zettel makes it at once");
    expect(records.map((record) => record.context["attempt"])).toEqual([1]);
  });
});

// ---------------------------------------------------------------------------
// The wire
// ---------------------------------------------------------------------------

describe("vendorErrorRetryUpdate", () => {
  it("carries a scheduled retry whole", () => {
    // Act
    const update = vendorErrorRetryUpdate({ attempt: 3, atMs: START, status: "Overloaded" });

    // Assert
    expect(update.update.case === "vendorErrorRetry" && update.update.value.stated.case === "scheduled" ? update.update.value.stated.value : undefined).toEqual(
      create(conversationv1.SessionVendorErrorRetryScheduledSchema, { attempt: 3, nextAttemptAtMs: BigInt(START), status: "Overloaded" }),
    );
  });

  it("carries a retry being made whole", () => {
    // Act
    const update = vendorErrorRetryUpdate({ attempting: true, attempt: 2, status: "Overloaded" });

    // Assert
    const stated = update.update.case === "vendorErrorRetry" ? update.update.value.stated : undefined;
    expect(stated).toEqual({
      case: "attempting",
      value: create(conversationv1.SessionVendorErrorRetryAttemptingSchema, { attempt: 2, status: "Overloaded" }),
    });
  });

  it("carries a retry owed once the main agent is free whole, with no instant", () => {
    // Act
    const update = vendorErrorRetryUpdate({ owed: true, attempt: 2, status: "blockingLimit" });

    // Assert
    expect(update.update.case === "vendorErrorRetry" ? update.update.value.stated : undefined).toEqual({
      case: "owed",
      value: create(conversationv1.SessionVendorErrorRetryOwedSchema, { attempt: 2, status: "blockingLimit" }),
    });
  });

  it("states no schedule when none is due", () => {
    // Act
    const update = vendorErrorRetryUpdate(undefined);

    // Assert
    expect(update.update.case === "vendorErrorRetry" ? update.update.value.stated.case : "wrong arm").toBeUndefined();
  });

  it("carries a retry waiting for the network whole, with no instant", () => {
    // Act
    const update = vendorErrorRetryUpdate({ awaitingNetwork: true, attempt: 4, status: "ENOTFOUND" });

    // Assert
    expect(update.update.case === "vendorErrorRetry" ? update.update.value.stated : undefined).toEqual({
      case: "awaitingNetwork",
      value: create(conversationv1.SessionVendorErrorRetryAwaitingNetworkSchema, { attempt: 4, status: "ENOTFOUND" }),
    });
  });
});

describe("retryVendorErrorNowResponse", () => {
  it.each([
    [{ kind: "retried" } as const, "retried"],
    [{ kind: "nothing_scheduled" } as const, "nothingScheduled"],
    [{ kind: "busy", detail: "d" } as const, "busy"],
    [{ kind: "ended", detail: "d" } as const, "ended"],
  ])("answers %o as its own arm", (outcome, arm) => {
    // Act
    const response = retryVendorErrorNowResponse(outcome);

    // Assert
    expect(response.outcome.case).toBe(arm);
  });

  it("carries the detail of a busy answer", () => {
    // Act
    const response = retryVendorErrorNowResponse({ kind: "busy", detail: "a turn is in flight" });

    // Assert
    expect(response.outcome.value).toEqual(create(shimv1.RetryVendorErrorNowBusySchema, { detail: "a turn is in flight" }));
  });
});

// ---------------------------------------------------------------------------
// The retry a failed terminal promises
// ---------------------------------------------------------------------------

describe("the retry a failed terminal promises", () => {
  it.each([
    ["an overloaded API", OVERLOADED, { attempt: 1 }],
    ["an unreachable API", UNREACHABLE, { attempt: 1 }],
    ["an API refusal of the request itself", INVALID_REQUEST, undefined],
    ["a failure that is not an API failure", MODEL_ERROR, undefined],
    ["a completed turn", COMPLETED, undefined],
  ])("for %s is %o", (_name, terminal, promised) => {
    // Arrange
    const h = harness();

    // Act
    const promise = h.retry.turnEnded("turn-1", terminal);

    // Assert
    expect(promise).toEqual(promised);
  });

  it("names the next attempt when a retried turn fails again", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    const promise = h.retry.turnEnded("retry-1", OVERLOADED);

    // Assert
    expect(promise).toEqual({ attempt: 2 });
  });

  it("is none for the failure the chain gives up at", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    h.clock.now = START + VENDOR_ERROR_RETRY_WINDOW_MS;

    // Act
    const promise = h.retry.turnEnded("retry-1", OVERLOADED);

    // Assert
    expect(promise).toBeUndefined();
  });

  it("is none for a turn that answered none of the shim's", () => {
    // Arrange
    const h = harness();

    // Act
    const promise = h.retry.turnEnded(undefined, OVERLOADED);

    // Assert
    expect(promise).toBeUndefined();
  });

  it("is none for another turn's failure while the chain waits", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    const promise = h.retry.turnEnded("turn-2", OVERLOADED);

    // Assert
    expect(promise).toBeUndefined();
  });

  it("is none after stand-down", () => {
    // Arrange
    const h = harness();
    h.retry.stop("the session stood down");

    // Act
    const promise = h.retry.turnEnded("turn-1", OVERLOADED);

    // Assert
    expect(promise).toBeUndefined();
  });

  it("is recorded with its turn and attempt", () => {
    // Arrange
    const h = harness();
    const before = logSinkMark();

    // Act
    h.retry.turnEnded("turn-1", OVERLOADED);

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the failed turn's terminal promises Zettel's retry; the feed draws no failure for it",
    );
    expect(records.map((record) => ({ level: record.level, turn: record.context["turn_id"], attempt: record.context["attempt"] }))).toEqual([
      { level: "info", turn: "turn-1", attempt: 1 },
    ]);
  });
});

describe("stampRetryPromise", () => {
  it("states the promised attempt on a failed terminal", () => {
    // Arrange
    const terminal = apiFailed({ case: "overloaded", value: create(conversationv1.ApiOverloadedSchema, {}) });

    // Act
    stampRetryPromise(terminal, { attempt: 3 });

    // Assert
    expect(terminal.result.case === "failure" ? terminal.result.value.retryPromised : undefined).toEqual(
      create(conversationv1.AgentFailureRetryPromisedSchema, { attempt: 3 }),
    );
  });

  it("throws for a terminal that is no failure", () => {
    // Arrange
    const terminal = frame({
      case: "success",
      value: create(conversationv1.AgentSuccessSchema, {
        outcome: { case: "completed", value: create(conversationv1.AgentCompletedSchema, {}) },
      }),
    });

    // Act
    const stamp = (): void => stampRetryPromise(terminal, { attempt: 1 });

    // Assert
    expect(stamp).toThrow("a retry was promised to a terminal that is no failure (success)");
  });
});

// ---------------------------------------------------------------------------
// A promised retry abandoned
// ---------------------------------------------------------------------------

describe("a promised retry abandoned", () => {
  it("is stated, naming the failed turn, when the vendor refuses the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the prompt queue is closed");

    // Act
    await fire(h);

    // Assert
    expect(h.states.at(-1)).toEqual({ abandoned: true, failedTurn: "turn-1", cause: "the prompt queue is closed" });
  });

  it("is stated when the session can never take the prompt", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = { kind: "unavailable", detail: "no vendor query is accepting prompts" };

    // Act
    await fire(h);

    // Assert
    expect(h.states.at(-1)).toEqual({ abandoned: true, failedTurn: "turn-1", cause: "no vendor query is accepting prompts" });
  });

  it("is stated at stand-down while the retry waits", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1", UNREACHABLE);

    // Act
    h.retry.stop("the session stood down");

    // Assert
    expect(h.states.at(-1)).toEqual({ abandoned: true, failedTurn: "turn-1", cause: "the session stood down" });
  });

  it("names the chain's latest failed turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);
    await failedTurnEnds(h, "retry-1");

    // Act
    h.retry.stop("the session stood down");

    // Assert
    expect(h.states.at(-1)).toMatchObject({ abandoned: true, failedTurn: "retry-1" });
  });

  it("is not stated at stand-down while the delivered retry runs", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.stop("the session stood down");

    // Assert
    expect(h.states.some((stated) => stated !== undefined && "abandoned" in stated)).toBe(false);
  });

  it("is not stated when a submitted prompt ends the chain", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");

    // Act
    await h.retry.yieldTo("turn-2", taken);

    // Assert
    expect(h.states.at(-1)).toBeUndefined();
  });

  it("ends the chain", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the prompt queue is closed");

    // Act
    await fire(h);

    // Assert
    expect({ standing: h.retry.standing(), standings: h.standings }).toEqual({ standing: false, standings: [true, false] });
  });

  it("records the refused prompt at ERROR with the abandoned turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.delivery = new Error("the prompt queue is closed");
    const before = logSinkMark();

    // Act
    await fire(h);

    // Assert
    const records = recordsSaying(
      logRecordsSince(before),
      "the vendor refused the retry prompt; Zettel stopped retrying and the turn keeps its failure",
    );
    expect(records.map((record) => ({ level: record.level, turn: record.context["failed_turn"], abandoned: record.context["abandoned"] }))).toEqual([
      { level: "error", turn: "turn-1", abandoned: true },
    ]);
  });

  it("records a stand-down at INFO with the abandoned turn", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const before = logSinkMark();

    // Act
    h.retry.stop("the session stood down");

    // Assert
    const records = recordsSaying(logRecordsSince(before), "the shim is standing down; the failed turn keeps its failure");
    expect(records.map((record) => ({ level: record.level, turn: record.context["failed_turn"] }))).toEqual([
      { level: "info", turn: "turn-1" },
    ]);
  });

  it("is built as the session stream's abandoned arm", () => {
    // Act
    const update = vendorErrorRetryUpdate({ abandoned: true, failedTurn: "turn-1", cause: "the prompt queue is closed" });

    // Assert
    expect(update.update.case === "vendorErrorRetry" ? update.update.value.stated : undefined).toEqual({
      case: "abandoned",
      value: create(conversationv1.SessionVendorErrorRetryAbandonedSchema, {
        failedTurn: create(conversationv1.TurnIdSchema, { value: "turn-1" }),
        cause: "the prompt queue is closed",
      }),
    });
  });
});

// ---------------------------------------------------------------------------
// A rollback of the conversation
// ---------------------------------------------------------------------------

describe("a conversation rolled back", () => {
  const PAST = "the conversation was rolled back past the failed turn; its retry has nothing left to continue";
  const KEPT = "the rollback kept the failed turn; its retry stays";
  const ABANDONED: StatedRetry = {
    abandoned: true,
    failedTurn: "turn-1",
    cause: "the conversation was rolled back past the failed turn",
  };

  /** Whether anything of H's chain is left: its standing, its timer, its latch. */
  const left = (h: Harness): { standing: boolean; scheduled: boolean; latched: boolean } => ({
    standing: h.retry.standing(),
    scheduled: h.retry.scheduled(),
    latched: h.retry.awaitingNetwork(),
  });
  const NOTHING = { standing: false, scheduled: false, latched: false };

  it("changes nothing when no chain stands", () => {
    // Arrange
    const h = harness();

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ states: h.states, standings: h.standings }).toEqual({ states: [], standings: [] });
  });

  it.each([
    { name: "waiting out its interval", terminal: OVERLOADED },
    { name: "waiting for the network", terminal: UNREACHABLE },
  ])("ends a chain $name", async ({ terminal }) => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1", terminal);

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: ABANDONED });
  });

  it("ends a chain waiting for an exhausted allowance", async () => {
    // Arrange
    const h = harness();
    h.reading = usage({ five_hour: { utilization: 100, resetsAtMs: START + 60 * MINUTE } });
    await failedTurnEnds(h, "turn-1", BLOCKING_LIMIT);

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: ABANDONED });
  });

  it("ends a chain held for a prompt being submitted", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    submitting(h, "turn-2");

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: ABANDONED });
  });

  it.each([
    { name: "refuses", answer: (submission: Submission) => submission.refuse() },
    { name: "takes", answer: (submission: Submission) => submission.take() },
  ])("brings nothing back when the vendor then $name the prompt the chain was held for", async ({ answer }) => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const submission = submitting(h, "turn-2");
    h.retry.rolledBack("turn-1");

    // Act
    await answer(submission);

    // Assert
    expect({ left: left(h), stated: h.states.at(-1), standings: h.standings }).toEqual({
      left: NOTHING,
      stated: ABANDONED,
      standings: [true, false],
    });
  });

  it("ends a chain whose retry is being delivered, and a busy answer does not revive it", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const { land } = heldDelivery(h);
    await fire(h);
    h.retry.rolledBack("turn-1");

    // Act
    await land({ kind: "busy", detail: "a rollback is in progress" });

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: ABANDONED });
  });

  it("ends a chain whose retry ran as a turn, and abandons nothing", async () => {
    // Arrange: the retry was made, so the promise was kept.
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    await fire(h);

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: undefined });
  });

  it("abandons nothing for a chain that promised nothing", async () => {
    // Arrange: the failure answered no turn of ours.
    const h = harness();
    await failedTurnEnds(h, undefined);

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: undefined });
  });

  it("keeps the chain when it cuts before a turn that ran after the failed one", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.turnFollows("turn-2");

    // Act
    h.retry.rolledBack("turn-2");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({
      left: { standing: true, scheduled: true, latched: false },
      stated: { attempt: 1, atMs: START + VENDOR_ERROR_RETRY_INTERVAL_MS, status: "API Error" },
    });
  });

  it("ends the chain when it cuts before a turn that ran before the latest failed one", async () => {
    // Arrange: turn-2 ran between the first failure and the retry that failed too.
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.turnFollows("turn-2");
    await fire(h);
    await failedTurnEnds(h, "retry-1");

    // Act
    h.retry.rolledBack("turn-2");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: { ...ABANDONED, failedTurn: "retry-1" } });
  });

  it("ends a chain whose schedule an answer withdrew, stating the abandonment", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.answered("vendor-turn");

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect({ left: left(h), stated: h.states.at(-1) }).toEqual({ left: NOTHING, stated: ABANDONED });
  });

  it("no longer owes a retry being delivered", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    heldDelivery(h);
    await fire(h);
    const before = h.stillOwed();

    // Act
    h.retry.rolledBack("turn-1");

    // Assert
    expect([before, h.stillOwed()]).toEqual([true, false]);
  });

  it("records the ending at INFO, with the failed turn and where the cut was", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    const before = logSinkMark();

    // Act
    h.retry.rolledBack("turn-0");

    // Assert
    const records = recordsSaying(logRecordsSince(before), PAST);
    expect(records.map((record) => [record.level, record.context["failed_turn"], record.context["to_before"], record.context["abandoned"]])).toEqual([
      ["info", "turn-1", "turn-0", true],
    ]);
  });

  it("records a chain it keeps at DEBUG", async () => {
    // Arrange
    const h = harness();
    await failedTurnEnds(h, "turn-1");
    h.retry.turnFollows("turn-2");
    const before = logSinkMark();

    // Act
    h.retry.rolledBack("turn-2");

    // Assert
    const records = recordsSaying(logRecordsSince(before), KEPT);
    expect(records.map((record) => [record.level, record.context["failed_turn"], record.context["to_before"]])).toEqual([["debug", "turn-1", "turn-2"]]);
  });
});

// ---------------------------------------------------------------------------
// The one way a chain ends
// ---------------------------------------------------------------------------

describe("closing a chain", () => {
  it("withdraws the standing exactly once whichever way the chain ends", async () => {
    // Arrange: one chain given up, one ended, one abandoned.
    const givenUp = harness();
    await failedTurnEnds(givenUp, "turn-1");
    await fire(givenUp);
    givenUp.clock.now = START + VENDOR_ERROR_RETRY_WINDOW_MS;
    const ended = harness();
    await failedTurnEnds(ended, "turn-1");
    const abandoned = harness();
    await failedTurnEnds(abandoned, "turn-1");

    // Act
    givenUp.retry.turnEnded("retry-1", OVERLOADED);
    await ended.retry.yieldTo("turn-2", taken);
    abandoned.retry.stop("the session stood down");

    // Assert
    expect([givenUp.standings, ended.standings, abandoned.standings]).toEqual([
      [true, false],
      [true, false],
      [true, false],
    ]);
  });

  it("leaves no timer and no latch whichever way the chain ends", async () => {
    // Arrange
    const timed = harness();
    await failedTurnEnds(timed, "turn-1");
    const latched = harness();
    await failedTurnEnds(latched, "turn-1", UNREACHABLE);

    // Act
    await timed.retry.yieldTo("turn-2", taken);
    latched.retry.stop("the session stood down");

    // Assert
    expect([timed.retry.scheduled(), timed.retry.awaitingNetwork(), latched.retry.scheduled(), latched.retry.awaitingNetwork()]).toEqual([
      false,
      false,
      false,
      false,
    ]);
  });

  it("is the only site that withdraws a chain's standing", () => {
    // Arrange
    const source = readFileSync(new URL("../../src/engine/vendor-error-retry.ts", import.meta.url), "utf8");

    // Act
    const withdrawals = source.split("this.deps.standing(false)").length - 1;

    // Assert: a hand-rolled ending elsewhere would withdraw it a second way.
    expect(withdrawals).toBe(1);
  });
});

describe("the retry carried between shims", () => {
  it("has nothing in the way of a hand-over with no chain", () => {
    expect(harness().retry.uncarried).toBeUndefined();
  });

  it("names a turn waiting for its retry as in the way", async () => {
    // Arrange
    const h = harness();

    // Act
    await failedTurnEnds(h, "turn-1");

    // Assert
    expect(h.retry.uncarried).toBe("a failed turn waits for its retry");
  });

  it("never gives a chain an id the last shim gave one", async () => {
    // Arrange
    const last = harness();
    await failedTurnEnds(last, "turn-1");
    last.retry.turnEnded("retry-1", COMPLETED);
    const next = harness();

    // Act
    next.retry.adopt(overTheWire(last.retry.carry()));

    // Assert
    expect(next.retry.carry()).toEqual(last.retry.carry());
    expect(next.retry.carry()).not.toEqual(harness().retry.carry());
  });
});
