/**
 * The vendor's skills, loaded again in place.
 *
 * WHAT THIS GUARDS: that a burst of changes is one reload, that the last state
 * on disk is always loaded, that a change is owed until a vendor answered for
 * it (no query yet, or one that ended under the call), and that only a refusal
 * reaches the session as a stale set.
 */
import { describe, expect, it } from "vitest";
import { SETTLE_MS, SkillReload, type SkillReloadOutcome } from "../../src/engine/skill-reload.js";
import { logRecordsDuring, logRecordsSince, logSinkMark } from "../log-records.js";
import { FakeSkillWatchFs } from "./skill-watch-fake.js";

const RELOADED: SkillReloadOutcome = { kind: "reloaded", skills: 3 };

/** A reload whose clock the test moves and whose vendor answers when it is let. */
function arrange(): {
  clock: FakeSkillWatchFs;
  reload: SkillReload;
  refused: string[][];
  asked: () => number;
  answer: (outcome: SkillReloadOutcome) => Promise<void>;
} {
  const clock = new FakeSkillWatchFs();
  const refused: string[][] = [];
  const waiting: ((outcome: SkillReloadOutcome) => void)[] = [];
  let asked = 0;
  const reload = new SkillReload({
    after: (ms, fn) => clock.after(ms, fn),
    reload: () => {
      asked += 1;
      return new Promise((resolve) => waiting.push(resolve));
    },
    refused: (paths) => refused.push([...paths]),
  });
  return {
    clock,
    reload,
    refused,
    asked: () => asked,
    answer: async (outcome) => {
      const settle = waiting.shift();
      if (settle === undefined) throw new Error("the vendor was asked for no reload");
      settle(outcome);
      await drained();
    },
  };
}

/** Every promise already settled has run its callbacks. */
const drained = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

/** Let the burst's wait pass, and the reload it starts reach the vendor. */
async function settle(clock: FakeSkillWatchFs): Promise<void> {
  clock.tick(SETTLE_MS);
  await drained();
}

describe("SkillReload", () => {
  it("asks for nothing while nothing changed", async () => {
    const { clock, reload, asked } = arrange();

    reload.opened();
    await settle(clock);

    expect(asked()).toBe(0);
  });

  it("loads a burst of changes in one call, once it has settled", async () => {
    const { clock, reload, asked } = arrange();
    reload.noteChange("/skills/a");
    clock.tick(SETTLE_MS - 1);
    reload.noteChange("/skills/b");
    await drained();
    const before = asked();

    clock.tick(1);
    await drained();

    expect([before, asked()]).toEqual([0, 1]);
  });

  it("records the reload at INFO with what changed and how many skills are loaded", async () => {
    const { clock, reload, answer } = arrange();
    reload.noteChange("/skills/a");
    reload.noteChange("/skills/b");
    await settle(clock);

    const mark = logSinkMark();
    await answer(RELOADED);
    const records = logRecordsSince(mark);

    expect(records.find((r) => r.level === "info")?.context).toMatchObject({ changed: ["/skills/a", "/skills/b"], skills: 3 });
  });

  it("asks again, after the call in flight, for a change seen during it", async () => {
    const { clock, reload, asked, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);
    reload.noteChange("/skills/a");
    await settle(clock);
    const during = asked();

    await answer(RELOADED);

    expect([during, asked()]).toEqual([1, 2]);
  });

  it("keeps a change seen while no query stands, for the query that opens", async () => {
    const { clock, reload, asked, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);
    await answer({ kind: "no_query" });
    await settle(clock);
    const waiting = asked();

    reload.opened();
    await settle(clock);

    expect([waiting, asked()]).toEqual([1, 2]);
  });

  it("asks a query that opened while the one asked was ending", async () => {
    const { clock, reload, asked, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);
    reload.opened();

    await answer({ kind: "no_query" });
    await settle(clock);

    expect(asked()).toBe(2);
  });

  it("owes nothing once the vendor answered", async () => {
    const { clock, reload, asked, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);

    await answer(RELOADED);
    reload.opened();
    await settle(clock);

    expect(asked()).toBe(1);
  });

  it("tells the session of a refusal, and records its cause at ERROR once", async () => {
    const { clock, reload, refused, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);

    const mark = logSinkMark();
    await answer({ kind: "refused", detail: { cause: "unknown request", bound_ms: 5 } });
    const records = logRecordsSince(mark);

    expect([refused, records.filter((r) => r.level === "error").map((r) => r.context)]).toEqual([
      [["/skills/a"]],
      [expect.objectContaining({ changed: ["/skills/a"], cause: "unknown request", bound_ms: 5 })],
    ]);
  });

  it("loads a later change after a refusal", async () => {
    const { clock, reload, asked, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);
    await answer({ kind: "refused", detail: { cause: "busy" } });

    reload.noteChange("/skills/b");
    await settle(clock);

    expect(asked()).toBe(2);
  });

  it("asks for nothing after it is abandoned", async () => {
    const { clock, reload, asked } = arrange();
    reload.noteChange("/skills/a");

    reload.abandon();
    reload.noteChange("/skills/b");
    reload.opened();
    await settle(clock);

    expect(asked()).toBe(0);
  });

  it("asks for nothing when abandoned while its call waited behind another", async () => {
    const { clock, reload, asked, answer } = arrange();
    reload.noteChange("/skills/a");
    await settle(clock);
    reload.noteChange("/skills/b");
    await settle(clock);

    reload.abandon();
    await answer(RELOADED);

    expect(asked()).toBe(1);
  });

  it("records a change at DEBUG as it is noted", () => {
    const { reload } = arrange();

    const records = logRecordsDuring(() => reload.noteChange("/skills/a"));

    expect(records.map((r) => [r.level, r.context["changed"]])).toEqual([["debug", "/skills/a"]]);
  });
});
