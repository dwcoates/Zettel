/** engine/first-of.ts — the first of several promises, waited on again and again. */
import { describe, expect, it, vi } from "vitest";
import { firstOf, raceEntry } from "../../src/engine/first-of.js";
import { settleable } from "../../src/engine/settleable.js";

const ROUNDS = 1000;

/** One turn of the event loop. */
const oneTurn = (): Promise<"turn"> => new Promise((resolve) => setImmediate(() => resolve("turn")));

/** How many steps of the microtask queue `race` takes to settle once the promise it was given does. */
async function stepsToSettle(race: (read: Promise<string>) => Promise<unknown>): Promise<number> {
  const read = settleable<string>();
  let settled = false;
  void race(read.promise).then(() => {
    settled = true;
  });
  read.resolve("read");
  let steps = 0;
  while (!settled) {
    await Promise.resolve();
    steps += 1;
  }
  return steps;
}

describe("firstOf", () => {
  it("settles as the first entry to settle", async () => {
    // Arrange
    const first = settleable<string>();
    const second = settleable<string>();
    const race = firstOf(raceEntry(first.promise), raceEntry(second.promise));

    // Act
    second.resolve("second");
    first.resolve("first");

    // Assert
    await expect(race).resolves.toBe("second");
  });

  it("rejects as the first entry to settle rejected", async () => {
    // Arrange
    const standing = raceEntry(new Promise<never>(() => undefined));

    // Act
    const race = firstOf(raceEntry(Promise.reject(new Error("the read failed"))), standing);

    // Assert
    await expect(race).rejects.toThrow("the read failed");
  });

  it("settles as the first given of entries that settled before the race", async () => {
    // Arrange
    const first = raceEntry(Promise.resolve("first"));
    const second = raceEntry(Promise.resolve("second"));
    await oneTurn();

    // Act
    const race = firstOf(first, second);

    // Assert
    await expect(race).resolves.toBe("first");
  });

  it("registers once on a promise that outlives many races, and leaves no waiter on it", async () => {
    // Arrange
    const outliving = new Promise<never>(() => undefined);
    const registered = vi.spyOn(outliving, "then");
    const standing = raceEntry(outliving);

    // Act
    const won: number[] = [];
    for (let round = 0; round < ROUNDS; round++) won.push(await firstOf(raceEntry(Promise.resolve(round)), standing));

    // Assert
    expect(won).toHaveLength(ROUNDS);
    expect(registered).toHaveBeenCalledTimes(1);
    expect(standing.waiter).toBeUndefined();
  });

  it("refuses a second race on an entry one already waits on, and takes no other entry's slot", async () => {
    // Arrange
    const read = settleable<string>();
    const shared = raceEntry(read.promise);
    const free = raceEntry(new Promise<never>(() => undefined));
    const standing = firstOf(shared);

    // Act
    const second = firstOf(free, shared);

    // Assert
    await expect(second).rejects.toThrow("a race is already waiting on one of these entries");
    expect(free.waiter).toBeUndefined();
    read.resolve("read");
    await expect(standing).resolves.toBe("read");
  });

  it("handles the rejection of an entry that lost its race", async () => {
    // Arrange
    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    let fail: (error: Error) => void = () => undefined;
    const read = raceEntry(
      new Promise<never>((_resolve, reject) => {
        fail = reject;
      }),
    );

    // Act
    const won = await firstOf(read, raceEntry(Promise.resolve("released")));
    fail(new Error("the read failed after the release"));
    await oneTurn();
    process.off("unhandledRejection", unhandled);

    // Assert
    expect(won).toBe("released");
    expect(unhandled).not.toHaveBeenCalled();
  });

  it("still answers with a read that settled within one turn of the release", async () => {
    // Arrange: the release won the read's first race.
    const sent = settleable<string>();
    const read = raceEntry(sent.promise);
    await firstOf(read, raceEntry(Promise.resolve("released")));

    // Act
    const race = firstOf(read, raceEntry(oneTurn()));
    sent.resolve("already sent");

    // Assert
    await expect(race).resolves.toBe("already sent");
  });

  it("answers with the turn when the read is still waiting at its end", async () => {
    // Arrange
    const read = raceEntry(new Promise<never>(() => undefined));

    // Act
    const race = firstOf(read, raceEntry(oneTurn()));

    // Assert
    await expect(race).resolves.toBe("turn");
  });

  it("settles in no more microtasks than Promise.race", async () => {
    // Arrange
    const never = new Promise<never>(() => undefined);

    // Act
    const raced = await stepsToSettle((read) => Promise.race([read, never]));
    const entered = await stepsToSettle((read) => firstOf(raceEntry(read), raceEntry(never)));

    // Assert
    expect(entered).toBeLessThanOrEqual(raced);
  });
});
