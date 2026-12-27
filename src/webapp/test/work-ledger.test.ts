// What the page's main thread did, piece by piece. See src/work-ledger.ts.
import { beforeEach, describe, expect, it, vi } from "vitest";

import { WorkLedger, asWork, pageWork, type Attribution, type WorkSource } from "../src/work-ledger.js";
import { nextTask } from "./next-task.js";

let clock: number;
let ledger: WorkLedger;

/** Hold the main thread for MS. */
function work(ms: number): void {
  clock += ms;
}

/** Run a piece of NAME of SOURCE that takes MS. */
function piece(source: WorkSource, name: string, ms: number): void {
  ledger.run(ledger.causeOf(source, name), () => work(ms));
}

/** ATTRIBUTION's causes as `source:name ms count longest`. */
function told({ causes }: Attribution): string[] {
  return causes.map((c) => `${c.source}:${c.name} ${c.ms} ${c.count} ${c.longestMs}`);
}

beforeEach(() => {
  clock = 0;
  ledger = new WorkLedger(() => clock);
});

describe("causeOf", () => {
  it("answers one id for one cause however often it is asked", () => {
    expect(ledger.causeOf("timer", "a")).toBe(ledger.causeOf("timer", "a"));
  });

  it.each([
    ["another name", "timer", "b"],
    ["another source", "frame", "a"],
  ] as const)("answers another id for %s", (_case, source, name) => {
    expect(ledger.causeOf(source, name)).not.toBe(ledger.causeOf("timer", "a"));
  });
});

describe("run", () => {
  it("answers what the work answers", () => {
    expect(ledger.run(ledger.causeOf("timer", "a"), () => 7)).toBe(7);
  });

  it("throws what the work throws, and still charges its time", () => {
    // Arrange
    const failing = (): never => {
      work(30);
      throw new Error("the work's own");
    };

    // Act
    const run = (): void => ledger.run(ledger.causeOf("timer", "a"), failing);

    // Assert
    expect(run).toThrow("the work's own");
    expect(told(ledger.attribute(0, clock))).toEqual(["timer:a 30 1 30"]);
  });

  it("charges nothing after a piece that threw", () => {
    // Arrange
    try {
      ledger.run(ledger.causeOf("timer", "a"), () => {
        throw new Error("the work's own");
      });
    } catch {
      // The subject is what follows.
    }

    // Act
    work(50);

    // Assert
    expect(ledger.attribute(0, clock).unattributedMs).toBe(50);
  });
});

describe("attribute", () => {
  it("adds a cause's pieces up, with their count and the longest", () => {
    // Arrange
    piece("stream", "WatchFeed", 20);
    piece("stream", "WatchFeed", 50);

    // Act / Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["stream:WatchFeed 70 2 50"]);
  });

  it("names the longest cause first", () => {
    // Arrange
    piece("timer", "ticker", 10);
    piece("frame", "sidebar", 40);

    // Act / Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["frame:sidebar 40 1 40", "timer:ticker 10 1 10"]);
  });

  it("charges a nested piece to itself alone, and the outer one to what is left of it", () => {
    // Arrange
    ledger.run(ledger.causeOf("stream", "WatchFeed"), () => {
      work(10);
      piece("observer", "band-fit", 30);
      work(20);
    });

    // Act
    const attribution = ledger.attribute(0, clock);

    // Assert: the outer piece's two stretches are still one piece.
    expect(told(attribution)).toEqual(["stream:WatchFeed 30 1 30", "observer:band-fit 30 1 30"]);
    expect(attribution.unattributedMs).toBe(0);
  });

  it("counts only the part of a piece inside the window", () => {
    // Arrange
    piece("timer", "a", 100);

    // Act
    const attribution = ledger.attribute(60, 90);

    // Assert
    expect(told(attribution)).toEqual(["timer:a 30 1 30"]);
    expect(attribution.windowMs).toBe(30);
  });

  it("leaves out work that ended as the window began", () => {
    // Arrange
    piece("timer", "a", 100);
    work(20);

    // Act / Assert
    expect(ledger.attribute(100, clock)).toEqual({ windowMs: 20, causes: [], unattributedMs: 20, truncated: false });
  });

  it("counts a piece still running", () => {
    // Arrange
    let attribution: Attribution | null = null;

    // Act
    ledger.run(ledger.causeOf("timer", "a"), () => {
      work(40);
      attribution = ledger.attribute(0, clock);
    });

    // Assert
    expect(attribution).toMatchObject({ unattributedMs: 0, causes: [{ name: "a", ms: 40 }] });
  });

  it("answers the milliseconds nothing covers", () => {
    // Arrange
    work(15);
    piece("timer", "a", 10);
    work(5);

    // Act / Assert
    expect(ledger.attribute(0, clock).unattributedMs).toBe(20);
  });

  it("says a window older than the ring is truncated", () => {
    // Arrange
    ledger = new WorkLedger(() => clock, 2);
    for (let i = 0; i < 3; i++) piece("timer", "a", 10);

    // Act
    const attribution = ledger.attribute(0, clock);

    // Assert
    expect(attribution).toMatchObject({ truncated: true, unattributedMs: 10 });
    expect(told(attribution)).toEqual(["timer:a 20 2 10"]);
  });

  it("is not truncated by stretches dropped from before the window", () => {
    // Arrange
    ledger = new WorkLedger(() => clock, 2);
    for (let i = 0; i < 3; i++) piece("timer", "a", 10);

    // Act / Assert
    expect(ledger.attribute(20, clock).truncated).toBe(false);
  });

  it("spends no room on a piece the clock saw take no time", () => {
    // Arrange
    ledger = new WorkLedger(() => clock, 2);
    piece("stream", "WatchFeed", 10);
    for (let i = 0; i < 5; i++) piece("timer", "a", 0);

    // Act / Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["stream:WatchFeed 10 1 10"]);
  });
});

describe("stand", () => {
  it("charges the time outside every piece until it is settled", () => {
    // Arrange
    const standing = ledger.stand(ledger.causeOf("rendering", "update"));
    work(25);

    // Act
    ledger.settle(standing);
    work(10);

    // Assert
    const attribution = ledger.attribute(0, clock);
    expect(told(attribution)).toEqual(["rendering:update 25 1 25"]);
    expect(attribution.unattributedMs).toBe(10);
  });

  it("is paused by a piece run inside it", () => {
    // Arrange
    const standing = ledger.stand(ledger.causeOf("rendering", "update"));
    work(10);
    piece("observer", "band-fit", 5);
    work(10);

    // Act
    ledger.settle(standing);

    // Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["rendering:update 20 1 20", "observer:band-fit 5 1 5"]);
  });

  it.each(["frame", "timer", "editor"] as const)("is over once a %s begins, a task of its own", (source) => {
    // Arrange
    ledger.stand(ledger.causeOf("rendering", "update"));
    work(10);

    // Act
    piece(source, "a", 5);
    work(20);

    // Assert
    expect(ledger.attribute(0, clock).unattributedMs).toBe(20);
  });

  it("of the boot goes on past a call the boot itself made", () => {
    // Arrange
    ledger.stand(ledger.causeOf("boot", "context"));

    // Act
    piece("editor", "presence", 0);
    work(20);

    // Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["boot:context 20 1 20"]);
  });

  it("begun inside a piece, charges only what follows the piece", () => {
    // Arrange
    ledger.run(ledger.causeOf("frame", "sidebar"), () => {
      ledger.stand(ledger.causeOf("rendering", "update"));
      work(10);
    });

    // Act
    work(7);

    // Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["frame:sidebar 10 1 10", "rendering:update 7 1 7"]);
  });

  it("is left alone by the settling of a piece already replaced", () => {
    // Arrange
    const first = ledger.stand(ledger.causeOf("unary", "A"));
    ledger.stand(ledger.causeOf("unary", "B"));

    // Act
    ledger.settle(first);
    work(10);

    // Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["unary:B 10 1 10"]);
  });
});

describe("standing", () => {
  it("says which source is charged outside every piece, if any", () => {
    // Arrange
    const before = ledger.standing();

    // Act
    const standing = ledger.stand(ledger.causeOf("rendering", "update"));
    const during = ledger.standing();
    ledger.settle(standing);

    // Assert
    expect([before, during, ledger.standing()]).toEqual([null, "rendering", null]);
  });
});

describe("standForContinuations", () => {
  it("charges the handling of a settled promise, through the functions it is awaited in", async () => {
    // Arrange: a caller two async functions away from the answer.
    const call = async (): Promise<void> => {
      await Promise.resolve();
      ledger.standForContinuations(ledger.causeOf("unary", "ListChats"));
    };
    const wrapped = async (): Promise<void> => call();

    // Act
    await wrapped();
    work(35);

    // Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["unary:ListChats 35 1 35"]);
  });

  it("charges nothing that runs in a later task", async () => {
    // Arrange
    ledger.standForContinuations(ledger.causeOf("unary", "ListChats"));

    // Act
    await nextTask();
    work(35);

    // Assert
    expect(ledger.attribute(0, clock).unattributedMs).toBe(35);
  });

  it("goes on the piece it is given, which stays one piece", () => {
    // Arrange
    const cause = ledger.causeOf("stream", "WatchFeed");
    ledger.onWork({ ran: (_source, _ms, ended, piece) => void ledger.standForContinuations(ended, piece), stood: vi.fn() });

    // Act
    ledger.run(cause, () => work(10));
    work(15);

    // Assert
    expect(told(ledger.attribute(0, clock))).toEqual(["stream:WatchFeed 25 1 25"]);
  });

  it("follows the last of a burst for as long as the first, and settles once", async () => {
    // Arrange
    const stood = vi.fn();
    ledger.onWork({ ran: vi.fn(), stood });
    ledger.standForContinuations(ledger.causeOf("unary", "A"));
    await Promise.resolve();
    const last = ledger.standForContinuations(ledger.causeOf("unary", "B"));

    // Act
    await nextTask();

    // Assert
    expect([ledger.standing(), stood.mock.calls]).toEqual([null, [["unary", 0, ledger.causeOf("unary", "B"), last]]]);
  });
});

describe("onWork", () => {
  it("tells of each piece as it ends, with all it ran", () => {
    // Arrange
    const ended: [WorkSource, number][] = [];
    ledger.onWork({ ran: (source, ms) => void ended.push([source, ms]), stood: vi.fn() });

    // Act
    ledger.run(ledger.causeOf("stream", "WatchFeed"), () => {
      work(10);
      piece("observer", "band-fit", 5);
    });

    // Assert
    expect(ended).toEqual([
      ["observer", 5],
      ["stream", 15],
    ]);
  });

  it("tells of a standing piece as it is settled", () => {
    // Arrange
    const listener = { ran: vi.fn(), stood: vi.fn() };
    ledger.onWork(listener);
    const standing = ledger.stand(ledger.causeOf("boot", "mount"));
    work(12);

    // Act
    ledger.settle(standing);

    // Assert
    expect([listener.stood.mock.calls, listener.ran.mock.calls]).toEqual([[["boot", 12, ledger.causeOf("boot", "mount"), standing]], []]);
  });

  it("tells of nothing once stopped", () => {
    // Arrange
    const listener = { ran: vi.fn(), stood: vi.fn() };
    const stop = ledger.onWork(listener);

    // Act
    stop();
    piece("timer", "a", 5);

    // Assert
    expect(listener.ran).not.toHaveBeenCalled();
  });
});

describe("asWork", () => {
  it("hands the function its arguments and answers its answer, noted in the page's ledger", () => {
    // Arrange
    const run = vi.spyOn(pageWork, "run");
    try {
      const add = asWork("observer", "a test's", (a: number, b: number) => a + b);

      // Act
      const sum = add(2, 3);

      // Assert
      expect(sum).toBe(5);
      expect(run.mock.calls.map(([cause]) => cause)).toEqual([pageWork.causeOf("observer", "a test's")]);
    } finally {
      run.mockRestore();
    }
  });
});
