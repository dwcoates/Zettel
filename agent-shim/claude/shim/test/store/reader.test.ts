/**
 * The READ half: the page, the pinned tail, the refused-open re-open, and the
 * pointer pass-through.
 *
 * Driven against the in-process fake store for the same reason the writer suite
 * is: open-then-watch pinning and `known_through` bounding are the STORE's
 * semantics, and a double would be asserting our beliefs about them.
 */
import { afterEach, describe, expect, it } from "vitest";
import { logRecordsSince, logSinkMark } from "../log-records.js";
import { create, equals, fromJson, type JsonObject, type JsonValue } from "@bufbuild/protobuf";
import { readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Code, ConnectError } from "@connectrpc/connect";
import { conversationv1, storev1 } from "../../src/proto.js";
import { lostShellTerminal } from "../engine/fakes.js";
import { createStoreClient, type StoreClient } from "../../src/store/client.js";
import {
  PersistenceError,
  REPAINT,
  UnreadableAnswerError,
  type AgentOpening,
  type AgentPageSession,
  type AgentTailFrame,
  type AgentTailLine,
} from "../../src/store/persistence.js";
import {
  createReader,
  readFailure,
  toHistoryEntry,
  toHistoryEntryAt,
  toStorePointer,
  transportFailure,
} from "../../src/store/reader.js";
import { READ_RETRY_POLICY, retryScheduleMs } from "../../src/store/retry.js";
import { createPersistence } from "../../src/store/writer.js";
import { producerId } from "../../src/store/keys.js";
import {
  FAKE_STORE_PAGE_SIZE,
  startFakeStore,
  type FakeStore,
  type FakeStoreOptions,
} from "../fakes/store-server.js";
import {
  agent,
  bashTailEntry,
  bashStartEntry,
  bashTerminalEntry,
  promptEntry,
  readEntry,
  socketPathForTest,
} from "./persistence-fixtures.js";
import { stubClient } from "./stub-client.js";

/**
 * Resolve `"hung"` only after the event loop has turned enough times that a
 * sub-millisecond settle must already have happened.
 *
 * The budget is in TICKS, not milliseconds: every tick is loop progress, so the
 * guard is independent of how loaded the machine is and cannot lose a race to a
 * descheduled worker.
 */
async function hangGuard(): Promise<string> {
  for (let i = 0; i < 1_000; i++)
    await new Promise((resolve) => setImmediate(resolve));
  return "hung";
}

const PRODUCER = producerId("vendor-session-1");

/** A catch-up opening from a pointer the fixture served. */
function knownThrough(
  at: conversationv1.HistoryPointer | undefined,
): AgentOpening {
  if (at === undefined)
    throw new Error("the fixture served no pointer to stand a mark on");
  return { case: "knownThrough", value: at };
}

/** The tail-only opening: no entries, the tail from now on. */
const TAIL_ONLY: AgentOpening = { case: "tailOnly" };

const BOOK = agent("book-1");

let store: FakeStore | undefined;

afterEach(async () => {
  await store?.close();
  store = undefined;
});

/**
 * A fake store with `count` rows already in `book-1`, and a live persistence.
 * `options` shapes the fake — its own page size, never a request's.
 */
async function seeded(
  name: string,
  count: number,
  options: FakeStoreOptions = {},
) {
  const started = await startFakeStore(socketPathForTest(name), options);
  store = started;
  const client = createStoreClient(started.socketPath);
  const plane = createPersistence({
    restateStart: () => undefined,
    client,
    producer: PRODUCER,
    nowMs: () => 1_000,
    sleep: async () => undefined,
  });
  for (let index = 0; index < count; index += 1) {
    plane.write([readEntry(BOOK, `unit-${index}`, `/tmp/${index}`)]);
  }
  await plane.flush();
  return { started, client, plane };
}

/**
 * `expect.objectContaining`, TYPED.
 *
 * The matcher's own declaration answers `any`, so nesting one inside an object
 * literal is an unsafe assignment — the linter's complaint is exactly right:
 * an `any` there would let a typo in the OUTER shape pass unchecked. Naming
 * the result `unknown` keeps the matcher and gives the literal a type.
 */
function containing(shape: Record<string, unknown>): unknown {
  return expect.objectContaining(shape);
}

describe("openAgentPage", () => {
  it("serves the newest entries first", async () => {
    const { plane } = await seeded("page-order", 3);

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.entries).toHaveLength(3);
    expect(unitOf(session.page.entries[0])).toBe("unit-2");
  });

  it("reports a floor when the page reached the oldest retained entry", async () => {
    const { plane } = await seeded("page-floor", 2);

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.boundary.case).toBe("floor");
  });

  it("reports more, with the pointer to walk older from, when the page is short", async () => {
    const { plane } = await seeded("page-more", 3, { pageSize: 2 });

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.boundary.case).toBe("more");
    const more = session.page.boundary.value as conversationv1.HistoryMore;
    expect(more.lastEntry?.value).not.toBe("");
  });

  it("serves each entry with the turn the store keeps for its row", async () => {
    const { plane } = await seeded("page-turn", 0);
    plane.write([promptEntry(BOOK, "turn-5", "hello")]);
    await plane.flush();

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.entries[0]?.turn?.value).toBe("turn-5");
  });

  it("serves an entry whose row no write stamped with no turn", async () => {
    const { plane } = await seeded("page-no-turn", 1);

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.entries[0]?.turn).toBeUndefined();
  });

  it("bounds the page by the caller's own high-water mark", async () => {
    const { plane } = await seeded("page-known-through", 3);
    const first = await plane.openAgentPage(BOOK, REPAINT);
    first.close();
    const newest = first.page.entries[0]?.at;

    const second = await plane.openAgentPage(BOOK, knownThrough(newest));
    second.close();

    expect(second.page.entries).toHaveLength(0);
  });

  it("passes the store's pointer through verbatim", async () => {
    const { started, plane } = await seeded("pointer-passthrough", 1);

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.entries[0]?.at?.value).toBe(
      started.book("book-1")[0]?.at?.value,
    );
  });

  it("serves a tail-only open no entries at all", async () => {
    const { plane } = await seeded("tail-only-empty", 2);

    const session = await plane.openAgentPage(BOOK, TAIL_ONLY);
    session.close();

    expect(session.page.entries).toHaveLength(0);
  });

  it("reports the floor for a tail-only open's empty page", async () => {
    const { plane } = await seeded("tail-only-floor", 2);

    const session = await plane.openAgentPage(BOOK, TAIL_ONLY);
    session.close();

    // A `more` boundary is UNBUILDABLE for an empty page: `HistoryMore.
    // last_entry` is not optional and an empty page names no entry to walk from.
    // So an empty page reports the floor, and the caller follows the tail.
    expect(session.page.boundary.case).toBe("floor");
  });

  it("renders a prompt row as the history's own prompt entry", async () => {
    const started = await startFakeStore(socketPathForTest("prompt-entry"));
    store = started;
    const plane = createPersistence({
      restateStart: () => undefined,
      client: createStoreClient(started.socketPath),
      producer: PRODUCER,
      nowMs: () => 1_000,
      sleep: async () => undefined,
    });
    plane.write([promptEntry(BOOK, "turn-1", "hello")]);
    await plane.flush();

    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    expect(session.page.entries[0]?.entry?.entry.case).toBe("userPrompt");
  });
});

describe("openAgentPage on a book with no rows yet", () => {
  /** A fake store holding NOTHING, and a live persistence pointed at it. */
  async function empty(name: string) {
    const started = await startFakeStore(socketPathForTest(name));
    store = started;
    const plane = createPersistence({
      restateStart: () => undefined,
      client: createStoreClient(started.socketPath),
      producer: PRODUCER,
      nowMs: () => 1_000,
      sleep: async () => undefined,
    });
    return { started, plane };
  }

  it("serves an EMPTY page when the producer vouches for the agent", async () => {
    // Arrange.
    const { plane } = await empty("deferred-empty-page");

    // Act.
    const session = await plane.openAgentPage(BOOK, REPAINT, () => true);
    session.close();

    // Assert.
    expect(session.page.entries).toHaveLength(0);
  });

  it("stands the tail on the book's first row", async () => {
    // Arrange.
    const { plane } = await empty("deferred-tail-stands");
    const session = await plane.openAgentPage(BOOK, REPAINT, () => true);
    const pending = session.tail[Symbol.asyncIterator]().next();

    // Act.
    plane.write([readEntry(BOOK, "unit-first", "/tmp/first")]);
    await plane.flush();
    const first = await pending;
    session.close();

    // Assert.
    expect(unitOf(entryOf(first.value as AgentTailFrame))).toBe("unit-first");
  });

  it("refuses unknown_agent when the producer does not vouch for the agent", async () => {
    // Arrange.
    const { plane } = await empty("deferred-unknown");

    // Act, Assert.
    await expect(
      plane.openAgentPage(BOOK, REPAINT, () => false),
    ).rejects.toMatchObject({
      kind: "unknown_agent",
    });
  });

  it("refuses unknown_agent when the caller vouches for nothing at all", async () => {
    // Arrange.
    const { plane } = await empty("deferred-no-predicate");

    // Act, Assert.
    await expect(plane.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "unknown_agent",
    });
  });

  it("surfaces a storage_failure even for a vouched-for agent", async () => {
    // A store that cannot be read is not a book waiting to be written.
    // Arrange.
    const { started, plane } = await empty("deferred-storage-failure");
    started.failReads(
      "OpenAgentSession",
      "storage_failure",
      "sqlite: disk I/O error",
    );

    // Act, Assert.
    await expect(
      plane.openAgentPage(BOOK, REPAINT, () => true),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("states the last entry its tail served, and none before the first", async () => {
    // Arrange.
    const { plane } = await empty("deferred-served-through");
    const session = await plane.openAgentPage(BOOK, REPAINT, () => true);
    const before = session.servedThrough();
    const pending = session.tail[Symbol.asyncIterator]().next();

    // Act.
    plane.write([readEntry(BOOK, "unit-first", "/tmp/first")]);
    await plane.flush();
    const first = await pending;
    session.close();

    // Assert.
    const at =
      (first.value as AgentTailFrame).case === "entry"
        ? (first.value as { value: conversationv1.HistoryEntryAt }).value.at
            ?.value
        : undefined;
    expect([
      before,
      session.servedThrough() === at && at !== undefined,
    ]).toEqual([undefined, true]);
  });

  it("ends a tail that was concluded before the book ever existed", async () => {
    // The teardown writes what it owes BEFORE concluding, so a book still
    // absent here holds nothing this consumer is owed.
    // Arrange.
    const { plane } = await empty("deferred-conclude");
    const session = await plane.openAgentPage(BOOK, REPAINT, () => true);
    const pending = session.tail[Symbol.asyncIterator]().next();

    // Act.
    session.concludeThrough(undefined);
    const first = await Promise.race([
      pending.then(() => "ended"),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect(first).toBe("ended");
  });
});

describe("the tail", () => {
  it("states the last entry it served: the page's newest until the tail serves one", async () => {
    // Arrange.
    const { plane } = await seeded("tail-served-through", 1);
    const session = await plane.openAgentPage(BOOK, REPAINT);
    const before = session.servedThrough();
    const iterator = session.tail[Symbol.asyncIterator]();
    const pending = iterator.next();

    // Act.
    plane.write([readEntry(BOOK, "unit-new", "/tmp/new")]);
    await plane.flush();
    const first = await pending;
    session.close();

    // Assert.
    const at = (first.value as { value: conversationv1.HistoryEntryAt }).value
      .at?.value;
    expect([
      before,
      session.servedThrough() === at && at !== undefined,
    ]).toEqual(["1", true]);
  });

  it("delivers entries written after the page, and never replays the page", async () => {
    const { plane } = await seeded("tail-pin", 1);
    const session = await plane.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    const pending = iterator.next();

    plane.write([readEntry(BOOK, "unit-new", "/tmp/new")]);
    await plane.flush();
    const first = await pending;
    session.close();

    expect(unitOf(entryOf(first.value as AgentTailFrame))).toBe("unit-new");
  });

  it("stops promptly when the session is closed, rather than hanging on the drain", async () => {
    const { plane } = await seeded("tail-close", 1);
    const session = await plane.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    const pending = iterator.next();

    session.close();

    // CANCELLING THE CALL IS HOW A STANDING TAIL ENDS: Connect's stream close
    // drains the body, which on a standing stream never completes.
    await expect(
      Promise.race([
        pending.then(() => "settled"),
        // A HANG guard, not the mechanism of success. It is counted in
        // MACROTASK TICKS rather than milliseconds on purpose: a wall-clock
        // guard races the settle, so under machine load the guard can win and
        // report a hang that never happened. A tick budget cannot.
        hangGuard(),
      ]),
    ).resolves.toBe("settled");
  });

  it("can be opened again after a close", async () => {
    const { plane } = await seeded("tail-reopen", 1);
    const first = await plane.openAgentPage(BOOK, REPAINT);
    first.close();

    const second = await plane.openAgentPage(BOOK, REPAINT);
    second.close();

    expect(second.page.entries).toHaveLength(1);
  });

  it("ends at once when a catch-up open served the pointer the teardown concludes through", async () => {
    // A WATCH OPENED BEHIND THE HEAD IS CAUGHT UP BY ITS OWN OPENING PAGE, and
    // the teardown then concludes it through the book's HEAD. If the catch-up
    // rows did not count as served, that conclusion would name a row the tail
    // was still waiting for and `KillSession` would spend its whole
    // WATCHER_CONCLUSION_BUDGET_MS on a stream that had already delivered
    // everything the consumer was owed.
    // Arrange.
    const { plane } = await seeded("tail-conclude-catchup", 4);
    const walked = await plane.openAgentPage(BOOK, REPAINT);
    walked.close();
    const behind = walked.page.entries[2]?.at;
    const head = walked.page.entries[0]?.at;
    const session = await plane.openAgentPage(BOOK, knownThrough(behind));
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act. The open's page is the catch-up, so the head is already served.
    expect(session.page.entries.map(unitOf)).toEqual(["unit-3", "unit-2"]);
    session.concludeThrough(head);

    // Assert.
    await expect(
      Promise.race([
        iterator.next().then(() => "settled"),
        // A HANG guard, not the mechanism of success. It is counted in
        // MACROTASK TICKS rather than milliseconds on purpose: a wall-clock
        // guard races the settle, so under machine load the guard can win and
        // report a hang that never happened. A tick budget cannot.
        hangGuard(),
      ]),
    ).resolves.toBe("settled");
  });

  it("ends when the head was served before an upsert of an older row", async () => {
    // AN UPSERT OF AN OLD ROW ARRIVES AT ITS ORIGINAL POINTER, which is older
    // than the head the tail already served -- so the newest pointer handed
    // over walks BACKWARD, and a conclusion through the head matched nothing.
    // The tail then stood for a row that will never be sent again and the
    // shim's KillSession spent its whole conclusion budget on it.
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () =>
        opened(
          floorPage([storedLine("2", "unit-b"), storedLine("1", "unit-a")]),
          WATCH,
        ),
      watchAgentSession: () =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("1", "unit-a") },
          }),
        ]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const upsert = await iterator.next();
    expect(unitOf(entryOf(upsert.value as AgentTailFrame))).toBe("unit-a");

    // Act.
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "2" }),
    );

    // Assert.
    await expect(
      Promise.race([
        iterator.next().then(() => "settled"),
        // A HANG guard, not the mechanism of success. It is counted in
        // MACROTASK TICKS rather than milliseconds on purpose: a wall-clock
        // guard races the settle, so under machine load the guard can win and
        // report a hang that never happened. A tick budget cannot.
        hangGuard(),
      ]),
    ).resolves.toBe("settled");
  });

  it("concludeThrough(undefined) ends the tail at once, with nothing left to wait for", async () => {
    const { plane } = await seeded("tail-conclude-unbounded", 1);
    const session = await plane.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    session.concludeThrough(undefined);

    await expect(
      Promise.race([
        iterator.next().then(() => "settled"),
        // A HANG guard, not the mechanism of success. It is counted in
        // MACROTASK TICKS rather than milliseconds on purpose: a wall-clock
        // guard races the settle, so under machine load the guard can win and
        // report a hang that never happened. A tick budget cannot.
        hangGuard(),
      ]),
    ).resolves.toBe("settled");
  });
});

describe("the refused-open convention", () => {
  it("re-opens with the last served pointer when the store refuses the watch token", async () => {
    const started = await startFakeStore(socketPathForTest("notfound"));
    store = started;
    const real = createStoreClient(started.socketPath);
    let refusals = 0;
    const reopened: (storev1.StoreItemPointer | undefined)[] = [];
    const flaky: StoreClient = {
      ...real,
      openAgentSession: async (request) => {
        reopened.push(
          request.opening.case === "knownThrough"
            ? request.opening.value
            : undefined,
        );
        return real.openAgentSession(request);
      },
      watchAgentSession: (request, signal) => {
        if (refusals === 0) {
          refusals += 1;
          return {
            async *[Symbol.asyncIterator]() {
              throw new ConnectError("unknown token", Code.NotFound);
            },
          };
        }
        return real.watchAgentSession(request, signal);
      },
    };
    const plane = createPersistence({
      restateStart: () => undefined,
      client: flaky,
      producer: PRODUCER,
      nowMs: () => 1_000,
      sleep: async () => undefined,
    });
    plane.write([readEntry(BOOK, "unit-0", "/tmp/0")]);
    await plane.flush();

    const session = await plane.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    const pending = iterator.next();
    plane.write([readEntry(BOOK, "unit-1", "/tmp/1")]);
    await plane.flush();
    const first = await pending;
    session.close();

    expect(unitOf(entryOf(first.value as AgentTailFrame))).toBe("unit-1");
    // The re-open states the caller's own high-water mark, which is what makes
    // the recovery lossless.
    expect(reopened[1]).toBeDefined();
  });

  it("records a refused token with no unasked end before it at WARN", async () => {
    // Arrange. The store refuses the fresh token of the tail's own open.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: refusedOnce(() => standingWatch([])),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await Promise.race([
      session.tail[Symbol.asyncIterator]().next(),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "warn",
        message:
          "the store refused the watch token; re-opening the book",
      }),
    );
  });

  it("records a refused token on a book re-opened across the store's restart at INFO, not WARN", async () => {
    // Arrange. The store's restart ends the watch unasked; the re-open lands
    // on the old process just before it exits, and the new one refuses that
    // re-open's token.
    const restart = acrossARestart(() => standingWatch([]));
    const reader = readerOver(restart.client);
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await Promise.race([
      session.tail[Symbol.asyncIterator]().next(),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    const records = logRecordsSince(before);
    expect(records).toContainEqual(
      expect.objectContaining({
        level: "info",
        message:
          "the store refused the token of a book re-opened across its restart; re-opening the book again",
        context: containing({ attempt: 1, budget: 3 }),
      }),
    );
    expect(records.filter((record) => record.level === "warn")).toEqual([]);
  });

  it("re-opens again from the last served pointer after a refusal across the store's restart, serving each line once", async () => {
    // Arrange. Every open carries the book so far; the last watch serves the
    // line written after it.
    const restart = acrossARestart(() =>
      standingWatch([
        create(storev1.WatchAgentSessionResponseSchema, {
          frame: { case: "line", value: storedLine("3", "unit-c") },
        }),
      ]),
    );
    const reader = readerOver(restart.client);
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act.
    const first = await iterator.next();
    const second = await iterator.next();
    session.close();

    // Assert.
    expect([
      unitOf(entryOf(first.value as AgentTailFrame)),
      unitOf(entryOf(second.value as AgentTailFrame)),
    ]).toEqual(["unit-b", "unit-c"]);
    // The opening open, the re-open after the unasked end, and the re-open
    // after the refusal, each of the latter two from the last served pointer.
    expect(restart.marks).toEqual([undefined, "1", "1"]);
  });

  it("does not spend the unasked-end budget on a refusal", async () => {
    // Arrange. Three unasked ends, each followed by a refused re-open: the
    // budget admits three ends, so the tail stands only if no refusal counted.
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => {
        watches += 1;
        if (watches <= 6) {
          return watches % 2 === 1
            ? { async *[Symbol.asyncIterator]() {} }
            : {
                async *[Symbol.asyncIterator]() {
                  throw new ConnectError("unknown token", Code.NotFound);
                },
              };
        }
        return standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("1", "unit-a") },
          }),
        ]);
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const next = await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    expect(unitOf(entryOf(next.value as AgentTailFrame))).toBe("unit-a");
  });
});

/**
 * A store client whose restart lands between a re-open and its watch.
 *
 * The opening open serves `unit-a` at pointer 1, and its watch ends unasked
 * (the old process shutting down). The re-open, on the old process in the
 * instant before it exits, serves the book unchanged under a second token,
 * which the new process refuses. The re-open after the refusal serves `unit-b`
 * at pointer 2, written meanwhile, and its watch is `then`'s. `marks` records
 * each open's `known_through`.
 */
function acrossARestart(
  then: () => AsyncIterable<storev1.WatchAgentSessionResponse>,
): { client: Partial<StoreClient>; marks: (string | undefined)[] } {
  const marks: (string | undefined)[] = [];
  const pages = [
    opened(floorPage([storedLine("1", "unit-a")]), WATCH),
    opened(floorPage([storedLine("1", "unit-a")]), WATCH_2),
    opened(
      floorPage([storedLine("2", "unit-b"), storedLine("1", "unit-a")]),
      WATCH_3,
    ),
  ];
  return {
    marks,
    client: {
      openAgentSession: async (request) => {
        marks.push(
          request.opening.case === "knownThrough"
            ? request.opening.value.value
            : undefined,
        );
        const page = pages[marks.length - 1];
        if (page === undefined)
          throw new Error(`an unexpected open, the ${String(marks.length)}th`);
        return page;
      },
      watchAgentSession: (request) => {
        switch (request.watch?.value) {
          case WATCH.value:
            return { async *[Symbol.asyncIterator]() {} };
          case WATCH_2.value:
            return {
              async *[Symbol.asyncIterator]() {
                throw new ConnectError("unknown token", Code.NotFound);
              },
            };
          default:
            return then();
        }
      },
    },
  };
}

describe("readAgentPage", () => {
  it("walks older entries from a served pointer", async () => {
    const { plane } = await seeded("older-page", 4, { pageSize: 2 });
    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();
    const more = session.page.boundary.value as conversationv1.HistoryMore;

    const older = await plane.readAgentPage(
      BOOK,
      more.lastEntry as conversationv1.HistoryPointer,
    );

    expect(older.entries).toHaveLength(2);
  });

  it("carries the served pointers, so a continuation page is a reconnect mark too", async () => {
    const { started, plane } = await seeded("older-page-pointers", 2, {
      pageSize: 1,
    });
    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();
    const more = session.page.boundary.value as conversationv1.HistoryMore;

    const older = await plane.readAgentPage(
      BOOK,
      more.lastEntry as conversationv1.HistoryPointer,
    );

    expect(older.entries[0]?.at?.value).toBe(
      started.book("book-1")[0]?.at?.value,
    );
  });

  it("refuses an empty pointer, which names no position at all", () => {
    const pointer = create(conversationv1.HistoryPointerSchema, { value: "" });

    expect(() => toStorePointer(pointer)).toThrow(PersistenceError);
  });
});

describe("failure translation", () => {
  // THE TYPED ARM DECIDES, never the detail prose. The detail is the driver's
  // text and a store maintainer may reword it at any time, so every case below
  // pairs the arm with a detail that CONTRADICTS it: a classification that
  // still read the string would fail here rather than in production.

  it("maps stale_pointer to stale_pointer", () => {
    // Arrange.
    const failure = create(storev1.OpenAgentSessionFailureSchema, {
      detail: "the disk is full",
      kind: {
        case: "stalePointer",
        value: create(storev1.OpenAgentSessionStalePointerSchema, {}),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("stale_pointer");
  });

  it("maps stale_write_mark to stale_write_mark", () => {
    // Arrange.
    const failure = create(storev1.OpenAgentSessionFailureSchema, {
      detail: "sqlite: database is locked",
      kind: {
        case: "staleWriteMark",
        value: create(storev1.OpenAgentSessionStaleWriteMarkSchema, {}),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("stale_write_mark");
  });

  it("maps the store's own unknown_agent arm to unknown_agent", () => {
    // Landing 7: the record plane, not the shim, is what knows a book exists.
    // Arrange.
    const failure = create(storev1.OpenAgentSessionFailureSchema, {
      detail: "sqlite: database is locked",
      kind: {
        case: "unknownAgent",
        value: create(storev1.OpenAgentSessionUnknownAgentSchema, {}),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("unknown_agent");
  });

  it("maps invalid_request to unknown_agent, the condition the engine can act on", () => {
    // Arrange.
    const failure = create(storev1.OpenAgentSessionFailureSchema, {
      detail: "that pointer is not in this book",
      kind: {
        case: "invalidRequest",
        value: create(storev1.OpenAgentSessionInvalidRequestSchema, {
          field: "agent",
        }),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("unknown_agent");
  });

  it("maps storage_failure to store_unavailable", () => {
    // Arrange.
    const failure = create(storev1.OpenAgentSessionFailureSchema, {
      detail: "unknown agent book-9",
      kind: {
        case: "storageFailure",
        value: create(storev1.OpenAgentSessionStorageFailureSchema, {}),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("store_unavailable");
  });

  it("treats an UNSET arm as store_unavailable rather than guessing a kinder one", () => {
    // A refusal that names no reason is a store the shim cannot trust; a kinder
    // arm would make the engine retry into a broken store.
    // Arrange.
    const failure = create(storev1.OpenAgentSessionFailureSchema, {
      detail: "that pointer names no such agent",
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("store_unavailable");
  });

  it("carries the store's detail through onto the error", () => {
    // Arrange.
    const failure = create(storev1.ReadAgentPageFailureSchema, {
      detail: "sqlite: database is locked",
      kind: {
        case: "storageFailure",
        value: create(storev1.ReadAgentPageStorageFailureSchema, {}),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).message).toBe("sqlite: database is locked");
  });

  it("maps GetLiveWork's only arm, storage_failure, to store_unavailable", () => {
    // Arrange.
    const failure = create(storev1.GetLiveWorkFailureSchema, {
      detail: "sqlite: no such table",
      kind: {
        case: "storageFailure",
        value: create(storev1.GetLiveWorkStorageFailureSchema, {}),
      },
    });

    // Act, Assert.
    expect(readFailure(failure).kind).toBe("store_unavailable");
  });

  it("raises loudly on a page line whose item arm is unset", () => {
    const line = create(storev1.StorePageLineSchema, {
      book: { case: "pageAgentId", value: BOOK },
    });

    expect(() => toHistoryEntry(line)).toThrow(PersistenceError);
  });

  it("renders a peer_message page line as a peerMessage history entry", () => {
    const line = create(storev1.StorePageLineSchema, {
      book: { case: "pageAgentId", value: BOOK },
      agentItem: create(storev1.StoreAgentItemSchema, {
        item: {
          case: "peerMessage",
          value: create(conversationv1.PeerMessageSchema, {
            agent: BOOK,
            sender: "Explore",
            body: "hi",
            id: "u1",
          }),
        },
      }),
    });

    expect(toHistoryEntry(line).entry.case).toBe("peerMessage");
  });

  it("transportFailure passes an existing PersistenceError through unchanged", () => {
    const original = new PersistenceError(
      "stale_pointer",
      "already classified",
    );

    expect(transportFailure(original)).toBe(original);
  });

  it("transportFailure wraps any other thrown value as store_unavailable", () => {
    const wrapped = transportFailure(new Error("the socket reset"));

    expect(wrapped).toBeInstanceOf(PersistenceError);
    expect(wrapped.kind).toBe("store_unavailable");
    expect(wrapped.message).toBe("the socket reset");
  });
});

/** An open for a run the caller does not hold live: refused if unstored. */
const NO_WAIT = { awaitFirstRow: false } as const;

describe("openBashRun", () => {
  it("refuses an empty handle, which names no run at all", async () => {
    const { plane } = await seeded("bash-unknown", 0);

    await expect(
      plane.openBashRun(
        create(conversationv1.DetachedWorkIdSchema, { value: "" }),
        NO_WAIT,
      ),
    ).rejects.toMatchObject({ kind: "unknown_work" });
  });

  it("replays the run's stored rows: its start, then its rendered tail", async () => {
    const { plane } = await seeded("bash-rows", 0);
    // No join to establish: the handle IS the run's own identity.
    plane.write([bashStartEntry(), bashTailEntry()]);
    await plane.flush();

    const run = await plane.openBashRun(
      create(conversationv1.DetachedWorkIdSchema, { value: "run-1" }),
      NO_WAIT,
    );
    const seen: string[] = [];
    for await (const frame of run) {
      seen.push(String(frame.result.case));
      if (seen.length === 2) break;
    }

    expect(seen).toEqual(["start", "tail"]);
  });

  it("ends the run's stream after the terminal row, as a bounded stream owes", async () => {
    const { plane } = await seeded("bash-terminal", 0);
    plane.write([bashStartEntry(), bashTerminalEntry()]);
    await plane.flush();

    const run = await plane.openBashRun(
      create(conversationv1.DetachedWorkIdSchema, { value: "run-1" }),
      NO_WAIT,
    );
    const arms: string[] = [];
    for await (const frame of run) arms.push(String(frame.result.case));

    expect(arms).toEqual(["start", "success"]);
  });

  it("refuses a run the store holds no row for", async () => {
    const { plane } = await seeded("bash-no-rows", 0);

    const run = await plane.openBashRun(
      create(conversationv1.DetachedWorkIdSchema, { value: "run-1" }),
      NO_WAIT,
    );

    await expect(
      (async () => {
        for await (const frame of run) void frame;
      })(),
    ).rejects.toMatchObject({ kind: "unknown_work" });
  });

  it("waits for the first row of a run the caller holds live", async () => {
    // Arrange: the run is announced, and its rows are the sidecar's, still to come.
    const { plane } = await seeded("bash-await", 0);
    const run = await plane.openBashRun(
      create(conversationv1.DetachedWorkIdSchema, { value: "run-1" }),
      {
        awaitFirstRow: true,
      },
    );
    const first = run[Symbol.asyncIterator]().next();

    // Act.
    plane.write([bashStartEntry()]);
    await plane.flush();

    // Assert.
    const next = await first;
    if (next.done === true)
      throw new Error("the waiting run ended without a row");
    expect(next.value.result.case).toBe("start");
  });

  it("asks the store to wait exactly when the caller holds the run live", async () => {
    // Arrange.
    const asked: boolean[] = [];
    const reader = readerOver({
      watchBashRun: (request) => ({
        async *[Symbol.asyncIterator]() {
          asked.push(request.awaitFirstRow);
          // The store closes a run's watch cleanly only after its terminal.
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashTerminalFrame() }),
          });
        },
      }),
    });
    const work = create(conversationv1.DetachedWorkIdSchema, {
      value: "run-1",
    });

    // Act.
    for await (const frame of await reader.openBashRun(work, {
      awaitFirstRow: true,
    }))
      void frame;
    for await (const frame of await reader.openBashRun(work, NO_WAIT))
      void frame;

    // Assert.
    expect(asked).toEqual([true, false]);
  });

  it("does not wait for a first row: a run refused at the open stays refused when a row lands later", async () => {
    // NEVER A SILENT WAIT (2026-09-27). The shim writes an announced run's
    // start before announcing it, so a refusal is the answer and not a race.
    const { plane } = await seeded("bash-no-wait", 0);
    const run = await plane.openBashRun(
      create(conversationv1.DetachedWorkIdSchema, { value: "run-1" }),
      NO_WAIT,
    );
    // THE EXPECTATION IS ATTACHED BEFORE THE WRITE. The refusal lands while the
    // flush below is awaited, and a rejection with no handler yet attached is
    // reported by the runner as unhandled even though it is asserted later.
    const refused = expect(
      run[Symbol.asyncIterator]().next(),
    ).rejects.toMatchObject({
      kind: "unknown_work",
    });

    plane.write([bashStartEntry()]);
    await plane.flush();

    await refused;
  });
});

/** A tail frame's entry, when it is on the `entry` arm; a retirement is not one. */
function entryOf(
  frame: AgentTailFrame | undefined,
): conversationv1.HistoryEntryAt | undefined {
  return frame?.case === "entry" ? frame.value : undefined;
}

/** The unit id a history entry's activity frame names. */
function unitOf(
  entry: conversationv1.HistoryEntryAt | undefined,
): string | undefined {
  const frame = entry?.entry?.entry;
  if (frame?.case !== "agentFrame") return undefined;
  const result = frame.value.result;
  if (result.case !== "update") return undefined;
  const update = result.value.update;
  if (update.case !== "activity") return undefined;
  return update.value.activityId?.value;
}

// ---------------------------------------------------------------------------
// A store that answers with a MALFORMED message
//
// The fake store speaks the contract, so it can never produce these. They are
// driven against a hand-built `StoreClient` — the interface exists to be
// implementable by hand — because the reader's whole job on a malformed answer
// is to refuse it loudly rather than forward half a record.
// ---------------------------------------------------------------------------

/**
 * A reader over a hand-built store client.
 *
 * The backoff is taken instantly: the retry SCHEDULE is what
 * `test/store/retry.test.ts` asserts, and a suite that waited the real one out
 * would spend seconds per refusal.
 */
function readerOver(
  overrides: Partial<StoreClient>,
  options: Pick<Parameters<typeof createReader>[0], "monotonicMs"> = {},
) {
  return createReader({
    client: stubClient(overrides),
    sleep: () => Promise.resolve(),
    ...options,
  });
}

/** A shell run's start frame, exactly as the shared fixture writes it. */
function bashStartFrame(): conversationv1.AgentBash {
  const item = bashStartEntry().item;
  if (item.kind !== "bash_run")
    throw new Error("the bash start fixture is no longer a run row");
  return item.frame;
}

/** A shell run's terminal frame, exactly as the shared fixture writes it. */
function bashTerminalFrame(): conversationv1.AgentBash {
  const item = bashTerminalEntry().item;
  if (item.kind !== "bash_run")
    throw new Error("the bash terminal fixture is no longer a run row");
  return item.frame;
}

/** One read unit's frame, exactly as the shared fixture writes it. */
function readFrame(unitValue: string): conversationv1.AgentFrame {
  const item = readEntry(BOOK, unitValue, `/tmp/${unitValue}`).item;
  if (item.kind !== "frame")
    throw new Error("the read fixture is no longer a frame");
  return item.frame;
}

/** One stored line at a pointer, carrying a read unit's frame. */
function storedLine(
  pointerValue: string,
  unitValue: string,
): storev1.StoreLineAt {
  return create(storev1.StoreLineAtSchema, {
    at: create(storev1.StoreItemPointerSchema, { value: pointerValue }),
    line: create(storev1.StorePageLineSchema, {
      book: { case: "pageAgentId", value: BOOK },
      agentItem: create(storev1.StoreAgentItemSchema, {
        item: { case: "agentFrame", value: readFrame(unitValue) },
      }),
    }),
  });
}

/** A page at its floor, holding `lines` newest-first. */
/** The refusal the store gives for a book it holds no row for. */
function noSuchBook(): storev1.OpenAgentSessionResponse {
  return create(storev1.OpenAgentSessionResponseSchema, {
    result: {
      case: "failure",
      value: create(storev1.OpenAgentSessionFailureSchema, {
        detail: "no agent row",
        kind: {
          case: "unknownAgent",
          value: create(storev1.OpenAgentSessionUnknownAgentSchema, {}),
        },
      }),
    },
  });
}

function floorPage(lines: storev1.StoreLineAt[]): storev1.AgentSessionPage {
  return create(storev1.AgentSessionPageSchema, {
    lines,
    boundary: {
      case: "floor",
      value: create(storev1.ReadAgentPageFloorSchema, {}),
    },
  });
}

/** The watch token every hand-built open pins its tail on. */
const WATCH = create(storev1.AgentSessionTokenSchema, { value: "watch-1" });

/**
 * An `OpenAgentSession` that succeeded, with whatever page and token are given.
 *
 * `watch` is REQUIRED rather than defaulted: a default would turn the very
 * `undefined` these tests are about back into a token.
 */
function opened(
  page: storev1.AgentSessionPage | undefined,
  watch: storev1.AgentSessionToken | undefined,
  newest?: string,
): storev1.OpenAgentSessionResponse {
  return create(storev1.OpenAgentSessionResponseSchema, {
    result: {
      case: "success",
      value: create(storev1.OpenAgentSessionSuccessSchema, {
        page,
        watch,
        ...(newest === undefined
          ? {}
          : {
              newest: create(storev1.StoreItemPointerSchema, { value: newest }),
            }),
      }),
    },
  });
}

/** A watch that pushes `frames` and then stands forever, as a real tail does. */
function standingWatch(
  frames: storev1.WatchAgentSessionResponse[],
): AsyncIterable<storev1.WatchAgentSessionResponse> {
  return {
    async *[Symbol.asyncIterator]() {
      for (const frame of frames) yield frame;
      await new Promise<never>(() => undefined);
    },
  };
}

/** A watch that pushes `frames` and then raises, as a stream that failed does. */
function raisingWatch(
  frames: storev1.WatchAgentSessionResponse[],
  raise: () => unknown,
): AsyncIterable<storev1.WatchAgentSessionResponse> {
  return {
    async *[Symbol.asyncIterator]() {
      for (const frame of frames) yield frame;
      throw raise();
    },
  };
}

/** One pushed line at a pointer, carrying a read unit's frame. */
function linePush(pointerValue: string, unitValue: string): storev1.WatchAgentSessionResponse {
  return create(storev1.WatchAgentSessionResponseSchema, {
    frame: { case: "line", value: storedLine(pointerValue, unitValue) },
  });
}

/** A watch that serves one line and is then ended by the store. */
function lineThenEnd(line: storev1.StoreLineAt): AsyncIterable<storev1.WatchAgentSessionResponse> {
  return {
    async *[Symbol.asyncIterator]() {
      yield create(storev1.WatchAgentSessionResponseSchema, { frame: { case: "line", value: line } });
    },
  };
}

/** The units a tail serves until it ends. */
async function served(tail: AsyncIterable<AgentTailFrame>): Promise<(string | undefined)[]> {
  const units: (string | undefined)[] = [];
  for await (const frame of tail) units.push(unitOf(entryOf(frame)));
  return units;
}

describe("a malformed opening page", () => {
  it("refuses a line whose pointer is the empty string, which names no position", async () => {
    // Arrange.
    const page = floorPage([storedLine("", "unit-0")]);
    const reader = readerOver({
      openAgentSession: async () => opened(page, WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "stale_pointer",
    });
  });

  it("refuses a line that carries no pointer at all", async () => {
    // Arrange.
    const line = create(storev1.StoreLineAtSchema, {
      line: create(storev1.StorePageLineSchema, {
        book: { case: "pageAgentId", value: BOOK },
        agentItem: create(storev1.StoreAgentItemSchema, {
          item: { case: "agentFrame", value: readFrame("unit-0") },
        }),
      }),
    });
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([line]), WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("refuses a line that carries a pointer but no content", async () => {
    // Arrange.
    const line = create(storev1.StoreLineAtSchema, {
      at: create(storev1.StoreItemPointerSchema, { value: "1" }),
    });
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([line]), WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("refuses a page that says older lines remain but names no pointer to walk from", async () => {
    // Arrange.
    const page = create(storev1.AgentSessionPageSchema, {
      lines: [storedLine("2", "unit-1")],
      boundary: {
        case: "more",
        value: create(storev1.ReadAgentPageMoreSchema, {}),
      },
    });
    const reader = readerOver({
      openAgentSession: async () => opened(page, WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("refuses a page with no boundary arm set at all", async () => {
    // A page that says neither "more" nor "floor" cannot tell a consumer
    // whether it has reached the start of the book.
    // Arrange.
    const page = create(storev1.AgentSessionPageSchema, {
      lines: [storedLine("1", "unit-0")],
    });
    const reader = readerOver({
      openAgentSession: async () => opened(page, WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });
});

describe("a malformed OpenAgentSession answer", () => {
  it("refuses an answer with no result arm set", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () =>
        create(storev1.OpenAgentSessionResponseSchema, {}),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("refuses a success that carries no page", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(undefined, WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("refuses a success that carries no watch token, since the tail could not be pinned", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), undefined),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("reports a store that cannot be reached at all as unavailable", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: () => Promise.reject(new Error("connect ECONNREFUSED")),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
      message: "connect ECONNREFUSED",
    });
  });
});

describe("the tail against a malformed or ending watch", () => {
  it("refuses a pushed frame with no arm set, line or retired", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([create(storev1.WatchAgentSessionResponseSchema, {})]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(
      session.tail[Symbol.asyncIterator]().next(),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("keeps standing when the store ends the watch without refusing it", async () => {
    // THE STORE ENDING A STANDING WATCH IS NOT A CONCLUSION. Its own handler
    // returns a clean end of stream when it shuts down, and this tail used to
    // stop there -- which ended the shim's WatchAgent while the session lived,
    // silently, and reached the daemon as a severed link. The recovery is the
    // refused token's: re-open from the last served pointer and carry on.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? { async *[Symbol.asyncIterator]() {} }
          : standingWatch([
              create(storev1.WatchAgentSessionResponseSchema, {
                frame: { case: "line", value: storedLine("1", "unit-a") },
              }),
            ]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const served: (string | undefined)[] = [];
    for await (const entry of session.tail) {
      served.push(unitOf(entryOf(entry)));
      break;
    }
    session.close();

    // Assert.
    expect(served).toEqual(["unit-a"]);
  });

  it("re-opens from the last served pointer when the store ends the watch", async () => {
    // The recovery is lossless only if it states the caller's own high-water
    // mark, so the rows written during the gap come back in the catch-up page.
    // Arrange.
    const reopened: (storev1.StoreItemPointer | undefined)[] = [];
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async (request) => {
        reopened.push(
          request.opening.case === "knownThrough"
            ? request.opening.value
            : undefined,
        );
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? {
              async *[Symbol.asyncIterator]() {
                yield create(storev1.WatchAgentSessionResponseSchema, {
                  frame: { case: "line", value: storedLine("7", "unit-a") },
                });
              },
            }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act. The first entry, then the end that forces the re-open.
    await iterator.next();
    const raced = await Promise.race([
      iterator.next().then(() => "served"),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect(raced).toBe("hung");
    expect(reopened[1]?.value).toBe("7");
  });

  it("never re-serves a line the re-open carries that was already served unchanged", async () => {
    // THE RE-OPEN'S LOWER BOUND WALKS BACKWARD: it is the LAST pointer served,
    // and an upsert of an old row is served at that row's original pointer.
    // After a store restart the catch-up page then carried rows the consumer
    // already held -- the previous turn's terminal among them -- and the
    // daemon ended the turn now running with it (2026-09-23).
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(
              floorPage([storedLine("2", "unit-b"), storedLine("1", "unit-a")]),
              WATCH,
            )
          : opened(
              floorPage([storedLine("3", "unit-c"), storedLine("2", "unit-b")]),
              WATCH_2,
            );
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? {
              async *[Symbol.asyncIterator]() {
                // The upsert of the oldest row walks the bound back to "1".
                yield create(storev1.WatchAgentSessionResponseSchema, {
                  frame: {
                    case: "line",
                    value: storedLine("1", "unit-a-updated"),
                  },
                });
              },
            }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    await iterator.next();

    // Act. The watch ends; the re-open carries "2" again, unchanged, then "3".
    const next = await iterator.next();
    session.close();

    // Assert.
    expect(unitOf(entryOf(next.value as AgentTailFrame))).toBe("unit-c");
  });

  it("still serves a line the re-open carries at a served pointer when its content changed", async () => {
    // The bound is kept precisely so an update to an old row is not lost: the
    // same pointer with new content is new information.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(
              floorPage([storedLine("2", "unit-b"), storedLine("1", "unit-a")]),
              WATCH,
            )
          : opened(floorPage([storedLine("2", "unit-b-updated")]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? {
              async *[Symbol.asyncIterator]() {
                yield create(storev1.WatchAgentSessionResponseSchema, {
                  frame: {
                    case: "line",
                    value: storedLine("1", "unit-a-updated"),
                  },
                });
              },
            }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    await iterator.next();

    // Act.
    const next = await iterator.next();
    session.close();

    // Assert.
    expect(unitOf(entryOf(next.value as AgentTailFrame))).toBe(
      "unit-b-updated",
    );
  });

  it("records the lines a re-open withheld as already served", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([storedLine("1", "unit-a")]), WATCH)
          : opened(
              floorPage([storedLine("3", "unit-c"), storedLine("1", "unit-a")]),
              WATCH_2,
            );
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? { async *[Symbol.asyncIterator]() {} }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "info",
        message:
          "the re-opened book carried lines already served unchanged; they were not served again",
        context: containing({ replayed: 1 }),
      }),
    );
  });

  it("records an unasked ending inside the budget as the recovery it is", async () => {
    // THE SILENCE WAS THE DEFECT, and so was the WARN that replaced it: an
    // ORDERED store restart ends every standing watch once and this side
    // re-opens on its own budget, so the record is lifecycle at INFO. The
    // fault is the BUDGET being spent, and that record is still ERROR.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? { async *[Symbol.asyncIterator]() {} }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await Promise.race([
      session.tail[Symbol.asyncIterator]().next(),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "info",
        message:
          "the store ended a standing watch that nothing asked it to end; re-opening the book",
        context: containing({ attempt: 1, budget: 3 }),
      }),
    );
  });

  it("gives up once the store has ended one more re-opened watch than the budget allows", async () => {
    // A store that accepts a token and ends the stream again cannot be
    // recovered from, and a tail that kept re-opening would spin against it.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => ({ async *[Symbol.asyncIterator]() {} }),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(
      session.tail[Symbol.asyncIterator]().next(),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
    // The opening open, plus one re-open per end the budget admitted.
    expect(opens).toBe(1 + 3);
  });

  it("gives up on a store that serves only a line the consumer holds before each end", async () => {
    // A store opens every watch by saying each open block again, so ending
    // every watch it opens still serves that line each time.
    // Arrange.
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => {
        watches += 1;
        return lineThenEnd(storedLine("1", "unit-a"));
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(served(session.tail)).rejects.toMatchObject({ kind: "store_unavailable" });
    // The first watch's line is news; the three after it only repeat it.
    expect(watches).toBe(1 + 3);
  });

  it("relays a line the consumer already holds", async () => {
    // Arrange.
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => {
        watches += 1;
        return watches === 1
          ? lineThenEnd(storedLine("1", "unit-a"))
          : standingWatch(
              ["unit-a", "unit-b"].map((name, at) =>
                create(storev1.WatchAgentSessionResponseSchema, {
                  frame: { case: "line", value: storedLine(String(at + 1), name) },
                }),
              ),
            );
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.concludeThrough(create(conversationv1.HistoryPointerSchema, { value: "2" }));

    // Act, Assert.
    await expect(served(session.tail)).resolves.toEqual(["unit-a", "unit-a", "unit-b"]);
  });

  it("starts the budget over for a line that says something new at a place already served", async () => {
    // Arrange: every watch ends, and each says the one block again with more in it.
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => {
        watches += 1;
        return lineThenEnd(storedLine("1", `unit-${String(Math.min(watches, 6))}`));
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert: six ends brought news, and three more did not.
    await expect(served(session.tail)).rejects.toMatchObject({ kind: "store_unavailable" });
    expect(watches).toBe(6 + 3);
  });

  it("records giving up on a store that keeps ending the re-opened watch", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => ({ async *[Symbol.asyncIterator]() {} }),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await expect(
      session.tail[Symbol.asyncIterator]().next(),
    ).rejects.toBeInstanceOf(PersistenceError);

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "error",
        message:
          "gave up re-opening an agent's tail: the store keeps ending a standing watch nothing asked it to end",
      }),
    );
  });

  /** Every end the stream can raise that the tail absorbs by re-opening, and its record. */
  const RAISED_ENDS = [
    {
      name: "the store says it overflowed",
      raise: () => new ConnectError("the subscriber fell too far behind", Code.ResourceExhausted),
      end: "overflowed",
      message:
        "the store ended a standing watch that fell behind its buffer; re-opening the book",
    },
    {
      name: "a crashed store cut the connection",
      raise: () => new ConnectError("aborted", Code.Aborted),
      end: "broken",
      message: "a standing watch broke under this tail; re-opening the book",
    },
    {
      name: "a crashed store left no end of stream",
      raise: () => new ConnectError("protocol error: missing EndStreamResponse", Code.InvalidArgument),
      end: "broken",
      message: "a standing watch broke under this tail; re-opening the book",
    },
    {
      name: "the socket raised an error of its own",
      raise: () => new Error("read ECONNRESET"),
      end: "broken",
      message: "a standing watch broke under this tail; re-opening the book",
    },
  ];

  /**
   * A store whose first watch serves `unit-a` at 7 and then raises, and whose
   * re-open carries that line again under `unit-b` at 8, written meanwhile;
   * the re-opened watch serves `unit-c` at 9 and stands. `marks` records each
   * open's `known_through`.
   */
  function raisingMidRun(raise: () => unknown): { reader: ReturnType<typeof readerOver>; marks: (string | undefined)[] } {
    const marks: (string | undefined)[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        marks.push(request.opening.case === "knownThrough" ? request.opening.value.value : undefined);
        return marks.length === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([storedLine("8", "unit-b"), storedLine("7", "unit-a")]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? raisingWatch([linePush("7", "unit-a")], raise)
          : standingWatch([linePush("9", "unit-c")]),
    });
    return { reader, marks };
  }

  /** The units of the next `count` entries a tail serves. */
  async function nextUnits(tail: AsyncIterable<AgentTailFrame>, count: number): Promise<(string | undefined)[]> {
    const units: (string | undefined)[] = [];
    for await (const frame of tail) {
      units.push(unitOf(entryOf(frame)));
      if (units.length === count) break;
    }
    return units;
  }

  it.each(RAISED_ENDS)("serves the lines before, during and after the gap, each once, when $name", async (tt) => {
    // Arrange.
    const { reader, marks } = raisingMidRun(tt.raise);
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const units = await nextUnits(session.tail, 3);
    session.close();

    // Assert.
    expect(units).toEqual(["unit-a", "unit-b", "unit-c"]);
    expect(marks).toEqual([undefined, "7"]);
  });

  it.each(RAISED_ENDS)("records the re-open at info, with what was raised, when $name", async (tt) => {
    // Arrange.
    const { reader } = raisingMidRun(tt.raise);
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await nextUnits(session.tail, 2);
    session.close();

    // Assert.
    const raised = tt.raise();
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "info",
        message: tt.message,
        context: containing({ served_through: "7", attempt: 1, budget: 3, detail: raised.message }),
      }),
    );
  });

  it.each(RAISED_ENDS)("gives up past the budget, saying so at error, when every watch ends because $name", async (tt) => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => raisingWatch([], tt.raise),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    const next = session.tail[Symbol.asyncIterator]().next();

    // Assert. The opening open, plus one re-open per end the budget admitted.
    await expect(next).rejects.toMatchObject({ kind: "store_unavailable" });
    expect(opens).toBe(1 + 3);
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "error",
        message:
          "gave up re-opening an agent's tail: the store keeps ending a standing watch nothing asked it to end",
        context: containing({ attempts: 4, last_end: tt.end, last_raised: tt.raise().message }),
      }),
    );
  });

  it("spends no budget on a watch that overflowed after serving a line", async () => {
    // Arrange. More overflows than the budget admits, each after a new line.
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => {
        watches += 1;
        return raisingWatch(
          [linePush(String(watches), `unit-${String(watches)}`)],
          () => new ConnectError("the subscriber fell too far behind", Code.ResourceExhausted),
        );
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const units = await nextUnits(session.tail, 6);
    session.close();

    // Assert.
    expect(units).toEqual(["unit-1", "unit-2", "unit-3", "unit-4", "unit-5", "unit-6"]);
  });

  it("raises store_unavailable when a crashed store stays down through the re-open's schedule", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        if (opens > 1) throw new Error("connect ENOENT store.sock");
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => raisingWatch([], () => new ConnectError("aborted", Code.Aborted)),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(session.tail[Symbol.asyncIterator]().next()).rejects.toMatchObject({
      kind: "store_unavailable",
      message: "connect ENOENT store.sock",
    });
  });

  it("does not re-open for a frame it cannot relay: the book would hold the same line", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => standingWatch([create(storev1.WatchAgentSessionResponseSchema, {})]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    await expect(session.tail[Symbol.asyncIterator]().next()).rejects.toBeInstanceOf(PersistenceError);

    // Assert.
    expect(opens).toBe(1);
  });

  it("ends the tail on the very entry the teardown concluded it through", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("7", "unit-last") },
          }),
        ]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "7" }),
    );

    // Act.
    const served: (string | undefined)[] = [];
    for await (const entry of session.tail) served.push(unitOf(entryOf(entry)));

    // Assert. The concluded entry is DELIVERED and then the stream ends.
    expect(served).toEqual(["unit-last"]);
  });

  it("refuses a re-open that answers with no watch token", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([]), undefined);
      },
      watchAgentSession: () => ({
        async *[Symbol.asyncIterator]() {
          throw new ConnectError("unknown token", Code.NotFound);
        },
      }),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(
      session.tail[Symbol.asyncIterator]().next(),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("yields the re-open's own page in write order before the tail continues", async () => {
    // The re-open's page is bounded by the last pointer served, so everything
    // it carries is news the consumer is owed -- oldest first, as a tail is.
    // Arrange.
    let opens = 0;
    let refused = false;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(
              floorPage([storedLine("2", "unit-b"), storedLine("1", "unit-a")]),
              WATCH,
            );
      },
      watchAgentSession: () => {
        if (!refused) {
          refused = true;
          return {
            async *[Symbol.asyncIterator]() {
              throw new ConnectError("unknown token", Code.NotFound);
            },
          };
        }
        return standingWatch([]);
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act.
    const first = await iterator.next();
    const second = await iterator.next();
    session.close();

    // Assert.
    expect([
      unitOf(entryOf(first.value as AgentTailFrame)),
      unitOf(entryOf(second.value as AgentTailFrame)),
    ]).toEqual(["unit-a", "unit-b"]);
  });
});

describe("the deferred book, against a hand-built store", () => {
  it("serves the rows that landed while it waited, then follows the tail", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => {
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("2", "unit-b") },
          }),
        ]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const first = iterator.next();

    // Act.
    reader.noteAgentRows(["book-1"]);
    const a = await first;
    const b = await iterator.next();
    session.close();

    // Assert. The page it waited for comes first, then the live tail.
    expect([
      unitOf(entryOf(a.value as AgentTailFrame)),
      unitOf(entryOf(b.value as AgentTailFrame)),
    ]).toEqual(["unit-a", "unit-b"]);
  });

  it("ends the tail on a conclusion through a pointer it served out of the opening page", async () => {
    // Arrange: a book deferred until a write lands, whose rows then arrive in
    // the real session's OPENING PAGE rather than down its tail. That page is
    // served by the deferred wrapper, so the inner session never sees those
    // pointers go out — and a teardown concluding through the book's head used
    // to leave this tail standing for a row that had already been handed over.
    const reader = readerOver({
      openAgentSession: async () => {
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const first = iterator.next();
    reader.noteAgentRows(["book-1"]);
    const served = await first;
    expect(unitOf(entryOf(served.value as AgentTailFrame))).toEqual("unit-a");

    // Act: the teardown concludes through the head of the book, which is the
    // pointer just served.
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "1" }),
    );

    // Assert: the tail ENDS, rather than standing out the conclusion budget
    // the shim's KillSession bounds it with.
    expect((await iterator.next()).done).toBe(true);
  });

  it("ends the tail, serving nothing, when the session is closed while the book is being opened", async () => {
    // Arrange.
    let session: AgentPageSession | undefined = undefined;
    const reader = readerOver({
      openAgentSession: async () => {
        // The consumer walks away in the very window the open is in flight.
        session?.close();
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const first = iterator.next();

    // Act.
    reader.noteAgentRows(["book-1"]);
    const next = await first;

    // Assert.
    expect(next.done).toBe(true);
  });
});

describe("a watch on a book the producer vouches for", () => {
  it.each([
    { vouching: "a producer that vouches", known: () => true, want: true },
    {
      vouching: "a producer that no longer vouches",
      known: () => false,
      want: false,
    },
    { vouching: "no producer at all", known: undefined, want: false },
  ])("opens vouched only for $vouching", async ({ known, want }) => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT, known);
    session.close();

    // Assert.
    expect(requests.map((request) => request.vouched)).toEqual([want]);
  });

  it("serves the store's empty page, then the first row the store pushes", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("1", "unit-a") },
          }),
        ]),
    });

    // Act.
    const session = await reader.openAgentPage(
      BOOK,
      { case: "tailOnly" },
      () => true,
    );
    const first = await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    expect([
      session.page.entries.length,
      session.foundNothing,
      unitOf(entryOf(first.value as AgentTailFrame)),
    ]).toEqual([0, true, "unit-a"]);
  });

  it("re-opens vouched when the store ends the watch of a book still empty", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([]), requests.length === 1 ? WATCH : WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? {
              async *[Symbol.asyncIterator]() {
                // The store ends the watch with nothing asked of it.
              },
            }
          : standingWatch([
              create(storev1.WatchAgentSessionResponseSchema, {
                frame: { case: "line", value: storedLine("1", "unit-a") },
              }),
            ]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);

    // Act.
    await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    expect(requests.map((request) => request.vouched)).toEqual([true, true]);
  });

  it("opens a minted book's store session vouched once its first write lands", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const pending = session.tail[Symbol.asyncIterator]().next();

    // Act.
    reader.noteAgentRows(["book-1"]);
    await pending;
    session.close();

    // Assert.
    expect(requests.map((request) => request.vouched)).toEqual([true]);
  });
});

describe("a minted id's absence, against one-shot answers", () => {
  it.each([
    { answer: "an empty book", newest: undefined, wantOpens: 1 },
    { answer: "a book with a newest line", newest: "p9", wantOpens: 2 },
  ])("ends only on $answer", async ({ newest, wantOpens }) => {
    // Arrange: a vouched read of a minted book is answered by the store.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([]), WATCH, newest);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    await reader.readBookHead(BOOK, () => true);

    // Act: a watch after it either still defers or asks the store.
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    session.close();

    // Assert.
    expect(opens).toBe(wantOpens);
  });
});

describe("readAgentPage against a store that misbehaves", () => {
  const AFTER = create(conversationv1.HistoryPointerSchema, { value: "9" });

  it("reports a store that cannot be reached as unavailable", async () => {
    // Arrange.
    const reader = readerOver({
      readAgentPage: () => Promise.reject(new Error("connect ECONNREFUSED")),
    });

    // Act, Assert.
    await expect(reader.readAgentPage(BOOK, AFTER)).rejects.toMatchObject({
      kind: "store_unavailable",
      message: "connect ECONNREFUSED",
    });
  });

  it("raises the store's own refusal under the arm the store named", async () => {
    // Arrange.
    const started = await startFakeStore(
      socketPathForTest("older-page-refused"),
    );
    store = started;
    const plane = createPersistence({
      restateStart: () => undefined,
      client: createStoreClient(started.socketPath),
      producer: PRODUCER,
      nowMs: () => 1_000,
      sleep: async () => undefined,
    });
    started.failReads(
      "ReadAgentPage",
      "stale_pointer",
      "that pointer is not in this book",
    );

    // Act, Assert.
    await expect(plane.readAgentPage(BOOK, AFTER)).rejects.toMatchObject({
      kind: "stale_pointer",
    });
  });

  it("refuses an answer with no result arm set", async () => {
    // Arrange.
    const reader = readerOver({
      readAgentPage: async () =>
        create(storev1.ReadAgentPageResponseSchema, {}),
    });

    // Act, Assert.
    await expect(reader.readAgentPage(BOOK, AFTER)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });
});

describe("openBashRun against a store that misbehaves", () => {
  const WORK = create(conversationv1.DetachedWorkIdSchema, { value: "run-1" });

  /** Drain a run's stream, so its refusal surfaces. */
  async function drain(
    run: AsyncIterable<conversationv1.AgentBash>,
  ): Promise<void> {
    for await (const frame of run) void frame;
  }

  it("refuses a pushed row that carries no frame", async () => {
    // Arrange.
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          yield create(storev1.WatchBashRunResponseSchema, {});
        },
      }),
    });

    // Act, Assert.
    await expect(
      drain(await reader.openBashRun(WORK, NO_WAIT)),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("reports a transport failure as unavailable rather than as an absent run", async () => {
    // Arrange.
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          throw new Error("the socket reset");
        },
      }),
    });

    // Act, Assert.
    await expect(
      drain(await reader.openBashRun(WORK, NO_WAIT)),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("replays an open the store's restart cut before the first row, and follows the run", async () => {
    // Arrange: the store's socket is down for the first two opens.
    let asks = 0;
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          asks += 1;
          if (asks <= 2) throw new Error("connect ENOENT store.sock");
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashTerminalFrame() }),
          });
        },
      }),
    });

    // Act.
    const arms: string[] = [];
    for await (const frame of await reader.openBashRun(WORK, NO_WAIT)) arms.push(String(frame.result.case));

    // Assert.
    expect(asks).toBe(3);
    expect(arms).toEqual(["start", "success"]);
  });

  it("replays an open the store's shutdown ended Unavailable before the first row, and serves the next open's rows", async () => {
    // Arrange: the store shuts down while the watch waits for its first row,
    // and the next store serves the run.
    let asks = 0;
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          asks += 1;
          if (asks === 1) throw new ConnectError("the store is shutting down", Code.Unavailable);
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashTerminalFrame() }),
          });
        },
      }),
    });

    // Act.
    const arms: string[] = [];
    for await (const frame of await reader.openBashRun(WORK, { awaitFirstRow: true })) arms.push(String(frame.result.case));

    // Assert.
    expect(asks).toBe(2);
    expect(arms).toEqual(["start", "success"]);
  });

  it.each([
    ["before any row", 0],
    ["after its start", 1],
  ])("cancels the store's call and ends quietly when the caller's signal aborts %s", async (_when, rows) => {
    // Arrange: a store that serves `rows` rows and then waits for the cancel.
    const caller = new AbortController();
    let asks = 0;
    let parked: () => void = () => undefined;
    const waiting = new Promise<void>((resolve) => {
      parked = resolve;
    });
    const reader = readerOver({
      watchBashRun: (_request: unknown, signal: AbortSignal) => ({
        async *[Symbol.asyncIterator]() {
          asks += 1;
          for (let row = 0; row < rows; row += 1) {
            yield create(storev1.WatchBashRunResponseSchema, {
              row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
            });
          }
          await new Promise<void>((_resolve, reject) => {
            signal.addEventListener("abort", () => {
              reject(new ConnectError("This operation was aborted", Code.Canceled));
            });
            parked();
          });
        },
      }),
    });
    const before = logSinkMark();
    const ended = drain(await reader.openBashRun(WORK, { awaitFirstRow: true, signal: caller.signal }));
    await waiting;

    // Act.
    caller.abort();
    await ended;

    // Assert.
    expect(asks).toBe(1);
    expect(logRecordsSince(before).filter((record) => record.level === "error")).toEqual([]);
  });

  it("refuses as store_unavailable a watch the store closed cleanly before the run's terminal", async () => {
    // Arrange: a clean close short of the terminal breaks the store's contract.
    let asks = 0;
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          asks += 1;
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
        },
      }),
    });

    // Act.
    const ended = drain(await reader.openBashRun(WORK, NO_WAIT));

    // Assert.
    await expect(ended).rejects.toMatchObject({ kind: "store_unavailable" });
    expect(asks).toBe(1);
  });

  it("records at error a watch the store closed cleanly before the run's terminal, naming the run and the rows served", async () => {
    // Arrange.
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
        },
      }),
    });
    const before = logSinkMark();

    // Act.
    await drain(await reader.openBashRun(WORK, NO_WAIT)).catch(() => undefined);

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "error",
        message: "the store closed a shell run's watch before its terminal",
        context: containing({ run: "run-1", rows_served: 1, cause: "the store's stream ended cleanly with no terminal row served" }),
      }),
    );
  });

  it("ends normally when the store closes the watch cleanly after the run's terminal", async () => {
    // Arrange: the terminal, then a late delta the replay serves after it.
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashTerminalFrame() }),
          });
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
        },
      }),
    });

    // Act.
    const arms: string[] = [];
    for await (const frame of await reader.openBashRun(WORK, NO_WAIT)) arms.push(String(frame.result.case));

    // Assert.
    expect(arms).toEqual(["start", "success", "start"]);
  });

  it("ends normally when a store from before 2026-12-24 closes the watch cleanly after a LOST terminal", async () => {
    // Arrange.
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: lostShellTerminal() }),
          });
        },
      }),
    });

    // Act, Assert.
    await expect(drain(await reader.openBashRun(WORK, NO_WAIT))).resolves.toBeUndefined();
  });

  it("does not replay a run the store cut after its first row", async () => {
    // Arrange: a row was served, so a replay would repeat it.
    let asks = 0;
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          asks += 1;
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, { frame: bashStartFrame() }),
          });
          throw new Error("the socket reset");
        },
      }),
    });

    // Act.
    const ended = drain(await reader.openBashRun(WORK, NO_WAIT));

    // Assert.
    await expect(ended).rejects.toMatchObject({ kind: "store_unavailable" });
    expect(asks).toBe(1);
  });

  it("asks the store exactly once for a run it refuses", async () => {
    // Arrange.
    let asks = 0;
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          asks += 1;
          throw new ConnectError("no such run", Code.NotFound);
        },
      }),
    });

    // Act.
    await drain(await reader.openBashRun(WORK, NO_WAIT)).catch(() => undefined);

    // Assert.
    expect(asks).toBe(1);
  });

  it("refuses as unknown_work a run the store refuses after serving it", async () => {
    // Arrange: a refusal is the store saying "no such run" however late it
    // comes; it is never re-read as a transport failure.
    const reader = readerOver({
      watchBashRun: () => ({
        async *[Symbol.asyncIterator]() {
          yield create(storev1.WatchBashRunResponseSchema, {
            row: create(storev1.StoreAgentBashSchema, {
              frame: bashStartFrame(),
            }),
          });
          throw new ConnectError("no such run", Code.NotFound);
        },
      }),
    });

    // Act, Assert.
    await expect(
      drain(await reader.openBashRun(WORK, NO_WAIT)),
    ).rejects.toMatchObject({
      kind: "unknown_work",
    });
  });
});

describe("transportFailure on a thrown non-Error", () => {
  it("renders the thrown value as the detail", () => {
    // A rejected promise can carry anything at all; the detail must still say
    // something a reader of the log can act on.
    // Arrange, Act.
    const wrapped = transportFailure("the store said no");

    // Assert.
    expect(wrapped.message).toBe("the store said no");
  });
});

// ---------------------------------------------------------------------------
// The re-open's catch-up page, and what the tail does once it is drained
// ---------------------------------------------------------------------------

/** A page that says older lines remain, holding `lines` newest-first. */
function morePage(lines: storev1.StoreLineAt[]): storev1.AgentSessionPage {
  return create(storev1.AgentSessionPageSchema, {
    lines,
    boundary: {
      case: "more",
      value: create(storev1.ReadAgentPageMoreSchema, {
        lastItem: lines[lines.length - 1]?.at,
      }),
    },
  });
}

/**
 * A `ReadAgentPage` success holding `lines` newest-first: at the floor, or with
 * `more` pointing at its oldest line (at an empty page's nothing).
 */
function olderPage(
  lines: storev1.StoreLineAt[],
  boundary: "more" | "floor",
): storev1.ReadAgentPageResponse {
  return create(storev1.ReadAgentPageResponseSchema, {
    result: {
      case: "success",
      value: create(storev1.ReadAgentPageSuccessSchema, {
        lines,
        boundary:
          boundary === "floor"
            ? {
                case: "floor",
                value: create(storev1.ReadAgentPageFloorSchema, {}),
              }
            : {
                case: "more",
                value: create(storev1.ReadAgentPageMoreSchema, {
                  lastItem:
                    lines[lines.length - 1]?.at ??
                    create(storev1.StoreItemPointerSchema, { value: "0" }),
                }),
              },
      }),
    },
  });
}

/** The second watch token, so a re-open can be told apart from the first open. */
const WATCH_2 = create(storev1.AgentSessionTokenSchema, { value: "watch-2" });

/** The third watch token, for a tail re-opened twice. */
const WATCH_3 = create(storev1.AgentSessionTokenSchema, { value: "watch-3" });

/** A watch that refuses its token once, then behaves as `then` says. */
function refusedOnce(
  then: () => AsyncIterable<storev1.WatchAgentSessionResponse>,
): () => AsyncIterable<storev1.WatchAgentSessionResponse> {
  let refused = false;
  return () => {
    if (refused) return then();
    refused = true;
    return {
      async *[Symbol.asyncIterator]() {
        throw new ConnectError("unknown token", Code.NotFound);
      },
    };
  };
}

describe("the re-open's catch-up page", () => {
  it("serves every line of a re-open's gap wider than one store page, oldest first", async () => {
    // The re-open's page is the store's page; the rest of the gap is WALKED.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([storedLine("1", "unit-a")]), WATCH)
          : opened(
              morePage([storedLine("5", "unit-e"), storedLine("4", "unit-d")]),
              WATCH_2,
            );
      },
      readAgentPage: async () =>
        olderPage(
          [storedLine("3", "unit-c"), storedLine("2", "unit-b")],
          "floor",
        ),
      watchAgentSession: refusedOnce(() => standingWatch([])),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act.
    const served: (string | undefined)[] = [];
    for (let n = 0; n < 4; n++)
      served.push(
        unitOf(entryOf((await iterator.next()).value as AgentTailFrame)),
      );
    session.close();

    // Assert.
    expect(served).toEqual(["unit-b", "unit-c", "unit-d", "unit-e"]);
  });

  it("stops a re-open's walk at the caller's own mark", async () => {
    // The walk is by PLACE, so below the mark lies history the consumer
    // already holds — or never asked for. Nothing at or below it is served.
    // Arrange.
    let opens = 0;
    const reads: string[] = [];
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([storedLine("2", "unit-b")]), WATCH)
          : opened(
              morePage([storedLine("4", "unit-d"), storedLine("3", "unit-c")]),
              WATCH_2,
            );
      },
      readAgentPage: async (request) => {
        reads.push(
          request.position.case === "after" ? request.position.value.value : "",
        );
        return olderPage(
          [storedLine("2", "unit-b"), storedLine("1", "unit-a")],
          "more",
        );
      },
      watchAgentSession: refusedOnce(() =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("5", "unit-e") },
          }),
        ]),
      ),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act.
    const served: (string | undefined)[] = [];
    for (let n = 0; n < 3; n++)
      served.push(
        unitOf(entryOf((await iterator.next()).value as AgentTailFrame)),
      );
    session.close();

    // Assert.
    expect([served, reads]).toEqual([["unit-c", "unit-d", "unit-e"], ["3"]]);
  });

  it("refuses a re-open walk whose `more` leads to an empty page", async () => {
    // A store contradicting itself is surfaced, never walked on forever.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([storedLine("1", "unit-a")]), WATCH)
          : opened(morePage([storedLine("3", "unit-c")]), WATCH_2);
      },
      readAgentPage: async () => olderPage([], "more"),
      watchAgentSession: refusedOnce(() => standingWatch([])),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(
      session.tail[Symbol.asyncIterator]().next(),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
    session.close();
  });

  it("serves nothing from a re-open that answers with no page at all", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(undefined, WATCH_2);
      },
      // The re-opened watch STANDS and pushes nothing, so the tail's only
      // possible output would be the catch-up page the re-open failed to carry.
      watchAgentSession: refusedOnce(() => standingWatch([])),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const raced = await Promise.race([
      session.tail[Symbol.asyncIterator]()
        .next()
        .then(() => "served"),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect(raced).toBe("hung");
  });

  it("follows the re-open's own watch token once the catch-up page is drained", async () => {
    // Arrange.
    let opens = 0;
    const watched: string[] = [];
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([storedLine("2", "unit-b")]), WATCH_2);
      },
      watchAgentSession: (request) => {
        watched.push(request.watch?.value ?? "");
        if (watched.length === 1) {
          return {
            async *[Symbol.asyncIterator]() {
              throw new ConnectError("unknown token", Code.NotFound);
            },
          };
        }
        // The re-opened watch carries the next line. (It used to END at once,
        // which drove a further re-open whose page re-served "2" -- a line the
        // store never returns above a `known_through` of "2", and one the
        // reader now withholds as already served.)
        return standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("3", "unit-c") },
          }),
        ]);
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act. The catch-up entry first, then the tail continues past it.
    await iterator.next();
    await iterator.next();

    // Assert.
    expect(watched).toEqual(["watch-1", "watch-2"]);
  });
});

describe("a tail closed under a push", () => {
  it("serves nothing more once the session is closed while a push is in flight", async () => {
    // Arrange.
    let release = (): void => undefined;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () => ({
        async *[Symbol.asyncIterator]() {
          yield create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("1", "unit-a") },
          });
          await held;
          yield create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("2", "unit-b") },
          });
          await new Promise<never>(() => undefined);
        },
      }),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    const first = await iterator.next();

    // Act. The consumer walks away, and only then does the next push land.
    session.close();
    release();
    const second = await iterator.next();

    // Assert.
    expect([
      unitOf(entryOf(first.value as AgentTailFrame)),
      second.done,
    ]).toEqual(["unit-a", true]);
  });
});

describe("the deferred book's own waiting", () => {
  /** An open that refuses because the store itself is broken. */
  function brokenOpen(): storev1.OpenAgentSessionResponse {
    return create(storev1.OpenAgentSessionResponseSchema, {
      result: {
        case: "failure",
        value: create(storev1.OpenAgentSessionFailureSchema, {
          detail: "the store's disk is gone",
          kind: {
            case: "storageFailure",
            value: create(storev1.OpenAgentSessionStorageFailureSchema, {}),
          },
        }),
      },
    });
  }

  it("never asks the store again once the session was closed before its tail was read", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return noSuchBook();
      },
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);

    // Act.
    session.close();
    const next = await session.tail[Symbol.asyncIterator]().next();

    // Assert. A minted book is answered without the store, and a closed one
    // never asks it.
    expect([next.done, opens]).toEqual([true, 0]);
  });

  it("surfaces a refusal that is not about the book being absent, rather than waiting on it", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => {
        return brokenOpen();
      },
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);

    const pending = session.tail[Symbol.asyncIterator]().next();

    // Act.
    reader.noteAgentRows(["book-1"]);

    // Assert.
    await expect(pending).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("concludes the real session at once when the teardown concluded while it was opening", async () => {
    // Arrange.
    let session: AgentPageSession | undefined = undefined;
    const reader = readerOver({
      openAgentSession: async () => {
        session?.concludeThrough(
          create(conversationv1.HistoryPointerSchema, { value: "1" }),
        );
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    session = await reader.openAgentPage(BOOK, REPAINT, () => true);

    const tail = session.tail;

    // Act.
    const served: (string | undefined)[] = [];
    reader.noteAgentRows(["book-1"]);
    for await (const entry of tail) served.push(unitOf(entryOf(entry)));

    // Assert. The row it waited for is delivered, and then the stream ends.
    expect(served).toEqual(["unit-a"]);
  });

  it("ends a deferred book's tail on a head served before an upsert of an older row", async () => {
    // THE SAME BACKWARD WALK, through the wrapper. Its opening page is empty, so
    // the rows that landed while it waited go out of the REAL session's page --
    // and an upsert arriving after them names an OLDER position, which is what
    // a last-pointer mark mistakes for "the head has not been served".
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => {
        return opened(
          floorPage([storedLine("2", "unit-b"), storedLine("1", "unit-a")]),
          WATCH,
        );
      },
      watchAgentSession: () =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("1", "unit-a") },
          }),
        ]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const first = iterator.next();
    reader.noteAgentRows(["book-1"]);
    await first;
    await iterator.next();
    await iterator.next();

    // Act. The head went out first; the upsert of the older row went out last.
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "2" }),
    );

    // Assert.
    await expect(
      Promise.race([
        iterator.next().then(() => "settled"),
        // A HANG guard, not the mechanism of success. It is counted in
        // MACROTASK TICKS rather than milliseconds on purpose: a wall-clock
        // guard races the settle, so under machine load the guard can win and
        // report a hang that never happened. A tick budget cannot.
        hangGuard(),
      ]),
    ).resolves.toBe("settled");
  });

  it("passes a later conclusion through to the session it already opened", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => {
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("2", "unit-b") },
          }),
        ]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const pulled = iterator.next();
    reader.noteAgentRows(["book-1"]);
    const first = await pulled;

    // Act.
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "2" }),
    );
    const second = await iterator.next();
    const end = await iterator.next();

    // Assert. The conclusion lands on the inner tail, which ends on that entry.
    expect([
      unitOf(entryOf(first.value as AgentTailFrame)),
      unitOf(entryOf(second.value as AgentTailFrame)),
      end.done,
    ]).toEqual(["unit-a", "unit-b", true]);
  });

  it("wakes the agent it was told about even when the same batch names an empty agent", async () => {
    // An empty agent value names no book, so it is skipped -- and skipping it
    // must not cost the real agent in the same batch its wake-up.
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => {
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const pending = iterator.next();

    // Act.
    reader.noteAgentRows(["", "book-1"]);
    const first = await pending;
    session.close();

    // Assert.
    expect(unitOf(entryOf(first.value as AgentTailFrame))).toBe("unit-a");
  });
});

describe("a book whose id this shim minted", () => {
  it("opens without asking the store at all", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return noSuchBook();
      },
    });
    reader.noteAgentMinted("book-1");

    // Act.
    await reader.openAgentPage(BOOK, REPAINT, () => true);

    // Assert.
    expect(opens).toBe(0);
  });

  it("serves an empty opening page at the floor", async () => {
    // Arrange.
    const reader = readerOver({ openAgentSession: async () => noSuchBook() });
    reader.noteAgentMinted("book-1");

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    session.close();

    // Assert.
    expect([session.page.entries.length, session.page.boundary.case]).toEqual([
      0,
      "floor",
    ]);
  });

  it("stands its tail without asking the store while no row has landed", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return noSuchBook();
      },
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);

    // Act. The tail is pulled and left standing.
    const outcome = await Promise.race([
      session.tail[Symbol.asyncIterator]()
        .next()
        .then(() => "served"),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect([outcome, opens]).toEqual(["hung", 0]);
  });

  it("asks the store once the write that registers the book has landed", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const first = session.tail[Symbol.asyncIterator]().next();

    // Act.
    reader.noteAgentRows(["book-1"]);
    const served = await first;
    session.close();

    // Assert. The rows that landed while it waited come out as tail entries.
    expect([opens, unitOf(entryOf(served.value as AgentTailFrame))]).toEqual([
      1,
      "unit-a",
    ]);
  });

  it("asks the store when the producer no longer vouches for the id", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return noSuchBook();
      },
    });
    reader.noteAgentMinted("book-1");

    // Act, Assert. A withdrawn announcement is owed the store's own refusal.
    await expect(
      reader.openAgentPage(BOOK, REPAINT, () => false),
    ).rejects.toMatchObject({
      kind: "unknown_agent",
    });
    expect(opens).toBe(1);
  });

  it("asks the store for an id it was never told was minted", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    session.close();

    // Assert. Nothing declared this book absent, so the store is the authority.
    expect(opens).toBe(1);
  });

  it("records nothing for an empty agent id", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    reader.noteAgentMinted("");
    const session = await reader.openAgentPage(agent(""), REPAINT, () => true);
    session.close();

    // Assert. An empty id names no agent, so nothing was declared absent for it
    // and the store is still asked.
    expect(opens).toBe(1);
  });

  it("stops believing the book absent once an open for it succeeded", async () => {
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    const first = await reader.openAgentPage(BOOK, REPAINT, () => true);
    // The deferred session only asks once its tail is pulled; the row landing is
    // what lets that ask happen.
    const pulled = first.tail[Symbol.asyncIterator]().next();
    reader.noteAgentRows(["book-1"]);
    await pulled;
    first.close();

    // Act.
    const second = await reader.openAgentPage(BOOK, REPAINT, () => true);
    second.close();

    // Assert. The second open went straight to the store rather than deferring.
    expect([opens, second.page.entries.length]).toEqual([2, 1]);
  });
});

// ---------------------------------------------------------------------------
// The one-shot read. THREE OUTCOMES, TOLD APART BY ASKING: a page, an announced
// book with nothing in it yet, and a store that is down or failing reads. A
// watch may serve a minted book without asking because the value of that open
// is its tail; a read stands no tail, so an unasked store would be reported as
// an empty history the moment the store went away.
// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------
// page_only: WHO ASKS FOR A TOKEN.
//
// OpenAgentSession is unary and the store's service has no close, so a token
// minted for a page that is then abandoned can never be reclaimed: it lived
// for the store's whole process lifetime. The caller therefore states at the
// open whether a watch follows, and a read that stands no tail says so.
// ---------------------------------------------------------------------------
describe("a read that stands no tail asks for no watch token", () => {
  it("sends page_only on readFirstPage, so the store mints nothing", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([storedLine("p1", "u1")]), undefined);
      },
    });

    // Act.
    await reader.readFirstPage(BOOK, REPAINT);

    // Assert.
    expect(requests.map((request) => request.pageOnly)).toEqual([true]);
  });

  it("never reads the watch field of a page-only open", async () => {
    // Arrange. The store answers a page-only open with no token, as it must.
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () =>
        opened(floorPage([storedLine("p1", "u1")]), undefined),
      watchAgentSession: () => {
        watches += 1;
        return standingWatch([]);
      },
    });

    // Act.
    const page = await reader.readFirstPage(BOOK, REPAINT);

    // Assert.
    expect([page.entries.length, watches]).toEqual([1, 0]);
  });

  it("leaves page_only UNSET on the watched open, which does want a token", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([storedLine("p1", "u1")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.close();

    // Assert.
    expect(requests.map((request) => request.pageOnly)).toEqual([false]);
  });
});

describe("readFirstPage on a book whose id this shim minted", () => {
  it("ASKS the store, vouched, which the watch-side open of the same book does not", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([]), undefined);
      },
    });
    reader.noteAgentMinted("book-1");

    // Act.
    await reader.readFirstPage(BOOK, REPAINT, () => true);

    // Assert.
    expect(requests.map((request) => request.vouched)).toEqual([true]);
  });

  it("asks the store unvouched when nobody vouches, and surfaces its refusal", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return noSuchBook();
      },
    });

    // Act.
    const read = reader.readFirstPage(BOOK, REPAINT, () => false);

    // Assert.
    await expect(read).rejects.toMatchObject({ kind: "unknown_agent" });
    expect(requests.map((request) => request.vouched)).toEqual([false]);
  });

  it("serves the store's EMPTY page for a vouched book nothing has written to", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), undefined),
    });
    reader.noteAgentMinted("book-1");

    // Act.
    const page = await reader.readFirstPage(BOOK, REPAINT, () => true);

    // Assert.
    expect([page.entries.length, page.boundary.case]).toEqual([0, "floor"]);
  });

  it("refuses store_unavailable when the store CANNOT BE REACHED", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: () => {
        throw new ConnectError("the store socket is gone", Code.Unavailable);
      },
    });
    reader.noteAgentMinted("book-1");

    // Act, Assert.
    await expect(
      reader.readFirstPage(BOOK, REPAINT, () => true),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  // A BUSY DATABASE IS NOT AN UNREACHABLE ONE. This read backs the history a
  // consumer opens with and the membership a joining WatchSession is
  // re-announced, and one `SQLITE_BUSY` used to lose both outright.
  it("serves the page once a momentarily busy database lets go", async () => {
    // Arrange: the store is busy for its first answer only.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        if (opens > 1) return opened(floorPage([]), undefined);
        return create(storev1.OpenAgentSessionResponseSchema, {
          result: {
            case: "failure",
            value: create(storev1.OpenAgentSessionFailureSchema, {
              detail:
                "storage failure: begin read transaction: database is locked (5) (SQLITE_BUSY)",
              kind: {
                case: "storageFailure",
                value: create(storev1.OpenAgentSessionStorageFailureSchema, {}),
              },
            }),
          },
        });
      },
    });

    // Act.
    const page = await reader.readFirstPage(BOOK, REPAINT);

    // Assert.
    expect(opens).toBe(2);
    expect(page.entries).toEqual([]);
  });

  it("refuses store_unavailable when the READ ITSELF FAILS", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () =>
        create(storev1.OpenAgentSessionResponseSchema, {
          result: {
            case: "failure",
            value: create(storev1.OpenAgentSessionFailureSchema, {
              // The prose says the opposite of the arm on purpose: the arm is
              // what decides, never the store's wording.
              detail: "that pointer names no such agent",
              kind: {
                case: "storageFailure",
                value: create(storev1.OpenAgentSessionStorageFailureSchema, {}),
              },
            }),
          },
        }),
    });
    reader.noteAgentMinted("book-1");

    // Act, Assert.
    await expect(
      reader.readFirstPage(BOOK, REPAINT, () => true),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });
});

// ---------------------------------------------------------------------------
// readBookHead: the pointer a teardown concludes its tails through, read
// WITHOUT a page. Read off a repaint, the head cost a 50-frame scan, and under
// disk contention that scan outlasted the teardown's budget (2026-10-06).
// ---------------------------------------------------------------------------
describe("readBookHead", () => {
  it("asks for a TAIL-ONLY open, so the store reads no line", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([]), undefined, "p9");
      },
    });

    // Act.
    await reader.readBookHead(BOOK);

    // Assert.
    expect(requests.map((request) => request.opening.case)).toEqual([
      "tailOnly",
    ]);
  });

  it("asks for a PAGE-ONLY open, so the store mints no watch token", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([]), undefined, "p9");
      },
    });

    // Act.
    await reader.readBookHead(BOOK);

    // Assert.
    expect(requests.map((request) => request.pageOnly)).toEqual([true]);
  });

  it("answers the store's NEWEST pointer", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), undefined, "p9"),
    });

    // Act.
    const head = await reader.readBookHead(BOOK);

    // Assert.
    expect(head?.value).toBe("p9");
  });

  it("answers ABSENCE for a book the store holds no lines in", async () => {
    // Arrange: the store answers with `newest` unset.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), undefined),
    });

    // Act.
    const head = await reader.readBookHead(BOOK);

    // Assert.
    expect(head).toBeUndefined();
  });

  it("opens vouched for a producer that vouches, and answers ABSENCE for its empty book", async () => {
    // Arrange.
    const requests: storev1.OpenAgentSessionRequest[] = [];
    const reader = readerOver({
      openAgentSession: async (request) => {
        requests.push(request);
        return opened(floorPage([]), undefined);
      },
    });

    // Act.
    const head = await reader.readBookHead(BOOK, () => true);

    // Assert.
    expect([requests.map((request) => request.vouched), head]).toEqual([
      [true],
      undefined,
    ]);
  });

  it("surfaces unknown_agent when nobody vouches for the book", async () => {
    // Arrange.
    const reader = readerOver({ openAgentSession: async () => noSuchBook() });

    // Act, Assert.
    await expect(reader.readBookHead(BOOK, () => false)).rejects.toMatchObject({
      kind: "unknown_agent",
    });
  });

  it("refuses store_unavailable when the store CANNOT BE REACHED", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: () => {
        throw new ConnectError("the store socket is gone", Code.Unavailable);
      },
    });

    // Act, Assert.
    await expect(reader.readBookHead(BOOK, () => true)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });
});

// ---------------------------------------------------------------------------
// The store, restarted under a live shim
//
// A deploy kickstarts the store's launchd service while every shim keeps
// running. The socket goes down, comes back, and the read half is built to
// ride it out -- so the ATTEMPTS are INFO and only the schedule running out is
// an ERROR.
// ---------------------------------------------------------------------------

/** The transport error a store whose socket is down answers with. */
function unreachable(): ConnectError {
  return new ConnectError(
    "the store socket is not listening",
    Code.Unavailable,
  );
}

describe("an open that meets a restarting store", () => {
  it("records the unreachable attempt at info and opens on the next one", async () => {
    // Arrange. The first open lands while the store's socket is down; the
    // second lands after it came back, exactly as a kickstart looks.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        if (opens === 1) throw unreachable();
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });
    const before = logSinkMark();

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const records = logRecordsSince(before);
    session.close();

    // Assert.
    expect(records).toContainEqual(
      expect.objectContaining({
        level: "info",
        message:
          "the store could not be reached to open an agent's book; replaying the open on the read retry schedule",
      }),
    );
  });

  it("serves the book the second attempt opened", async () => {
    // The re-open is not merely quiet: it has to produce the session the
    // caller asked for, or the restart still severs the WatchAgent.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        if (opens === 1) throw unreachable();
        return opened(floorPage([storedLine("1", "unit-a")]), WATCH);
      },
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.close();

    // Assert.
    expect(session.page.entries.map(unitOf)).toEqual(["unit-a"]);
  });

  it("raises the store's own arm once the retry schedule is spent", async () => {
    // Arrange. A store that never comes back.
    const reader = readerOver({
      openAgentSession: async () => Promise.reject(unreachable()),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("records giving up once the store stayed unreachable for the whole schedule", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => Promise.reject(unreachable()),
    });
    const before = logSinkMark();

    // Act.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toBeInstanceOf(
      PersistenceError,
    );

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "error",
        message:
          "gave up reading an agent's book: the store stayed unreachable for the whole read retry schedule",
        context: containing({ read: "openAgentBook" }),
      }),
    );
  });

  it("records giving up on a store whose every answer was unreadable as that, not as unreachable", async () => {
    // Arrange. The store answers each open, naming no page.
    const reader = readerOver({
      openAgentSession: async () =>
        create(storev1.OpenAgentSessionResponseSchema, {
          result: {
            case: "success",
            value: create(storev1.OpenAgentSessionSuccessSchema, { watch: WATCH }),
          },
        }),
    });
    const before = logSinkMark();

    // Act.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toBeInstanceOf(
      UnreadableAnswerError,
    );

    // Assert.
    const errors = logRecordsSince(before).filter(
      (record) => record.level === "error",
    );
    expect(errors.map((record) => record.message)).toEqual([
      "gave up reading an agent's book: the store's answer stayed unreadable for the whole read retry schedule",
    ]);
  });
});

describe("a line the store retired", () => {
  /** A watch push on the `retired` arm. */
  function retiredPush(
    line: storev1.StoreLineAt,
  ): storev1.WatchAgentSessionResponse {
    return create(storev1.WatchAgentSessionResponseSchema, {
      frame: { case: "retired", value: line },
    });
  }

  /** A watch push on the `line` arm. */
  function linePush(
    line: storev1.StoreLineAt,
  ): storev1.WatchAgentSessionResponse {
    return create(storev1.WatchAgentSessionResponseSchema, {
      frame: { case: "line", value: line },
    });
  }

  it("relays a retired push on the retired arm, converted as a served line is", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([retiredPush(storedLine("4", "unit-gone"))]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const next = await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    const frame = next.value as AgentTailLine;
    expect([frame.case, frame.value.at?.value, unitOf(frame.value)]).toEqual([
      "retired",
      "4",
      "unit-gone",
    ]);
  });

  it("relays a line push on the entry arm, unchanged", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([linePush(storedLine("4", "unit-here"))]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const next = await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    const frame = next.value as AgentTailLine;
    expect([frame.case, frame.value.at?.value, unitOf(frame.value)]).toEqual([
      "entry",
      "4",
      "unit-here",
    ]);
  });

  it("refuses a retired push whose line carries no pointer", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([
          retiredPush(
            create(storev1.StoreLineAtSchema, {
              line: storedLine("4", "unit-gone").line,
            }),
          ),
        ]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(
      session.tail[Symbol.asyncIterator]().next(),
    ).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("ends a tail whose conclusion names the retired pointer", async () => {
    // THE RETIREMENT COUNTS AS SERVED: the store never serves the line again,
    // so a conclusion through it that waited for a line would stand forever.
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () =>
        opened(floorPage([storedLine("1", "unit-a")]), WATCH),
      watchAgentSession: () =>
        standingWatch([retiredPush(storedLine("2", "unit-gone"))]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "2" }),
    );

    // Act.
    await iterator.next();
    const end = await Promise.race([
      iterator.next().then((next) => next.done),
      hangGuard(),
    ]);

    // Assert.
    expect(end).toBe(true);
  });

  it("ends a deferred book's tail whose conclusion names the retired pointer", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => {
        return opened(floorPage([]), WATCH);
      },
      watchAgentSession: () =>
        standingWatch([retiredPush(storedLine("2", "unit-gone"))]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const first = iterator.next();
    reader.noteAgentRows(["book-1"]);
    await first;

    // Act.
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: "2" }),
    );
    const end = await Promise.race([
      iterator.next().then((next) => next.done),
      hangGuard(),
    ]);

    // Assert.
    expect(end).toBe(true);
  });

  it("re-opens from the retired pointer as the last one served", async () => {
    // Arrange.
    const reopened: (storev1.StoreItemPointer | undefined)[] = [];
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async (request) => {
        reopened.push(
          request.opening.case === "knownThrough"
            ? request.opening.value
            : undefined,
        );
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? {
              async *[Symbol.asyncIterator]() {
                yield retiredPush(storedLine("7", "unit-gone"));
              },
            }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act. The retirement, then the end that forces the re-open.
    await iterator.next();
    await Promise.race([iterator.next(), hangGuard()]);
    session.close();

    // Assert.
    expect(reopened[1]?.value).toBe("7");
  });

  it("serves again a row the re-open carries back at a retired pointer, even unchanged", async () => {
    // A later write of a real record takes the row back at the same position.
    // The consumer removed it on the retirement, so the already-served check
    // must never withhold it, whatever its content.
    // Arrange.
    let opens = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([]), WATCH)
          : opened(floorPage([storedLine("5", "unit-back")]), WATCH_2);
      },
      watchAgentSession: (request) =>
        request.watch?.value === "watch-1"
          ? {
              async *[Symbol.asyncIterator]() {
                yield retiredPush(storedLine("5", "unit-back"));
              },
            }
          : standingWatch([]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const iterator = session.tail[Symbol.asyncIterator]();
    await iterator.next();

    // Act.
    const next = await Promise.race([iterator.next(), hangGuard()]);
    session.close();

    // Assert.
    expect(
      typeof next === "string"
        ? next
        : unitOf(entryOf(next.value as AgentTailFrame)),
    ).toBe("unit-back");
  });

  it("records each relayed retirement verbosely, with its agent and pointer", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH),
      watchAgentSession: () =>
        standingWatch([retiredPush(storedLine("4", "unit-gone"))]),
    });
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "debug",
        verbosity: "verbose",
        message:
          "the store retired a line of an agent's book; relaying the retirement to the consumer",
        context: containing({ agent: "book-1", pointer: "4" }),
      }),
    );
  });
});

describe("the conversation place", () => {
  /** A persistence over a fresh fake store whose clock the test moves. */
  async function clocked(name: string) {
    const started = await startFakeStore(socketPathForTest(name));
    store = started;
    const clock = { now: 1_000 };
    const plane = createPersistence({
      restateStart: () => undefined,
      client: createStoreClient(started.socketPath),
      producer: PRODUCER,
      nowMs: () => clock.now,
      sleep: async () => undefined,
    });
    return { started, plane, clock };
  }

  /** One line of an older page, as a stub store serves it. */
  async function servedOlderLine(
    line: storev1.StoreLineAt,
  ): Promise<conversationv1.HistoryEntryAt | undefined> {
    const reader = readerOver({
      readAgentPage: async () =>
        create(storev1.ReadAgentPageResponseSchema, {
          result: {
            case: "success",
            value: create(storev1.ReadAgentPageSuccessSchema, {
              lines: [line],
              boundary: {
                case: "floor",
                value: create(storev1.ReadAgentPageFloorSchema, {}),
              },
            }),
          },
        }),
    });
    const page = await reader.readAgentPage(
      BOOK,
      create(conversationv1.HistoryPointerSchema, { value: "9" }),
    );
    return page.entries[0];
  }

  it("serves an entry at the place its writer stamped, on the recorded arm", async () => {
    // Arrange.
    const { plane } = await clocked("place-recorded");
    plane.write([readEntry(BOOK, "unit-1", "/tmp/1")]);
    await plane.flush();

    // Act.
    const session = await plane.openAgentPage(BOOK, REPAINT);
    session.close();

    // Assert.
    const place = session.page.entries[0]?.place;
    expect([place?.case, place?.value?.atMs, place?.value?.ordinal]).toEqual([
      "recordedPlace",
      1_000n,
      0,
    ]);
  });

  it("serves a line the store placed by receipt on the received arm", async () => {
    // Arrange.
    const line = storedLine("9", "unit-1");
    line.place = {
      case: "receivedPlace",
      value: create(conversationv1.ConversationPlaceSchema, {
        atMs: 4_000n,
        ordinal: 0,
      }),
    };

    // Act.
    const entry = await servedOlderLine(line);

    // Assert.
    expect([entry?.place.case, entry?.place.value?.atMs]).toEqual([
      "receivedPlace",
      4_000n,
    ]);
  });

  it("serves a line the store placed nowhere unplaced", async () => {
    // Arrange.
    const line = storedLine("9", "unit-1");

    // Act.
    const entry = await servedOlderLine(line);

    // Assert.
    expect(entry?.place.case).toBeUndefined();
  });

  it("serves a book in descending place, not in the order it was written", async () => {
    // Arrange: the later-placed row is written first.
    const { started, clock } = await clocked("place-order");
    const client = createStoreClient(started.socketPath);
    const late = createPersistence({
      restateStart: () => undefined,
      client,
      producer: PRODUCER,
      nowMs: () => 5_000,
      sleep: async () => undefined,
    });
    late.write([readEntry(BOOK, "unit-late", "/tmp/late")]);
    await late.flush();
    clock.now = 2_000;
    const early = createPersistence({
      restateStart: () => undefined,
      client,
      producer: PRODUCER,
      nowMs: () => clock.now,
      sleep: async () => undefined,
    });
    early.write([readEntry(BOOK, "unit-early", "/tmp/early")]);
    await early.flush();

    // Act.
    const session = await early.openAgentPage(BOOK, REPAINT);
    session.close();

    // Assert.
    expect(session.page.entries.map(unitOf)).toEqual([
      "unit-late",
      "unit-early",
    ]);
  });
});

// ---------------------------------------------------------------------------
// Tail-only openings, and the store's own page size
// ---------------------------------------------------------------------------

describe("a tail-only opening", () => {
  /** Every OpenAgentSession request a stub saw, in order. */
  function recordingOpens(answers: storev1.OpenAgentSessionResponse[]): {
    opens: storev1.OpenAgentSessionRequest[];
    openAgentSession: StoreClient["openAgentSession"];
  } {
    const opens: storev1.OpenAgentSessionRequest[] = [];
    return {
      opens,
      openAgentSession: async (request) => {
        opens.push(request);
        const answer = answers[Math.min(opens.length, answers.length) - 1];
        if (answer === undefined)
          throw new Error("recordingOpens was given no answers");
        return answer;
      },
    };
  }

  it("relays tail_only to the store's own open", async () => {
    // Arrange.
    const recorded = recordingOpens([opened(floorPage([]), WATCH)]);
    const reader = readerOver({ openAgentSession: recorded.openAgentSession });

    // Act.
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);
    session.close();

    // Assert.
    expect(recorded.opens[0]?.opening.case).toBe("tailOnly");
  });

  it("reads no page beyond the open itself", async () => {
    // The store names the book's newest item on the open, so nothing a reader
    // did not ask for is read to anchor the session.
    // Arrange.
    const recorded = recordingOpens([opened(floorPage([]), WATCH, "7")]);
    const reader = readerOver({ openAgentSession: recorded.openAgentSession });

    // Act.
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);
    session.close();

    // Assert.
    expect(recorded.opens).toHaveLength(1);
  });

  it("reports it found something when the store names a newest item behind its empty page", async () => {
    // Arrange.
    const recorded = recordingOpens([opened(floorPage([]), WATCH, "7")]);
    const reader = readerOver({ openAgentSession: recorded.openAgentSession });

    // Act.
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);
    session.close();

    // Assert.
    expect([session.page.entries.length, session.foundNothing]).toEqual([
      0,
      false,
    ]);
  });

  it("reports it found nothing when the store names no newest item", async () => {
    // Arrange.
    const recorded = recordingOpens([opened(floorPage([]), WATCH)]);
    const reader = readerOver({ openAgentSession: recorded.openAgentSession });

    // Act.
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);
    session.close();

    // Assert.
    expect(session.foundNothing).toBe(true);
  });

  it("reports it found something for a catch-up that served nothing over a book with lines", async () => {
    // The page is empty because nothing was written since the mark; the book
    // is not.
    // Arrange.
    const recorded = recordingOpens([opened(floorPage([]), WATCH, "7")]);
    const reader = readerOver({ openAgentSession: recorded.openAgentSession });

    // Act.
    const session = await reader.openAgentPage(
      BOOK,
      knownThrough(create(conversationv1.HistoryPointerSchema, { value: "7" })),
    );
    session.close();

    // Assert.
    expect(session.foundNothing).toBe(false);
  });

  it("re-opens a refused watch from the newest item as of the open, never as a repaint", async () => {
    // A repaint would replay history the consumer said it did not want.
    // Arrange.
    const recorded = recordingOpens([
      opened(floorPage([]), WATCH, "7"),
      opened(floorPage([]), WATCH_2, "8"),
    ]);
    const reader = readerOver({
      openAgentSession: recorded.openAgentSession,
      watchAgentSession: refusedOnce(() =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("8", "unit-h") },
          }),
        ]),
      ),
    });
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);

    // Act.
    await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    const reopen = recorded.opens[1]?.opening;
    expect([
      reopen?.case,
      reopen?.case === "knownThrough" ? reopen.value.value : undefined,
    ]).toEqual(["knownThrough", "7"]);
  });

  it("re-opens a refused watch on an empty book as a repaint, since all of it is news", async () => {
    // Arrange.
    const recorded = recordingOpens([
      opened(floorPage([]), WATCH),
      opened(floorPage([]), WATCH_2),
    ]);
    const reader = readerOver({
      openAgentSession: recorded.openAgentSession,
      watchAgentSession: refusedOnce(() =>
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: storedLine("1", "unit-a") },
          }),
        ]),
      ),
    });
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);

    // Act.
    await session.tail[Symbol.asyncIterator]().next();
    session.close();

    // Assert.
    expect(recorded.opens[1]?.opening.case).toBeUndefined();
  });

  it("carries only what is written after the open", async () => {
    // Arrange.
    const { plane } = await seeded("tail-only-later", 2);
    const session = await plane.openAgentPage(BOOK, TAIL_ONLY);
    const pending = session.tail[Symbol.asyncIterator]().next();

    // Act.
    plane.write([readEntry(BOOK, "unit-later", "/tmp/later")]);
    await plane.flush();
    const first = await pending;
    session.close();

    // Assert.
    expect(unitOf(entryOf(first.value as AgentTailFrame))).toBe("unit-later");
  });

  it("ends at once when a teardown concludes through the head as of the open", async () => {
    // Nothing was written since the open, so the tail owes nothing: standing
    // on the head would spend the whole conclusion budget for a line the tail
    // can never carry.
    // Arrange.
    const { started, plane } = await seeded("tail-only-conclude-head", 2);
    const session = await plane.openAgentPage(BOOK, TAIL_ONLY);
    const iterator = session.tail[Symbol.asyncIterator]();
    const rows = started.book("book-1");
    const head = rows[rows.length - 1]?.at;

    // Act.
    session.concludeThrough(
      create(conversationv1.HistoryPointerSchema, { value: head?.value ?? "" }),
    );

    // Assert.
    await expect(
      Promise.race([
        iterator
          .next()
          .then((next) => (next.done === true ? "ended" : "served")),
        hangGuard(),
      ]),
    ).resolves.toBe("ended");
  });

  it("serves every row that landed while its book was deferred, across store pages", async () => {
    // The book did not exist at the open, so all of it is news — and a backlog
    // wider than one store page is walked rather than cut at the first page.
    // Arrange.
    const started = await startFakeStore(
      socketPathForTest("tail-only-deferred"),
      { pageSize: 2 },
    );
    store = started;
    const plane = createPersistence({
      restateStart: () => undefined,
      client: createStoreClient(started.socketPath),
      producer: PRODUCER,
      nowMs: () => 1_000,
      sleep: async () => undefined,
    });
    const session = await plane.openAgentPage(BOOK, TAIL_ONLY, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    const pending = iterator.next();

    // Act.
    plane.write([
      readEntry(BOOK, "unit-0", "/tmp/0"),
      readEntry(BOOK, "unit-1", "/tmp/1"),
      readEntry(BOOK, "unit-2", "/tmp/2"),
    ]);
    await plane.flush();
    const served = [unitOf(entryOf((await pending).value as AgentTailFrame))];
    for (let n = 0; n < 2; n++)
      served.push(
        unitOf(entryOf((await iterator.next()).value as AgentTailFrame)),
      );
    session.close();

    // Assert.
    expect(served).toEqual(["unit-0", "unit-1", "unit-2"]);
  });

  it("relays tail_only on a one-shot read, which the store answers with no lines", async () => {
    // Arrange.
    const { started, plane } = await seeded("tail-only-first-page", 2);

    // Act.
    const page = await plane.readFirstPage(BOOK, TAIL_ONLY);

    // Assert.
    const asked = started
      .reads()
      .filter((read) => read.rpc === "OpenAgentSession");
    const request = asked[asked.length - 1]?.request as
      storev1.OpenAgentSessionRequest | undefined;
    expect([
      page.entries.length,
      request?.opening.case,
      request?.pageOnly,
    ]).toEqual([0, "tailOnly", true]);
  });
});

describe("the store's own page size", () => {
  it("serves a repaint of exactly the store's page, whatever the book holds", async () => {
    // Arrange: one line more than the fake's default page — the real store's.
    const { plane } = await seeded("store-page-size", FAKE_STORE_PAGE_SIZE + 1);

    // Act.
    const page = await plane.readFirstPage(BOOK, REPAINT);

    // Assert.
    expect([page.entries.length, page.boundary.case]).toEqual([
      FAKE_STORE_PAGE_SIZE,
      "more",
    ]);
  });
});

// ---------------------------------------------------------------------------
// Turn heads: every history page built from a store page carries the prompts
// of the turns it touches that sit below it, converted as its lines are.
// ---------------------------------------------------------------------------

/** One stored prompt line of `turn`, at a pointer, stamped with its turn and placed. */
function storedPrompt(pointerValue: string, turn: string): storev1.StoreLineAt {
  const id = create(conversationv1.TurnIdSchema, { value: turn });
  return create(storev1.StoreLineAtSchema, {
    at: create(storev1.StoreItemPointerSchema, { value: pointerValue }),
    line: create(storev1.StorePageLineSchema, {
      book: { case: "pageAgentId", value: BOOK },
      agentItem: create(storev1.StoreAgentItemSchema, {
        item: {
          case: "agentPrompt",
          value: create(conversationv1.AgentPromptSchema, { id, agent: BOOK }),
        },
      }),
    }),
    turn: id,
    place: {
      case: "recordedPlace",
      value: create(conversationv1.ConversationPlaceSchema, {
        atMs: 100n,
        ordinal: 2,
      }),
    },
  });
}

/** `line` as a turn head whose `between` arm is `between`. */
function storedHead(
  line: storev1.StoreLineAt,
  between: "adjacent" | "stepsBetween" = "adjacent",
): storev1.StoreTurnHead {
  return create(storev1.StoreTurnHeadSchema, {
    line,
    between:
      between === "adjacent"
        ? {
            case: "adjacent",
            value: create(storev1.StoreTurnHeadAdjacentSchema, {}),
          }
        : {
            case: "stepsBetween",
            value: create(storev1.StoreTurnHeadStepsBetweenSchema, {}),
          },
  });
}

/** A ReadAgentPage answer at its floor, holding `lines` and the turn heads below it. */
function readSuccess(
  lines: storev1.StoreLineAt[],
  heads: storev1.StoreTurnHead[],
): storev1.ReadAgentPageResponse {
  return create(storev1.ReadAgentPageResponseSchema, {
    result: {
      case: "success",
      value: create(storev1.ReadAgentPageSuccessSchema, {
        lines,
        heads,
        boundary: {
          case: "floor",
          value: create(storev1.ReadAgentPageFloorSchema, {}),
        },
      }),
    },
  });
}

/** A page at its floor, holding `lines` and the turn heads below it. */
function floorPageWithHeads(
  lines: storev1.StoreLineAt[],
  heads: storev1.StoreTurnHead[],
): storev1.AgentSessionPage {
  return create(storev1.AgentSessionPageSchema, {
    lines,
    heads,
    boundary: {
      case: "floor",
      value: create(storev1.ReadAgentPageFloorSchema, {}),
    },
  });
}

describe("turn heads", () => {
  it("converts a head exactly as a line is converted: pointer, prompt entry, turn and place", async () => {
    // Arrange.
    const head = storedPrompt("1", "turn-a");
    const reader = readerOver({
      openAgentSession: async () =>
        opened(
          floorPageWithHeads([storedLine("3", "unit-0")], [storedHead(head)]),
          undefined,
        ),
    });

    // Act.
    const page = await reader.readFirstPage(BOOK, REPAINT);

    // Assert.
    const served = page.heads[0]?.entry;
    expect([
      page.heads.length,
      served?.at?.value,
      served?.entry?.entry.case,
      served?.turn?.value,
      served?.place.case,
      served?.place.value?.atMs,
    ]).toEqual([1, "1", "userPrompt", "turn-a", "recordedPlace", 100n]);
  });

  it("carries the heads on a watched open's opening page", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () =>
        opened(
          floorPageWithHeads(
            [storedLine("3", "unit-0")],
            [storedHead(storedPrompt("1", "turn-a"))],
          ),
          WATCH,
        ),
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.close();

    // Assert.
    expect(session.page.heads.map((head) => head.entry?.at?.value)).toEqual([
      "1",
    ]);
  });

  it("carries the heads of an older page, in the order the store served them", async () => {
    // Arrange.
    const reader = readerOver({
      readAgentPage: async () =>
        readSuccess(
          [storedLine("5", "unit-0")],
          [
            storedHead(storedPrompt("3", "turn-b")),
            storedHead(storedPrompt("1", "turn-a")),
          ],
        ),
    });

    // Act.
    const page = await reader.readAgentPage(
      BOOK,
      create(conversationv1.HistoryPointerSchema, { value: "9" }),
    );

    // Assert.
    expect(page.heads.map((head) => head.entry?.turn?.value)).toEqual([
      "turn-b",
      "turn-a",
    ]);
  });

  it("refuses a page whose head does not convert, exactly as it refuses such a line", async () => {
    // Arrange: a head with a pointer but no content.
    const head = storedHead(
      create(storev1.StoreLineAtSchema, {
        at: create(storev1.StoreItemPointerSchema, { value: "1" }),
      }),
    );
    const reader = readerOver({
      openAgentSession: async () =>
        opened(floorPageWithHeads([storedLine("3", "unit-0")], [head]), WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("carries an adjacent head's arm over unchanged", async () => {
    // Arrange.
    const reader = readerOver({
      readAgentPage: async () =>
        readSuccess(
          [storedLine("5", "unit-0")],
          [storedHead(storedPrompt("1", "turn-a"), "adjacent")],
        ),
    });

    // Act.
    const page = await reader.readAgentPage(
      BOOK,
      create(conversationv1.HistoryPointerSchema, { value: "9" }),
    );

    // Assert.
    expect(page.heads.map((head) => head.between.case)).toEqual(["adjacent"]);
  });

  it("carries a steps-between head's arm over unchanged", async () => {
    // Arrange.
    const reader = readerOver({
      readAgentPage: async () =>
        readSuccess(
          [storedLine("5", "unit-0")],
          [storedHead(storedPrompt("1", "turn-a"), "stepsBetween")],
        ),
    });

    // Act.
    const page = await reader.readAgentPage(
      BOOK,
      create(conversationv1.HistoryPointerSchema, { value: "9" }),
    );

    // Assert.
    expect(page.heads.map((head) => head.between.case)).toEqual([
      "stepsBetween",
    ]);
  });

  it("refuses a page whose head carries no between arm", async () => {
    // Arrange.
    const head = create(storev1.StoreTurnHeadSchema, {
      line: storedPrompt("1", "turn-a"),
    });
    const reader = readerOver({
      openAgentSession: async () =>
        opened(floorPageWithHeads([storedLine("3", "unit-0")], [head]), WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });

  it("refuses a page whose head carries no prompt line", async () => {
    // Arrange.
    const head = create(storev1.StoreTurnHeadSchema, {
      between: {
        case: "adjacent",
        value: create(storev1.StoreTurnHeadAdjacentSchema, {}),
      },
    });
    const reader = readerOver({
      openAgentSession: async () =>
        opened(floorPageWithHeads([storedLine("3", "unit-0")], [head]), WATCH),
    });

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
  });
});

// THE SHARED GOLDEN CASES: the store's read-only face renders pages in Go
// (shim-store/internal/history) and this tail renders lines here, so both
// suites render every stored line in zettel/tests/testdata/history-golden and
// must agree with the entry it names.
describe("toHistoryEntryAt renders the shared golden cases", () => {
  const dir = fileURLToPath(
    new URL("../../../../../tests/testdata/history-golden/", import.meta.url),
  );
  const files = readdirSync(dir).filter((name) => name.endsWith(".json"));
  it("finds the golden cases", () => {
    expect(files.length).toBeGreaterThan(0);
  });
  for (const name of files) {
    it(name, () => {
      // Arrange
      const golden = JSON.parse(readFileSync(dir + name, "utf8")) as {
        line: JsonValue;
        entry: JsonValue;
      };
      const line = fromJson(storev1.StoreLineAtSchema, golden.line);
      const want = fromJson(conversationv1.HistoryEntryAtSchema, golden.entry);

      // Act
      const got = toHistoryEntryAt(line);

      // Assert
      expect(equals(conversationv1.HistoryEntryAtSchema, got, want)).toBe(true);
    });
  }
});

describe("what a session states it opened on", () => {
  /** A pointer by its opaque value. */
  function pointer(value: string): conversationv1.HistoryPointer {
    return create(conversationv1.HistoryPointerSchema, { value });
  }

  it("states a catch-up open's mark beside the book's newest line", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH, "n"),
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(
      BOOK,
      knownThrough(pointer("q")),
      () => true,
    );
    session.close();

    // Assert.
    expect(session.openedOn()).toEqual({
      opening: "knownThrough",
      mark: "q",
      newest: "n",
      deferred: false,
    });
  });

  it("states a tail-only open with no mark", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH, "n"),
      watchAgentSession: () => standingWatch([]),
    });

    // Act.
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY, () => true);
    session.close();

    // Assert.
    expect(session.openedOn()).toEqual({
      opening: "tailOnly",
      mark: undefined,
      newest: "n",
      deferred: false,
    });
  });

  it("logs the opening's mark and the book's newest line when it pins the tail", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH, "n"),
      watchAgentSession: () => standingWatch([]),
    });
    const mark = logSinkMark();

    // Act.
    const session = await reader.openAgentPage(
      BOOK,
      knownThrough(pointer("q")),
      () => true,
    );
    session.close();

    // Assert.
    expect(
      logRecordsSince(mark).find(
        (record) => record.message === "opened an agent's book and pinned its tail",
      )?.context,
    ).toEqual(
      containing({ opening: "knownThrough", known_through: "q", newest: "n" }),
    );
  });

  it("states a minted book still waiting to be written as deferred, on the caller's mark", async () => {
    // Arrange.
    const reader = readerOver({ openAgentSession: async () => noSuchBook() });
    reader.noteAgentMinted("book-1");

    // Act.
    const session = await reader.openAgentPage(
      BOOK,
      knownThrough(pointer("q")),
      () => true,
    );
    session.close();

    // Assert.
    expect(session.openedOn()).toEqual({
      opening: "knownThrough",
      mark: "q",
      newest: undefined,
      deferred: true,
    });
  });

  it("states a minted book's real session once its first write opened it", async () => {
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () =>
        opened(floorPage([storedLine("1", "unit-a")]), WATCH, "1"),
      watchAgentSession: () => standingWatch([]),
    });
    reader.noteAgentMinted("book-1");
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act. The landed write opens the real session, which serves its row.
    reader.noteAgentRows(["book-1"]);
    await iterator.next();
    session.close();

    // Assert. A deferred tail-only open reads the real book as a repaint.
    expect(session.openedOn()).toEqual({
      opening: "repaint",
      mark: undefined,
      newest: "1",
      deferred: false,
    });
  });
});

describe("a conclusion through a head the opening mark already covers", () => {
  /** A pointer by its opaque value. */
  function pointer(value: string): conversationv1.HistoryPointer {
    return create(conversationv1.HistoryPointerSchema, { value });
  }

  it("ends a catch-up tail concluded through a newest line written before its mark", async () => {
    // THE HEAD IS THE NEWEST LINE BY PLACE; THE MARK IS BY WRITE. A line
    // written after the head but placed before it ("q" here) is a mark the
    // daemon can hold, and a catch-up open from it serves an empty page on a
    // book whose newest line ("n") the consumer already holds. The teardown
    // concluded through "n", which the tail had never served, and KillSession
    // spent its whole conclusion budget on it at every rollout (2026-11-14).
    // Arrange.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH, "n"),
      watchAgentSession: () => standingWatch([]),
    });
    const session = await reader.openAgentPage(
      BOOK,
      knownThrough(pointer("q")),
      () => true,
    );
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act.
    session.concludeThrough(pointer("n"));

    // Assert.
    await expect(
      Promise.race([
        iterator.next().then(() => "settled"),
        // A HANG guard in macrotask ticks, not the mechanism of success.
        hangGuard(),
      ]),
    ).resolves.toBe("settled");
  });

  it("still stands a catch-up tail concluded through a line written after its open", async () => {
    // Arrange. "r" is not the book's newest as of the open, so it is owed.
    const reader = readerOver({
      openAgentSession: async () => opened(floorPage([]), WATCH, "n"),
      watchAgentSession: () => standingWatch([]),
    });
    const session = await reader.openAgentPage(
      BOOK,
      knownThrough(pointer("q")),
      () => true,
    );
    const iterator = session.tail[Symbol.asyncIterator]();

    // Act.
    session.concludeThrough(pointer("r"));
    const outcome = await Promise.race([
      iterator.next().then(() => "settled"),
      hangGuard(),
    ]);
    session.close();

    // Assert.
    expect(outcome).toBe("hung");
  });

  it("ends a re-opened tail concluded through the re-open's newest line, written before its mark", async () => {
    // Arrange. The store ends the first watch unasked; the re-open from the
    // served mark "q" carries nothing new, on a book whose newest is "n".
    let opens = 0;
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([storedLine("q", "unit-q")]), WATCH, "q")
          : opened(floorPage([]), WATCH_2, "n");
      },
      watchAgentSession: () => {
        watches += 1;
        return watches === 1
          ? {
              async *[Symbol.asyncIterator]() {
                // Ended by the store, unasked, with nothing delivered.
              },
            }
          : standingWatch([]);
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const iterator = session.tail[Symbol.asyncIterator]();
    // The teardown concludes through the book's head as the re-open will name
    // it, before the tail has served anything.
    session.concludeThrough(pointer("n"));

    // Act.
    const outcome = await Promise.race([
      iterator.next().then(() => "settled"),
      // A HANG guard in macrotask ticks, not the mechanism of success.
      hangGuard(),
    ]);

    // Assert. The tail ended on the re-open itself, never watching again.
    expect([outcome, opens, watches]).toEqual(["settled", 2, 1]);
  });

  it("serves every fresh line of a re-open before a conclusion through its newest ends it", async () => {
    // Arrange. The conclusion names the re-open's newest line BY PLACE ("b"),
    // which was written before the other fresh line ("c"); the tail must not
    // end on "b" with "c" still owed.
    let opens = 0;
    let watches = 0;
    const reader = readerOver({
      openAgentSession: async () => {
        opens += 1;
        return opens === 1
          ? opened(floorPage([storedLine("a", "unit-a")]), WATCH, "a")
          : opened(
              floorPage([storedLine("b", "unit-b"), storedLine("c", "unit-c")]),
              WATCH_2,
              "b",
            );
      },
      watchAgentSession: () => {
        watches += 1;
        return watches === 1
          ? {
              async *[Symbol.asyncIterator]() {
                // Ended by the store, unasked, with nothing delivered.
              },
            }
          : standingWatch([]);
      },
    });
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    session.concludeThrough(pointer("b"));

    // Act.
    const served: (string | undefined)[] = [];
    for await (const frame of session.tail) served.push(unitOf(entryOf(frame)));

    // Assert. Both fresh lines, oldest written first, and then the end.
    expect(served).toEqual(["unit-c", "unit-b"]);
  });
});

describe("a cut watch resumed by its write mark", () => {
  /** A store write mark, as opaque here as it is to the reader. */
  function mark(value: string): storev1.StoreWriteMark {
    return create(storev1.StoreWriteMarkSchema, { value });
  }

  /** The history pointer a teardown concludes through. */
  function pointer(value: string): conversationv1.HistoryPointer {
    return create(conversationv1.HistoryPointerSchema, { value });
  }

  /** An open that succeeded, pinned at `at`, as a store that knows marks answers. */
  function openedAt(
    at: string,
    watch: storev1.AgentSessionToken,
    lines: storev1.StoreLineAt[] = [],
    newest?: string,
  ): storev1.OpenAgentSessionResponse {
    const response = opened(floorPage(lines), watch, newest);
    if (response.result.case === "success")
      response.result.value.writtenThrough = mark(at);
    return response;
  }

  /** A refused open. */
  function refusedOpen(
    kind: storev1.OpenAgentSessionFailure["kind"],
    detail: string,
  ): storev1.OpenAgentSessionResponse {
    return create(storev1.OpenAgentSessionResponseSchema, {
      result: {
        case: "failure",
        value: create(storev1.OpenAgentSessionFailureSchema, { detail, kind }),
      },
    });
  }

  /** The refusal of a mark the database cannot resume from. */
  function staleMark(): storev1.OpenAgentSessionResponse {
    return refusedOpen(
      {
        case: "staleWriteMark",
        value: create(storev1.OpenAgentSessionStaleWriteMarkSchema, {}),
      },
      "the mark is another database's",
    );
  }

  /** One pushed frame, stating the mark it comes through when it has one. */
  function push(
    arm: "line" | "retired" | "restated",
    pointerValue: string,
    unitValue: string,
    through?: string,
  ): storev1.WatchAgentSessionResponse {
    return create(storev1.WatchAgentSessionResponseSchema, {
      frame: { case: arm, value: storedLine(pointerValue, unitValue) },
      ...(through === undefined ? {} : { writtenThrough: mark(through) }),
    });
  }

  /** A watch that pushes `frames` and ends, as a store shutting down ends one. */
  function endingWatch(
    frames: storev1.WatchAgentSessionResponse[],
  ): AsyncIterable<storev1.WatchAgentSessionResponse> {
    return {
      async *[Symbol.asyncIterator]() {
        for (const frame of frames) yield frame;
      },
    };
  }

  /**
   * A reader over a store that answers its opens and its watches from the two
   * scripts, in order, and `openings`: what each open asked for. A call past
   * the end of its script is a defect of the case, said as one.
   */
  function scripted(
    opens: (() => storev1.OpenAgentSessionResponse)[],
    watches: AsyncIterable<storev1.WatchAgentSessionResponse>[],
    options: Parameters<typeof readerOver>[1] = {},
  ): { reader: ReturnType<typeof readerOver>; openings: string[] } {
    const openings: string[] = [];
    let watched = 0;
    const reader = readerOver({
      openAgentSession: async (request) => {
        const { opening, updatedSince } = request;
        const since =
          updatedSince === undefined ? "" : ` since ${updatedSince.value}`;
        openings.push(
          opening.case === "knownThrough" || opening.case === "writtenThrough"
            ? `${opening.case} ${opening.value.value}${since}`
            : `${String(opening.case ?? "repaint")}${since}`,
        );
        const answer = opens[openings.length - 1];
        if (answer === undefined)
          throw new PersistenceError(
            "invalid_request",
            `the case scripts no open number ${String(openings.length)}`,
          );
        return answer();
      },
      watchAgentSession: () => {
        const watch = watches[watched];
        watched += 1;
        if (watch === undefined)
          throw new Error(`the case scripts no watch number ${String(watched)}`);
        return watch;
      },
    }, options);
    return { reader, openings };
  }

  /** A tail frame as "arm pointer unit", or as "arm mark" when it has no line. */
  function named(frame: AgentTailFrame): string {
    if (frame.case === "caughtUp")
      return `${frame.case} ${frame.writtenThrough.value}`;
    return `${frame.case} ${String(frame.value.at?.value)} ${String(unitOf(frame.value))}`;
  }

  /** The next `count` frames of a tail, each {@link named}. */
  async function nextFrames(
    tail: AsyncIterable<AgentTailFrame>,
    count: number,
  ): Promise<string[]> {
    const frames: string[] = [];
    for await (const frame of tail) {
      frames.push(named(frame));
      if (frames.length === count) break;
    }
    return frames;
  }

  it.each([
    { name: "the store ends it", watch: () => endingWatch([]) },
    {
      name: "the store refuses its token",
      watch: () =>
        raisingWatch([], () => new ConnectError("unknown token", Code.NotFound)),
    },
    {
      name: "the store says it overflowed",
      watch: () =>
        raisingWatch(
          [],
          () => new ConnectError("too far behind", Code.ResourceExhausted),
        ),
    },
    {
      name: "a crashed store cut it",
      watch: () =>
        raisingWatch([], () => new ConnectError("aborted", Code.Aborted)),
    },
  ])("resumes by the open's mark when $name", async (tt) => {
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m1", WATCH_2),
      ],
      [tt.watch(), standingWatch([push("line", "2", "unit-b", "m2")])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 2 unit-b"]);
    expect(openings).toEqual(["repaint", "writtenThrough m1"]);
  });

  it.each([
    {
      name: "a line updated",
      gap: [push("line", "1", "unit-a-done", "m2")],
      want: ["entry 1 unit-a-done"],
    },
    {
      name: "a line retired",
      gap: [push("retired", "1", "unit-a", "m2")],
      want: ["retired 1 unit-a"],
    },
    {
      name: "a line updated twice, which the store sends once as it stands",
      gap: [push("line", "1", "unit-a-twice", "m3")],
      want: ["entry 1 unit-a-twice"],
    },
    {
      name: "an update of a line far below the page",
      gap: [push("line", "far-below", "unit-old-done", "m2")],
      want: ["entry far-below unit-old-done"],
    },
    {
      name: "an older line updated, one retired and a new one written",
      gap: [
        push("line", "1", "unit-a-done"),
        push("retired", "2", "unit-b"),
        push("line", "3", "unit-c", "m4"),
      ],
      want: ["entry 1 unit-a-done", "retired 2 unit-b", "entry 3 unit-c"],
    },
    { name: "nothing at all", gap: [], want: [] },
  ])("serves what was written while no watch stood: $name", async (tt) => {
    // Arrange. The line at "9" is live: it says the gap has been served.
    const { reader } = scripted(
      [
        () =>
          openedAt("m1", WATCH, [
            storedLine("2", "unit-b"),
            storedLine("1", "unit-a"),
          ]),
        () => openedAt("m1", WATCH_2),
      ],
      [
        endingWatch([]),
        standingWatch([...tt.gap, push("line", "9", "unit-live", "m9")]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, tt.want.length + 1);
    session.close();

    // Assert.
    expect(frames).toEqual([...tt.want, "entry 9 unit-live"]);
  });

  it("resumes by the last mark a frame stated", async () => {
    // Arrange.
    const { reader, openings } = scripted(
      [() => openedAt("m1", WATCH), () => openedAt("m3", WATCH_2)],
      [
        endingWatch([
          push("line", "1", "unit-a", "m2"),
          push("line", "2", "unit-b", "m3"),
        ]),
        standingWatch([push("line", "3", "unit-c", "m4")]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    await nextFrames(session.tail, 3);
    session.close();

    // Assert.
    expect(openings).toEqual(["repaint", "writtenThrough m3"]);
  });

  it("resumes from before a replay cut part of the way, serving no line of it twice", async () => {
    // The replay's frames come in place order, so none but the last can say how
    // far it has come: the frame that states no mark moves none.
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH),
        () => openedAt("m1", WATCH_2),
        () => openedAt("m1", WATCH_3),
      ],
      [
        endingWatch([]),
        endingWatch([
          push("line", "1", "unit-a"),
          push("retired", "2", "unit-b"),
        ]),
        standingWatch([
          push("line", "1", "unit-a"),
          push("retired", "2", "unit-b"),
          push("line", "3", "unit-c", "m4"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 3);
    session.close();

    // Assert.
    expect(frames).toEqual([
      "entry 1 unit-a",
      "retired 2 unit-b",
      "entry 3 unit-c",
    ]);
    expect(openings).toEqual([
      "repaint",
      "writtenThrough m1",
      "writtenThrough m1",
    ]);
  });

  it("serves a second frame at a pointer whose first it withheld", async () => {
    // Only the store's first word on a line can be one the consumer holds.
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m1", WATCH_2),
      ],
      [
        endingWatch([]),
        standingWatch([
          push("line", "1", "unit-a"),
          push("line", "1", "unit-a"),
          push("line", "2", "unit-b", "m2"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 2);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 1 unit-a", "entry 2 unit-b"]);
  });

  it("serves every live line once the replay is over, one it already holds included", async () => {
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m1", WATCH_2),
      ],
      [
        endingWatch([]),
        standingWatch([
          push("line", "2", "unit-b", "m2"),
          push("line", "1", "unit-a", "m3"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 2);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 2 unit-b", "entry 1 unit-a"]);
  });

  it("serves a line taken back at a pointer it was retired at, even unchanged", async () => {
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m2", WATCH_2),
      ],
      [
        endingWatch([push("retired", "1", "unit-a", "m2")]),
        standingWatch([push("line", "1", "unit-a", "m3")]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 2);
    session.close();

    // Assert.
    expect(frames).toEqual(["retired 1 unit-a", "entry 1 unit-a"]);
  });

  it("records the lines of a replay it withheld as already served", async () => {
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m1", WATCH_2),
      ],
      [
        endingWatch([]),
        standingWatch([
          push("line", "1", "unit-a", "m2"),
          push("line", "2", "unit-b", "m3"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "info",
        message:
          "the re-opened book carried lines already served unchanged; they were not served again",
        context: containing({ replayed: 1 }),
      }),
    );
  });

  it.each([
    { name: "with nothing written meanwhile", missed: [], want: ["entry 1 text-so-far"] },
    {
      name: "after the replay",
      missed: [push("line", "2", "unit-b", "m2")],
      want: ["entry 2 unit-b", "entry 1 text-so-far"],
    },
  ])("holds no conclusion back once an open block's start is said again, $name", async (tt) => {
    // The start is no write, so it states the mark the watch stands at.
    // Arrange: the open names no newest line, so what is served must end it.
    const { reader } = scripted(
      [() => openedAt("m1", WATCH, [storedLine("1", "unit-a")]), () => openedAt("m1", WATCH_2)],
      [
        endingWatch([]),
        standingWatch([
          ...tt.missed,
          push("line", "1", "text-so-far", tt.missed.length === 0 ? "m1" : "m2"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const frames: string[] = [];

    // Act. The tail ends of itself once the conclusion's line was served.
    for await (const frame of session.tail) {
      frames.push(named(frame));
      if (frames.length === tt.want.length) session.concludeThrough(pointer("1"));
    }

    // Assert.
    expect(frames).toEqual(tt.want);
  });

  it("does not end on the concluded line while the replay still owes others", async () => {
    // The replay comes in place order, so the book's head can come before a
    // line updated after it.
    // Arrange.
    const { reader } = scripted(
      [() => openedAt("m1", WATCH), () => openedAt("m1", WATCH_2, [], "2")],
      [
        endingWatch([]),
        standingWatch([
          push("line", "2", "unit-head"),
          push("line", "3", "unit-owed", "m3"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.concludeThrough(pointer("2"));

    // Act. The tail ends of itself.
    const frames = await nextFrames(session.tail, Infinity);

    // Assert.
    expect(frames).toEqual(["entry 2 unit-head", "entry 3 unit-owed"]);
  });

  it("does not end on the concluded line when the replay that served it was cut", async () => {
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH),
        () => openedAt("m1", WATCH_2, [], "2"),
        () => openedAt("m1", WATCH_3, [], "2"),
      ],
      [
        endingWatch([]),
        endingWatch([push("line", "2", "unit-head")]),
        standingWatch([
          push("line", "2", "unit-head"),
          push("line", "3", "unit-owed", "m3"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    session.concludeThrough(pointer("2"));

    // Act. The tail ends of itself.
    const frames = await nextFrames(session.tail, Infinity);

    // Assert.
    expect(frames).toEqual(["entry 2 unit-head", "entry 3 unit-owed"]);
  });

  /** The head in the book, and a line that was updated after it. */
  const OWED = [
    push("line", "2", "unit-head"),
    push("line", "3", "unit-owed", "m3"),
  ];

  it.each([
    {
      name: "comes on the replay",
      opens: [() => openedAt("m1", WATCH), () => openedAt("m1", WATCH_2, [], "2")],
      watches: () => [endingWatch([]), standingWatch(OWED)],
      concludeAfter: 1,
      want: ["entry 2 unit-head", "entry 3 unit-owed"],
    },
    {
      name: "came on a replay that was cut",
      opens: [
        () => openedAt("m1", WATCH),
        () => openedAt("m1", WATCH_2, [], "2"),
        () => openedAt("m1", WATCH_3, [], "2"),
      ],
      watches: () => [
        endingWatch([]),
        endingWatch([push("line", "2", "unit-head")]),
        standingWatch(OWED),
      ],
      concludeAfter: 1,
      want: ["entry 2 unit-head", "entry 3 unit-owed"],
    },
    {
      name: "is on the opened book's page, and the replay ends on a line withheld",
      opens: [
        () => openedAt("m1", WATCH, [storedLine("2", "unit-head")]),
        () => openedAt("m1", WATCH_2, [], "2"),
      ],
      watches: () => [
        endingWatch([]),
        standingWatch([
          push("line", "1", "unit-owed"),
          push("line", "2", "unit-head", "m3"),
        ]),
      ],
      concludeAfter: 2,
      want: ["entry 2 unit-head", "entry 1 unit-owed"],
    },
  ])("ends a deferred book's tail only with the replay over, when the concluded line $name", async (tt) => {
    // Arrange. The book was minted here, so its open waits for its first row.
    const { reader } = scripted(tt.opens, tt.watches());
    reader.noteAgentMinted(BOOK.value);
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const frames: string[] = [];
    const drained = (async () => {
      for await (const frame of session.tail) {
        frames.push(named(frame));
        // Concluded from inside the tail, with the replay already begun.
        if (frames.length === tt.concludeAfter) session.concludeThrough(pointer("2"));
      }
    })();

    // Act. The tail ends of itself.
    reader.noteAgentRows([BOOK.value]);
    await drained;

    // Assert.
    expect(frames).toEqual(tt.want);
  });

  it("raises a deferred book's failed tail to its consumer, though it failed while a line was still in hand", async () => {
    // Arrange. The watch raises as soon as it is dialed, ahead of the page's
    // line being taken, so nobody awaits the failure yet.
    const unhandled: unknown[] = [];
    const noteUnhandled = (reason: unknown): void => {
      unhandled.push(reason);
    };
    let failed = (): void => undefined;
    const failure = new Promise<void>((resolve) => {
      failed = resolve;
    });
    const { reader } = scripted(
      [() => openedAt("m1", WATCH, [storedLine("1", "unit-a")])],
      [
        raisingWatch([], () => {
          failed();
          return new UnreadableAnswerError("the store pushed nothing readable");
        }),
      ],
    );
    reader.noteAgentMinted(BOOK.value);
    const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
    const frames = session.tail[Symbol.asyncIterator]();
    process.on("unhandledRejection", noteUnhandled);
    try {
      const first = frames.next();
      reader.noteAgentRows([BOOK.value]);
      await first;
      await failure;
      // Node names a rejection unhandled at the end of the turn it settled in,
      // which is over once the next one runs.
      await new Promise<void>((resolve) => setImmediate(resolve));

      // Act, Assert.
      await expect(frames.next()).rejects.toBeInstanceOf(UnreadableAnswerError);
      expect(unhandled).toEqual([]);
    } finally {
      process.off("unhandledRejection", noteUnhandled);
    }
  });

  it("ends on a conclusion through the book's newest line once the replay is over", async () => {
    // A retirement of the head leaves an older line the newest, which a
    // tail-only consumer was never sent and no replay carries.
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [], "2"),
        () => openedAt("m1", WATCH_2, [], "1"),
      ],
      [endingWatch([]), standingWatch([push("retired", "2", "unit-b", "m2")])],
    );
    const session = await reader.openAgentPage(BOOK, TAIL_ONLY);
    session.concludeThrough(pointer("1"));

    // Act. The tail ends of itself.
    const frames = await nextFrames(session.tail, Infinity);

    // Assert.
    expect(frames).toEqual(["retired 2 unit-b"]);
  });

  it("says which way it re-opened the book", async () => {
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m1", WATCH_2),
      ],
      [endingWatch([]), standingWatch([push("line", "2", "unit-b", "m2")])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "debug",
        message: "re-opened the book of a cut tail",
        context: containing({ by_mark: true, served_through: "1" }),
      }),
    );
  });

  /** Every answer that leaves the mark unusable, and what the tail records of it. */
  const UNUSABLE = [
    {
      name: "a store older than marks reads the opening as a repaint",
      answer: () => opened(floorPage([storedLine("1", "unit-a")]), WATCH_3),
      message:
        "the store does not know write marks, so a cut tail is re-opened from its last served pointer; an older line updated or retired meanwhile may be missed",
    },
    {
      name: "the store refuses the mark as stale",
      answer: staleMark,
      message:
        "the store cannot resume a cut tail by its write mark, so it is re-opened from its last served pointer; an older line updated or retired meanwhile may be missed",
    },
  ];

  it.each(UNUSABLE)("goes on from the last served pointer when $name", async (tt) => {
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        tt.answer,
        () => openedAt("n5", WATCH_2, [storedLine("2", "unit-b")]),
      ],
      [endingWatch([]), standingWatch([])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 2 unit-b"]);
    expect(openings).toEqual(["repaint", "writtenThrough m1", "knownThrough 1"]);
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "info",
        message: tt.message,
        context: containing({ served_through: "1" }),
      }),
    );
  });

  it.each(UNUSABLE)("repaints a book it holds no line of when $name", async (tt) => {
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH),
        tt.answer,
        () => openedAt("n5", WATCH_2, [storedLine("1", "unit-a")]),
      ],
      [endingWatch([]), standingWatch([])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 1 unit-a"]);
    expect(openings).toEqual(["repaint", "writtenThrough m1", "repaint"]);
  });

  it("resumes the next cut by the mark the pointer's open stated", async () => {
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        staleMark,
        () => openedAt("n5", WATCH_2),
        () => openedAt("n5", WATCH_3),
      ],
      [
        endingWatch([]),
        endingWatch([]),
        standingWatch([push("line", "2", "unit-b", "n6")]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(openings).toEqual([
      "repaint",
      "writtenThrough m1",
      "knownThrough 1",
      "writtenThrough n5",
    ]);
  });

  it("tries the mark again, not the pointer, on a store still coming back", async () => {
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => {
          throw new Error("connect ENOENT store.sock");
        },
        () =>
          refusedOpen(
            {
              case: "storageFailure",
              value: create(storev1.OpenAgentSessionStorageFailureSchema, {}),
            },
            "sqlite: database is locked",
          ),
        () => openedAt("m1", WATCH_2),
      ],
      [endingWatch([]), standingWatch([push("line", "2", "unit-b", "m2")])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 2 unit-b"]);
    expect(openings).toEqual([
      "repaint",
      "writtenThrough m1",
      "writtenThrough m1",
      "writtenThrough m1",
    ]);
  });

  it("re-opens from the last served pointer, unasked for a mark, when the store states none", async () => {
    // A store older than marks, met from the start.
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => opened(floorPage([storedLine("1", "unit-a")]), WATCH),
        () => opened(floorPage([storedLine("2", "unit-b")]), WATCH_2),
      ],
      [endingWatch([]), standingWatch([])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(openings).toEqual(["repaint", "knownThrough 1"]);
  });

  it("records a re-open that has no mark to resume by, and what it may miss", async () => {
    // Arrange.
    const { reader } = scripted(
      [
        () => opened(floorPage([storedLine("1", "unit-a")]), WATCH),
        () => opened(floorPage([storedLine("2", "unit-b")]), WATCH_2),
      ],
      [endingWatch([]), standingWatch([])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(logRecordsSince(before)).toContainEqual(
      expect.objectContaining({
        level: "info",
        message:
          "no write mark is held for a cut tail, so it is re-opened from its last served pointer; an older line updated or retired meanwhile may be missed",
        context: containing({ served_through: "1" }),
      }),
    );
  });

  it("records a cut with no mark to resume by once, however many attempts its re-open takes", async () => {
    // Arrange. The store is down for the first two attempts of the re-open.
    const down = (): never => {
      throw new ConnectError("connect ENOENT store.sock", Code.Unavailable);
    };
    const { reader, openings } = scripted(
      [
        () => opened(floorPage([storedLine("1", "unit-a")]), WATCH),
        down,
        down,
        () => opened(floorPage([storedLine("2", "unit-b")]), WATCH_2),
      ],
      [endingWatch([]), standingWatch([])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);
    const before = logSinkMark();

    // Act.
    await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(openings).toHaveLength(4);
    expect(
      logRecordsSince(before).filter((record) =>
        record.message.startsWith("no write mark is held for a cut tail"),
      ),
    ).toHaveLength(1);
  });

  it("raises the refused pointer when the database was replaced under the tail", async () => {
    // A replaced database holds neither the mark's write nor the pointer's line.
    // Arrange.
    const { reader, openings } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        staleMark,
        () =>
          refusedOpen(
            {
              case: "stalePointer",
              value: create(storev1.OpenAgentSessionStalePointerSchema, {}),
            },
            "the pointer names no line",
          ),
      ],
      [endingWatch([])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(nextFrames(session.tail, 1)).rejects.toMatchObject({
      kind: "stale_pointer",
    });
    expect(openings).toEqual(["repaint", "writtenThrough m1", "knownThrough 1"]);
  });

  it("withholds a line whose free-form arguments only came in another key order", async () => {
    // The store writes a map's entries in no fixed order.
    /** An MCP call's line, its arguments' keys in the order given. */
    const callLine = (args: JsonObject): storev1.StoreLineAt => {
      const line = storedLine("1", "unit-call");
      const item = line.line?.agentItem?.item;
      if (item?.case !== "agentFrame" || item.value.result.case !== "update")
        throw new Error("the stored line fixture is no longer a frame's update");
      const { update } = item.value.result.value;
      if (update.case !== "activity")
        throw new Error("the stored line fixture is no longer an activity");
      update.value.item = {
        case: "mcpToolCall",
        value: create(conversationv1.AgentMcpToolCallSchema, {
          result: {
            case: "start",
            value: create(conversationv1.AgentMcpToolCallStartSchema, {
              arguments: args,
            }),
          },
        }),
      };
      return line;
    };
    // Arrange.
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [callLine({ a: 1, b: { c: 2, d: 3 } })]),
        () => openedAt("m1", WATCH_2),
      ],
      [
        endingWatch([]),
        standingWatch([
          create(storev1.WatchAgentSessionResponseSchema, {
            frame: { case: "line", value: callLine({ b: { d: 3, c: 2 }, a: 1 }) },
          }),
          push("line", "2", "unit-b", "m2"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 2 unit-b"]);
  });

  /** The read schedule's whole length, past which a watch outlived a restart. */
  const SCHEDULE_MS = retryScheduleMs();

  /** A clock that moves by `stoodMs` between a watch's dial and its end. */
  function clockOf(stoodMs: number): () => number {
    let reads = 0;
    return () => {
      reads += 1;
      return Math.floor(reads / 2) * stoodMs;
    };
  }

  it("never gives up on a quiet book whose every watch outlived a restart", async () => {
    // Five restarts of the store, days apart, under a session that says nothing.
    // Arrange.
    const quiet = 5;
    const { reader } = scripted(
      Array.from({ length: quiet + 1 }, () => () => openedAt("m1", WATCH)),
      [
        ...Array.from({ length: quiet }, () => endingWatch([])),
        standingWatch([push("line", "1", "unit-a", "m2")]),
      ],
      { monotonicMs: clockOf(SCHEDULE_MS + 1) },
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 1 unit-a"]);
  });

  it.each([
    {
      name: "ends watches that stood no longer than a restart takes",
      watch: () => endingWatch([]),
      opens: 4,
    },
    {
      name: "refuses every token it mints",
      watch: () =>
        raisingWatch([], () => new ConnectError("unknown token", Code.NotFound)),
      // The first refusal is the rest of the end that cut the tail.
      opens: 5,
    },
    {
      name: "restates the mark the tail already stands on",
      watch: () => endingWatch([push("line", "1", "unit-a", "m1")]),
      opens: 4,
    },
  ])("gives up on a store that $name", async (tt) => {
    // Arrange.
    const { reader, openings } = scripted(
      Array.from(
        { length: tt.opens },
        (_, open) => () =>
          openedAt("m1", WATCH, open === 0 ? [storedLine("1", "unit-a")] : []),
      ),
      // The first watch only cuts the tail, so every later one is a resumed one.
      [
        endingWatch([]),
        ...Array.from({ length: tt.opens - 1 }, () => tt.watch()),
      ],
      { monotonicMs: clockOf(SCHEDULE_MS) },
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(nextFrames(session.tail, 1)).rejects.toMatchObject({
      kind: "store_unavailable",
    });
    expect(openings).toHaveLength(tt.opens);
  });

  it("counts a mark that moved on as progress, though its line was withheld", async () => {
    // Arrange.
    const rewrites = ["m2", "m3", "m4", "m5"];
    const { reader } = scripted(
      ["m1", "m1", ...rewrites].map(
        (at, open) => () =>
          openedAt(at, WATCH, open === 0 ? [storedLine("1", "unit-a")] : []),
      ),
      [
        endingWatch([]),
        ...rewrites.map((at) => endingWatch([push("line", "1", "unit-a", at)])),
        standingWatch([push("line", "2", "unit-b", "m6")]),
      ],
      { monotonicMs: clockOf(0) },
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 2 unit-b"]);
  });

  it("raises a frame it cannot read as no outage", async () => {
    // Arrange.
    const { reader } = scripted(
      [() => openedAt("m1", WATCH)],
      [standingWatch([create(storev1.WatchAgentSessionResponseSchema, {})])],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act, Assert.
    await expect(nextFrames(session.tail, 1)).rejects.toBeInstanceOf(
      UnreadableAnswerError,
    );
  });

  it.each([
    {
      name: "its turn",
      change: (line: storev1.StoreLineAt) => {
        line.turn = create(conversationv1.TurnIdSchema, { value: "turn-1" });
      },
    },
    {
      name: "its recorded place",
      change: (line: storev1.StoreLineAt) => {
        line.place = {
          case: "recordedPlace",
          value: create(conversationv1.ConversationPlaceSchema, {
            atMs: 5n,
            ordinal: 1,
          }),
        };
      },
    },
  ])("serves a line again that gained only $name", async (tt) => {
    // Arrange.
    const changed = push("line", "1", "unit-a", "m2");
    if (changed.frame.case === "line") tt.change(changed.frame.value);
    const { reader } = scripted(
      [
        () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
        () => openedAt("m1", WATCH_2),
      ],
      [
        endingWatch([]),
        standingWatch([changed, push("line", "2", "unit-b", "m3")]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const frames = await nextFrames(session.tail, 1);
    session.close();

    // Assert.
    expect(frames).toEqual(["entry 1 unit-a"]);
  });

  it("states where its page and every frame leave the consumer", async () => {
    // Arrange.
    const { reader } = scripted(
      [() => openedAt("m1", WATCH, [storedLine("1", "unit-a")])],
      [
        standingWatch([
          push("line", "2", "unit-b"),
          push("line", "3", "unit-c", "m3"),
        ]),
      ],
    );
    const session = await reader.openAgentPage(BOOK, REPAINT);

    // Act.
    const marks = [session.writtenThrough?.value];
    for await (const frame of session.tail) {
      marks.push(frame.writtenThrough?.value);
      if (marks.length === 3) break;
    }
    session.close();

    // Assert.
    expect(marks).toEqual(["m1", undefined, "m3"]);
  });

  it("refuses to relay an empty mark, which no caller could open by", async () => {
    // Arrange.
    const { reader } = scripted(
      Array.from(
        { length: READ_RETRY_POLICY.maxAttempts },
        () => () => openedAt("", WATCH),
      ),
      [],
    );

    // Act, Assert.
    await expect(reader.openAgentPage(BOOK, REPAINT)).rejects.toBeInstanceOf(
      UnreadableAnswerError,
    );
  });

  describe("opened with the mark its caller's last watch came through", () => {
    /** The opening of a caller whose own watch was cut at line 2 and mark m1. */
    const CUT_CALLER: AgentOpening = {
      case: "knownThrough",
      value: pointer("2"),
      updatedSince: create(conversationv1.HistoryWriteMarkSchema, {
        value: "m1",
      }),
    };

    /** LINE, placed at an instant. */
    function placedAt(
      line: storev1.StoreLineAt,
      atMs: bigint,
    ): storev1.StoreLineAt {
      line.place = {
        case: "recordedPlace",
        value: create(conversationv1.ConversationPlaceSchema, { atMs }),
      };
      return line;
    }

    /** An open that succeeded on a page that stops short of the pointer. */
    function openedShort(
      watch: storev1.AgentSessionToken,
      lines: storev1.StoreLineAt[],
    ): storev1.OpenAgentSessionResponse {
      const response = opened(morePage(lines), watch);
      if (response.result.case === "success")
        response.result.value.writtenThrough = mark("m1");
      return response;
    }

    it("asks the store for both, and tells what was missed from what is new", async () => {
      // Arrange.
      const { reader, openings } = scripted(
        [() => openedAt("m1", WATCH)],
        [
          standingWatch([
            push("restated", "1", "unit-a-done"),
            push("retired", "2", "unit-b"),
            push("line", "3", "unit-c", "m4"),
          ]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, 3);
      session.close();

      // Assert.
      expect(openings).toEqual(["knownThrough 2 since m1"]);
      expect(session.writtenThrough?.value).toBe("m1");
      expect(frames).toEqual([
        "restated 1 unit-a-done",
        "retired 2 unit-b",
        "entry 3 unit-c",
      ]);
    });

    it("restates a line of its page only when that line changed since the page", async () => {
      // Arrange. The store does not know what the page carried.
      const { reader } = scripted(
        [
          () =>
            openedAt("m1", WATCH, [
              storedLine("4", "unit-d"),
              storedLine("3", "unit-c"),
            ]),
        ],
        [
          standingWatch([
            push("restated", "3", "unit-c"),
            push("restated", "4", "unit-d-done", "m5"),
          ]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, 1);
      session.close();

      // Assert.
      expect(frames).toEqual(["restated 4 unit-d-done"]);
    });

    it("opens again as it was opened first when it is cut while it restates", async () => {
      // Resumed by the mark alone, the store would bring the line still owed as
      // news. The line at 5 was first written between the two opens, so it is.
      // Arrange.
      const { reader, openings } = scripted(
        [
          () => openedAt("m1", WATCH, [storedLine("4", "unit-d")]),
          () =>
            openedAt("m1", WATCH_2, [
              storedLine("5", "unit-e"),
              storedLine("4", "unit-d"),
            ]),
        ],
        [
          endingWatch([
            push("restated", "0", "unit-z-done"),
            push("retired", "1", "unit-a"),
          ]),
          standingWatch([
            push("restated", "0", "unit-z-done"),
            push("retired", "1", "unit-a"),
            push("restated", "2", "unit-b-done"),
            push("restated", "5", "unit-e", "m6"),
            push("line", "6", "unit-f", "m7"),
          ]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, 6);
      session.close();

      // Assert. The pointer is the caller's own, never one the page reached. The
      // line at 5 was served off the page, so its restating is a mark alone.
      expect(openings).toEqual([
        "knownThrough 2 since m1",
        "knownThrough 2 since m1",
      ]);
      expect(frames).toEqual([
        "restated 0 unit-z-done",
        "retired 1 unit-a",
        "entry 5 unit-e",
        "restated 2 unit-b-done",
        "caughtUp m6",
        "entry 6 unit-f",
      ]);
    });

    it("resumes by the mark alone once everything missed was restated", async () => {
      // Arrange.
      const { reader, openings } = scripted(
        [() => openedAt("m1", WATCH), () => openedAt("m3", WATCH_2)],
        [
          endingWatch([push("restated", "1", "unit-a-done", "m3")]),
          standingWatch([push("line", "3", "unit-c", "m4")]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      await nextFrames(session.tail, 2);
      session.close();

      // Assert.
      expect(openings).toEqual(["knownThrough 2 since m1", "writtenThrough m3"]);
    });

    it("leaves to the watch what its first page stopped short of, cut or not", async () => {
      // The page held the newest lines first written since the pointer, and the
      // book more below them. A re-open's page reaching one of those would bring
      // it as news.
      // Arrange.
      const { reader } = scripted(
        [
          () =>
            openedShort(WATCH, [placedAt(storedLine("9", "unit-i"), 90n)]),
          () =>
            openedAt("m1", WATCH_2, [
              placedAt(storedLine("10", "unit-j"), 100n),
              placedAt(storedLine("4", "unit-d"), 40n),
            ]),
        ],
        [
          endingWatch([]),
          standingWatch([push("restated", "4", "unit-d", "m9")]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, 2);
      session.close();

      // Assert.
      expect(frames).toEqual(["entry 10 unit-j", "restated 4 unit-d"]);
    });

    it.each([
      {
        name: "the book's newest line, which its page carried",
        page: [storedLine("3", "unit-c")],
        gap: [
          push("restated", "1", "unit-a-done"),
          push("restated", "3", "unit-c", "m4"),
        ],
        want: ["restated 1 unit-a-done", "caughtUp m4"],
      },
      {
        name: "the only line it was owed",
        page: [storedLine("3", "unit-c")],
        gap: [push("restated", "3", "unit-c", "m4")],
        want: ["caughtUp m4"],
      },
    ])("brings its caller the mark of a last line it withholds: $name", async (tt) => {
      // Arrange.
      const { reader } = scripted(
        [() => openedAt("m1", WATCH, tt.page)],
        [standingWatch(tt.gap)],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, tt.want.length);
      session.close();

      // Assert.
      expect(frames).toEqual(tt.want);
    });

    it("brings its caller that mark on a watch resumed by one too", async () => {
      // Arrange. The second watch owes line 3 as it was already served.
      const { reader } = scripted(
        [() => openedAt("m1", WATCH), () => openedAt("m3", WATCH_2)],
        [
          endingWatch([push("restated", "3", "unit-c", "m3")]),
          standingWatch([push("line", "3", "unit-c", "m4")]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, 2);
      session.close();

      // Assert.
      expect(frames).toEqual(["restated 3 unit-c", "caughtUp m4"]);
    });

    it("sends a caller that stated no mark no frame without a line", async () => {
      // It may be a daemon older than the arm, which would record the frame as
      // one it cannot read.
      // Arrange.
      const { reader } = scripted(
        [
          () => openedAt("m1", WATCH, [storedLine("1", "unit-a")]),
          () => openedAt("m1", WATCH_2),
        ],
        [
          endingWatch([]),
          standingWatch([
            push("line", "1", "unit-a", "m2"),
            push("line", "2", "unit-b", "m3"),
          ]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, {
        case: "knownThrough",
        value: pointer("0"),
      });

      // Act.
      const frames = await nextFrames(session.tail, 1);
      session.close();

      // Assert.
      expect(frames).toEqual(["entry 2 unit-b"]);
    });

    /** Every second answer of a store that can no longer restate. */
    const RESTATES_NO_MORE = [
      { name: "an older store answers the re-open", refusal: undefined },
      { name: "the store refuses the mark at the re-open", refusal: staleMark },
    ];

    it.each(RESTATES_NO_MORE)("loses nothing its page stopped short of, and says what is history, when $name", async (tt) => {
      // The first page stopped at 9, with 4 and 5 below it. By the second open
      // the page reaches the caller's pointer, 9 was updated and 10 written.
      // Arrange.
      const wholeGap = (): storev1.OpenAgentSessionResponse =>
        openedAt("n5", WATCH_2, [
          placedAt(storedLine("10", "unit-j"), 100n),
          placedAt(storedLine("9", "unit-i-done"), 90n),
          placedAt(storedLine("5", "unit-e"), 50n),
          placedAt(storedLine("4", "unit-d"), 40n),
        ]);
      const { reader, openings } = scripted(
        [
          () => openedShort(WATCH, [placedAt(storedLine("9", "unit-i"), 90n)]),
          ...(tt.refusal === undefined ? [] : [tt.refusal]),
          wholeGap,
        ],
        [
          endingWatch([
            create(storev1.WatchAgentSessionResponseSchema, {
              frame: {
                case: "restated",
                value: placedAt(storedLine("4", "unit-d"), 40n),
              },
            }),
          ]),
          standingWatch([push("line", "11", "unit-k", "n6")]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      const frames = await nextFrames(session.tail, 5);
      const through = session.servedThrough();
      session.close();

      // Assert.
      expect(openings.slice(1)).toEqual(
        tt.refusal === undefined
          ? ["knownThrough 2 since m1"]
          : ["knownThrough 2 since m1", "knownThrough 2"],
      );
      expect(frames).toEqual([
        "restated 4 unit-d",
        "restated 5 unit-e",
        "restated 9 unit-i-done",
        "entry 10 unit-j",
        "entry 11 unit-k",
      ]);
      expect(through).toBe("11");
    });

    it("does not end on a conclusion across a cut that left it owing", async () => {
      // Arrange. Both opens name the caller's own line the newest.
      const { reader } = scripted(
        [
          () => openedAt("m1", WATCH, [], "2"),
          () => openedAt("m1", WATCH_2, [], "2"),
        ],
        [
          endingWatch([push("restated", "0", "unit-z-done")]),
          standingWatch([
            push("restated", "0", "unit-z-done"),
            push("restated", "1", "unit-a-done", "m3"),
          ]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);
      const tail = session.tail[Symbol.asyncIterator]();
      const frames = [await tail.next()];

      // Act.
      session.concludeThrough(pointer("2"));
      frames.push(await tail.next(), await tail.next());

      // Assert.
      expect(
        frames.map((next) => (next.done === true ? "done" : named(next.value))),
      ).toEqual(["restated 0 unit-z-done", "restated 1 unit-a-done", "done"]);
    });

    it("does not end on a conclusion while it still owes what was missed", async () => {
      // Arrange. The head the teardown names is the caller's own line.
      const { reader } = scripted(
        [() => openedAt("m1", WATCH, [], "2")],
        [
          standingWatch([
            push("restated", "0", "unit-z-done"),
            push("restated", "1", "unit-a-done", "m3"),
          ]),
        ],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);
      const tail = session.tail[Symbol.asyncIterator]();
      const first = await tail.next();

      // Act.
      session.concludeThrough(pointer("2"));
      const second = await tail.next();
      const third = await tail.next();

      // Assert.
      expect([first.done, second.done, third.done]).toEqual([
        false,
        false,
        true,
      ]);
    });

    it("ends at once on a conclusion through the book's newest when nothing was missed", async () => {
      // Arrange.
      const { reader } = scripted(
        [() => openedAt("m1", WATCH, [], "2")],
        [standingWatch([])],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      session.concludeThrough(pointer("2"));
      const next = await session.tail[Symbol.asyncIterator]().next();

      // Assert.
      expect(next.done).toBe(true);
    });

    /** Every answer that leaves the caller's mark unheeded, and its record. */
    const UNHEEDED = [
      {
        name: "a store older than marks answers with none",
        opens: [() => opened(floorPage([storedLine("3", "unit-c")]), WATCH)],
        asked: ["knownThrough 2 since m1"],
        states: undefined,
        message:
          "the store does not restate what changed since a write mark, so a book is caught up from the caller's pointer alone; an older line updated or retired meanwhile may be missed",
      },
      {
        name: "a store older than the field answers with its page's own",
        opens: [() => openedAt("m5", WATCH, [storedLine("3", "unit-c")])],
        asked: ["knownThrough 2 since m1"],
        states: "m5",
        message:
          "the store does not restate what changed since a write mark, so a book is caught up from the caller's pointer alone; an older line updated or retired meanwhile may be missed",
      },
      {
        name: "the store refuses the mark as stale",
        opens: [
          staleMark,
          () => openedAt("n5", WATCH, [storedLine("3", "unit-c")]),
        ],
        asked: ["knownThrough 2 since m1", "knownThrough 2"],
        states: "n5",
        message:
          "the store cannot restate what changed since the caller's write mark, so a book is caught up from the caller's pointer alone; an older line updated or retired meanwhile may be missed",
      },
    ];

    it.each(UNHEEDED)("catches up from the pointer alone when $name", async (tt) => {
      // Arrange.
      const { reader, openings } = scripted(tt.opens, []);

      // Act.
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);
      session.close();

      // Assert.
      expect(openings).toEqual(tt.asked);
      expect(session.page.entries.map(unitOf)).toEqual(["unit-c"]);
      expect(session.writtenThrough?.value).toBe(tt.states);
    });

    it.each(UNHEEDED)("records what may be missed when $name", async (tt) => {
      // Arrange.
      const { reader } = scripted(tt.opens, []);
      const before = logSinkMark();

      // Act.
      (await reader.openAgentPage(BOOK, CUT_CALLER)).close();

      // Assert.
      expect(logRecordsSince(before)).toContainEqual(
        expect.objectContaining({
          level: "info",
          message: tt.message,
          context: containing({ known_through: "2" }),
        }),
      );
    });

    it("reads its tail as an ordinary catch-up's when the mark went unheeded", async () => {
      // Arrange. Nothing is restated, so a cut is resumed by the watch's mark.
      const { reader, openings } = scripted(
        [() => openedAt("m5", WATCH), () => openedAt("m5", WATCH_2)],
        [endingWatch([]), standingWatch([push("line", "3", "unit-c", "m6")])],
      );
      const session = await reader.openAgentPage(BOOK, CUT_CALLER);

      // Act.
      await nextFrames(session.tail, 1);
      session.close();

      // Assert.
      expect(openings).toEqual(["knownThrough 2 since m1", "writtenThrough m5"]);
    });

    it("asks for both again, not for the pointer alone, on a store still coming back", async () => {
      // Arrange.
      const { reader, openings } = scripted(
        [
          () => {
            throw new Error("connect ENOENT store.sock");
          },
          () => openedAt("m1", WATCH),
        ],
        [],
      );

      // Act.
      (await reader.openAgentPage(BOOK, CUT_CALLER)).close();

      // Assert.
      expect(openings).toEqual([
        "knownThrough 2 since m1",
        "knownThrough 2 since m1",
      ]);
    });

    it("records no fallback when the pointer is refused too", async () => {
      // Arrange.
      const stale = (): storev1.OpenAgentSessionResponse =>
        refusedOpen(
          {
            case: "stalePointer",
            value: create(storev1.OpenAgentSessionStalePointerSchema, {}),
          },
          "names no line of this book",
        );
      const { reader } = scripted([stale, stale], []);
      const before = logSinkMark();

      // Act.
      await expect(reader.openAgentPage(BOOK, CUT_CALLER)).rejects.toThrow();

      // Assert.
      expect(
        logRecordsSince(before).filter((record) =>
          record.message.includes("caught up from the caller's pointer alone"),
        ),
      ).toEqual([]);
    });

    it("records that an unheeded mark's page stopped short of the pointer", async () => {
      // Arrange.
      const { reader } = scripted(
        [() => opened(morePage([storedLine("9", "unit-i")]), WATCH)],
        [],
      );
      const before = logSinkMark();

      // Act.
      (await reader.openAgentPage(BOOK, CUT_CALLER)).close();

      // Assert.
      expect(logRecordsSince(before)).toContainEqual(
        expect.objectContaining({
          context: containing({ known_through: "2", page_stopped_short: true }),
        }),
      );
    });

    it("surfaces the pointer's own refusal, which the mark was not at fault for", async () => {
      // Arrange.
      const stale = (): storev1.OpenAgentSessionResponse =>
        refusedOpen(
          {
            case: "stalePointer",
            value: create(storev1.OpenAgentSessionStalePointerSchema, {}),
          },
          "names no line of this book",
        );
      const { reader } = scripted([stale, stale], []);

      // Act, Assert.
      await expect(reader.openAgentPage(BOOK, CUT_CALLER)).rejects.toMatchObject(
        { kind: "stale_pointer" },
      );
    });

    it("states the real book's mark on the last row a deferred book owed", async () => {
      // Arrange.
      const { reader } = scripted(
        [
          () =>
            openedAt("m3", WATCH, [
              storedLine("2", "unit-b"),
              storedLine("1", "unit-a"),
            ]),
        ],
        [standingWatch([])],
      );
      reader.noteAgentMinted("book-1");
      const session = await reader.openAgentPage(BOOK, REPAINT, () => true);
      reader.noteAgentRows(["book-1"]);

      // Act.
      const marks: (string | undefined)[] = [];
      for await (const frame of session.tail) {
        marks.push(frame.writtenThrough?.value);
        if (marks.length === 2) break;
      }
      session.close();

      // Assert.
      expect([session.writtenThrough, ...marks]).toEqual([
        undefined,
        undefined,
        "m3",
      ]);
    });
  });
});

describe("the one place a settled conclusion ends the tail", () => {
  it("leaves no hand-rolled settle-and-abort block beside endIfSettled", () => {
    // Arrange. A copy beside the helper could drift from it, ending a tail
    // without stopping it or stopping it without cancelling the call.
    const source = readFileSync(
      fileURLToPath(new URL("../../src/store/reader.ts", import.meta.url)),
      "utf8",
    );

    // Act.
    const handRolled = source.match(/if \(settled\(\)\) \{\s*stopped = true;/g) ?? [];

    // Assert.
    expect(handRolled).toEqual([]);
  });
});
