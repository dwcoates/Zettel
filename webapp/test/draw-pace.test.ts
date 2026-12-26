// @vitest-environment jsdom
/**
 * When a page may draw what its streams queued. See src/draw-pace.ts.
 *
 * The clock, the frames, the tasks and the timers are the test's own, so each
 * case says exactly which of them ended a wait.
 */
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  DRAW_BUDGET_MS,
  FIRST_FRAME_FALLBACK_MS,
  FRAME_FALLBACK_MS,
  UNSHOWN_REST_MS,
  createDrawPace,
  nextTask,
  pageDrawPace,
  type DrawPass,
  type ShowCatchUp,
} from "../src/draw-pace.js";
import { createListeners } from "../src/listeners.js";
import { pagePresence, type PresenceCause } from "../src/presence.js";
import { tearDownPage } from "../src/page-teardown.js";
import { frameQueue } from "./frame-queue.js";
import { captureLogRecords, forwardedRecords } from "./log-capture.js";
import { settle } from "./settled.js";

/** A pace on hand-run clocks, over a page the test shows and hides. */
function paced(initial: { shown?: boolean; visible?: boolean } = {}) {
  const page = { shown: initial.shown ?? true, visible: initial.visible ?? true };
  const frames = frameQueue();
  const tasks = frameQueue();
  const listeners = createListeners<[boolean, PresenceCause]>();
  let at = 0;
  let serial = 0;
  const timers = new Map<number, { due: number; fn: () => void }>();
  const caughtUp: ShowCatchUp[] = [];
  const pace = createDrawPace({
    now: () => at,
    onCaughtUp: (each) => caughtUp.push(each),
    frame: frames.frame,
    task: tasks.frame,
    timers: {
      setTimeout: (fn, ms) => {
        serial += 1;
        timers.set(serial, { due: at + ms, fn });
        return serial;
      },
      clearTimeout: (handle) => timers.delete(handle),
    },
    visible: () => page.visible,
    presence: { shown: () => page.shown, onChange: (fn) => listeners.add(fn) },
  });
  return {
    pace,
    caughtUp,
    frames,
    tasks,
    listeners,
    timers,
    /** MS go by in one block of drawing, in which no timer can fire. */
    advance(ms: number): void {
      at += ms;
    },
    /** Let MS pass, firing every timer that falls due. */
    pass(ms: number): void {
      at += ms;
      for (const [handle, timer] of [...timers]) {
        if (timer.due > at) continue;
        timers.delete(handle);
        timer.fn();
      }
    },
    /** The host shows or hides the page. */
    show(shown: boolean): void {
      page.shown = shown;
      listeners.notify(shown, "host");
    },
    /** The document turns visible or hidden. */
    see(visible: boolean): void {
      page.visible = visible;
      listeners.notify(visible, "visibility");
    },
  };
}

/** Whether PASS admits its next frame without anything else happening. */
async function admits(pass: DrawPass): Promise<boolean> {
  let admitted = false;
  void pass.admitted().then(() => {
    admitted = true;
  });
  await settle();
  return admitted;
}

/** Ask PASS for its next frame; answers whether it has been admitted yet. */
function ask(pass: DrawPass): () => Promise<boolean> {
  let admitted = false;
  void pass.admitted().then(() => {
    admitted = true;
  });
  return async () => {
    await settle();
    return admitted;
  };
}

/** Draw one frame of PASS and run it dry. */
async function drawOne(pass: DrawPass): Promise<void> {
  pass.filled(1);
  await pass.admitted();
  pass.ranDry();
}

/** An unshown page whose one queue has just been drawn and rests on one state, asking for it. */
async function resting() {
  const h = paced({ shown: false });
  const pass = h.pace.pass();
  await drawOne(pass);
  h.tasks.run();
  pass.filled(1);
  const admitted = ask(pass);
  await settle();
  return { h, pass, admitted };
}

describe("a turn on a shown page", () => {
  it("draws the first push after a quiet spell at once", async () => {
    const { pace } = paced();
    expect(await admits(pace.pass())).toBe(true);
  });

  it("draws on while the budget lasts", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await pass.admitted();
    h.pass(DRAW_BUDGET_MS - 1);
    // Act / Assert
    expect(await admits(pass)).toBe(true);
  });

  it("waits once the budget is spent", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await pass.admitted();
    h.pass(DRAW_BUDGET_MS);
    // Act / Assert
    expect(await admits(pass)).toBe(false);
  });

  it("draws again at the next animation frame", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await pass.admitted();
    h.pass(DRAW_BUDGET_MS);
    const admitted = ask(pass);
    await settle();
    // Act
    h.frames.run();
    // Assert
    expect(await admitted()).toBe(true);
  });

  it("draws again after the fallback where frames are suspended", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await pass.admitted();
    h.pass(DRAW_BUDGET_MS);
    const admitted = ask(pass);
    await settle();
    // Act
    h.pass(FRAME_FALLBACK_MS);
    // Assert
    expect(await admitted()).toBe(true);
  });

  it("counts the fallback from the draw's end, so a slow row still waits for its frame", async () => {
    // Arrange: one row takes longer than the whole fallback.
    const h = paced();
    const pass = h.pace.pass();
    await pass.admitted();
    h.advance(FRAME_FALLBACK_MS + 1);
    const admitted = ask(pass);
    // Act: the event loop is back, and runs the timers that are due.
    h.pass(0);
    // Assert
    expect(await admitted()).toBe(false);
  });

  it("ends its turns by tasks once a frame has failed to come", async () => {
    // Arrange: no frame came for the first turn, and a second one is spent.
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    h.pass(FRAME_FALLBACK_MS);
    await drawOne(pass);
    const admitted = ask(pass);
    const before = await admitted();
    // Act
    h.tasks.run();
    // Assert
    expect([before, await admitted()]).toEqual([false, true]);
  });

  it("asks for one frame however many turns go by without it", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    h.pass(FRAME_FALLBACK_MS);
    // Act
    await drawOne(pass);
    h.tasks.run();
    await drawOne(pass);
    // Assert
    expect(h.frames.asked()).toBe(1);
  });

  it("ends its turns by frames again once one has come", async () => {
    // Arrange: the frames stopped, and one comes at last.
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    h.pass(FRAME_FALLBACK_MS);
    h.frames.run();
    await drawOne(pass);
    const admitted = ask(pass);
    await settle();
    h.tasks.run();
    const byTask = await admitted();
    // Act
    h.frames.run();
    // Assert
    expect([byTask, await admitted()]).toEqual([false, true]);
  });

  it("draws a queue that ran dry no more in the same turn", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    // Act / Assert
    expect(await admits(pass)).toBe(false);
  });

  it("draws a queue that ran dry in the next turn", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    h.frames.run();
    // Act / Assert
    expect(await admits(pass)).toBe(true);
  });

  it("holds nothing against a queue that ran dry before it drew anything", async () => {
    // Arrange: another queue's turn stands.
    const h = paced();
    await drawOne(h.pace.pass());
    const pass = h.pace.pass();
    pass.ranDry();
    // Act / Assert
    expect(await admits(pass)).toBe(true);
  });

  it("shares one budget between every queue of the page", async () => {
    // Arrange
    const h = paced();
    await drawOne(h.pace.pass());
    h.pass(DRAW_BUDGET_MS);
    // Act / Assert
    expect(await admits(h.pace.pass())).toBe(false);
  });

  it("lets one queue draw at a time, so the budget is read again after its row", async () => {
    // Arrange: two queues wait for the turn's end.
    const h = paced();
    const [first, second] = [h.pace.pass(), h.pace.pass()];
    await drawOne(first);
    await drawOne(second);
    const asked = [ask(first), ask(second)];
    await settle();
    h.frames.run();
    const together = [await asked[0](), await asked[1]()];
    // Act: the first one's row spends the whole budget.
    h.advance(DRAW_BUDGET_MS);
    first.ranDry();
    // Assert
    expect([together, await asked[1]()]).toEqual([[true, false], false]);
  });

  it("hands the page to the queue that waited longest, so a long backlog starves no other", async () => {
    // Arrange: one queue is being drawn and another asks.
    const h = paced();
    const [busy, other] = [h.pace.pass(), h.pace.pass()];
    await busy.admitted();
    const others = ask(other);
    await settle();
    // Act: the busy queue has more, and asks again.
    const busys = ask(busy);
    // Assert
    expect([await others(), await busys()]).toEqual([true, false]);
  });

  it("moves the line on when the queue at its head is released", async () => {
    // Arrange: both wait for the turn's end, one behind the other.
    const h = paced();
    await drawOne(h.pace.pass());
    h.pass(DRAW_BUDGET_MS);
    const [head, next] = [h.pace.pass(), h.pace.pass()];
    ask(head);
    const admitted = ask(next);
    await settle();
    head.release();
    await settle();
    // Act
    h.frames.run();
    // Assert
    expect(await admitted()).toBe(true);
  });
});

describe("a turn where nothing is painted", () => {
  it.each([
    ["the document is hidden", { visible: false }],
    ["the host shows another page", { shown: false }],
  ])("ends at the next task while %s", async (_when, page) => {
    // Arrange
    const h = paced(page);
    const pass = h.pace.pass();
    await pass.admitted();
    h.pass(DRAW_BUDGET_MS);
    const admitted = ask(pass);
    await settle();
    // Act
    h.tasks.run();
    // Assert
    expect(await admitted()).toBe(true);
    expect(h.frames.asked()).toBe(0);
  });
});

describe("the rest of an unshown page", () => {
  it("draws a queue's first push at once", async () => {
    expect(await admits(paced({ shown: false }).pace.pass())).toBe(true);
  });

  it("holds the next push until the rest is over", async () => {
    const { h, admitted } = await resting();
    h.pass(UNSHOWN_REST_MS - 1);
    expect(await admitted()).toBe(false);
  });

  it("draws once the rest is over", async () => {
    const { h, admitted } = await resting();
    h.pass(UNSHOWN_REST_MS);
    expect(await admitted()).toBe(true);
  });

  it("draws the moment the host shows the page", async () => {
    const { h, admitted } = await resting();
    h.show(true);
    expect(await admitted()).toBe(true);
  });

  it("rests on when the page's presence changes and it is still not shown", async () => {
    const { h, admitted } = await resting();
    h.listeners.notify(false, "visibility");
    expect(await admitted()).toBe(false);
  });

  it("is cut short by a hurry", async () => {
    const { pass, admitted } = await resting();
    pass.hurry();
    expect(await admitted()).toBe(true);
  });

  it("goes on while one state replaces another", async () => {
    const { pass, admitted } = await resting();
    pass.filled(1);
    expect(await admitted()).toBe(false);
  });

  it("is cut short by a second frame that replaced none", async () => {
    const { pass, admitted } = await resting();
    pass.filled(2);
    expect(await admitted()).toBe(true);
  });

  it("is not taken by a backlog the page was hidden with", async () => {
    // Arrange: a shown page's queue is drawn, and two more frames wait in it.
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    pass.filled(2);
    // Act
    h.show(false);
    // Assert
    expect(await admits(pass)).toBe(true);
  });

  it("is taken again after a hurried draw", async () => {
    // Arrange
    const { h, pass, admitted } = await resting();
    pass.hurry();
    await admitted();
    pass.ranDry();
    h.tasks.run();
    // Act / Assert
    expect(await admits(pass)).toBe(false);
  });
});

describe("a released pass", () => {
  it("ends the wait it is in", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    const admitted = ask(pass);
    await settle();
    // Act
    pass.release();
    // Assert
    expect(await admitted()).toBe(true);
  });

  it("leaves no timer behind it", async () => {
    // Arrange: a resting pass on an unshown page.
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    await drawOne(pass);
    ask(pass);
    await settle();
    // Act
    pass.release();
    await settle();
    // Assert
    expect(h.timers.size).toBe(0);
  });

  it("is not behind, whatever arrives after it", () => {
    // Arrange
    const { pace } = paced();
    const pass = pace.pass();
    pass.filled(1);
    // Act
    pass.release();
    pass.filled(1);
    // Assert
    expect(pace.behind()).toBe(false);
  });
});

describe("behind", () => {
  it("says a frame waits until it is drawn", async () => {
    // Arrange
    const { pace } = paced();
    const pass = pace.pass();
    const seen = [pace.behind()];
    // Act
    pass.filled(1);
    seen.push(pace.behind());
    await pass.admitted();
    seen.push(pace.behind());
    pass.ranDry();
    seen.push(pace.behind());
    // Assert
    expect(seen).toEqual([false, true, true, false]);
  });
});

describe("drawsUnseen", () => {
  it("says no between draws", () => {
    expect(paced({ shown: false }).pace.drawsUnseen()).toBe(false);
  });

  it("says no of a push that arrived on a shown page", async () => {
    // Arrange
    const { pace } = paced();
    const pass = pace.pass();
    pass.filled(1);
    // Act
    await pass.admitted();
    // Assert
    expect(pace.drawsUnseen()).toBe(false);
  });

  it("says yes of a push the page was hidden on before it was drawn", async () => {
    // Arrange: a push that came on the shown page waits for its frame.
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    pass.filled(1);
    const admitted = ask(pass);
    await settle();
    // Act
    h.show(false);
    await settle();
    h.show(true);
    await admitted();
    // Assert
    expect(h.pace.drawsUnseen()).toBe(true);
  });

  it("says yes of what waited while the page was not shown, until all of it is drawn", async () => {
    // Arrange: a push waits out the rest, and the page is shown.
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    await drawOne(pass);
    h.tasks.run();
    pass.filled(1);
    const admitted = ask(pass);
    await settle();
    h.show(true);
    await admitted();
    const catchingUp = h.pace.drawsUnseen();
    // Act: it ran dry, and the next push arrives on the page now shown.
    pass.ranDry();
    pass.filled(1);
    const next = ask(pass);
    await settle();
    h.frames.run();
    h.frames.run();
    const drawn = await next();
    // Assert
    expect([catchingUp, drawn, h.pace.drawsUnseen()]).toEqual([true, true, false]);
  });
});

describe("a page shown while it is behind", () => {
  /**
   * An unshown page in the middle of a backlog: its rest was ended with WAITING
   * frames in the queue, and the turn it had is spent.
   */
  async function behindBy(waiting: number) {
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    await drawOne(pass);
    h.advance(DRAW_BUDGET_MS);
    pass.filled(waiting);
    pass.hurry();
    const admitted = ask(pass);
    await settle();
    return { h, pass, admitted };
  }

  it("draws what rested in every queue before its first frame, whatever the budget says", async () => {
    // Arrange
    const { h, pass, admitted } = await resting();
    const other = h.pace.pass();
    other.filled(1);
    const otherAdmitted = ask(other);
    await settle();
    h.show(true);
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    // Act
    pass.ranDry();
    // Assert
    expect(await otherAdmitted()).toBe(true);
  });

  it("holds what arrives after the show to the budget", async () => {
    // Arrange
    const { h, pass, admitted } = await resting();
    h.show(true);
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    // Act
    pass.filled(1);
    // Assert
    expect(await admits(pass)).toBe(false);
  });

  it("draws one turn and no more before the first frame has painted", async () => {
    // Arrange: the show's turn spends its budget.
    const { h, pass, admitted } = await behindBy(2);
    h.show(true);
    const first = await admitted();
    h.advance(DRAW_BUDGET_MS);
    const second = ask(pass);
    // Act: the first frame paints what the show drew, and the next one draws on.
    h.frames.run();
    const atFirst = await second();
    h.frames.run();
    // Assert
    expect([first, atFirst, await second()]).toEqual([true, false, true]);
  });

  it("lets no second turn in ahead of a first frame that comes late", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(2);
    h.show(true);
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    const second = ask(pass);
    await settle();
    // Act: no frame has come for longer than any other turn waits.
    h.pass(FIRST_FRAME_FALLBACK_MS - 1);
    // Assert
    expect(await second()).toBe(false);
  });

  it("draws on when its first frame never comes", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(2);
    h.show(true);
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    const second = ask(pass);
    await settle();
    // Act
    h.pass(FIRST_FRAME_FALLBACK_MS);
    // Assert
    expect(await second()).toBe(true);
  });

  it("holds the turn of a push that comes after the first frame no longer than any other", async () => {
    // Arrange: nothing waited at the show, and its first frame has gone by.
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    h.show(true);
    h.frames.run();
    await drawOne(pass);
    const admitted = ask(pass);
    await settle();
    // Act
    h.frames.run();
    // Assert
    expect(await admitted()).toBe(true);
  });

  it("draws one turn before the first frame of a document that turns visible after the show", async () => {
    // Arrange: the host shows the page while its document is still hidden.
    const { h, pass, admitted } = await behindBy(2);
    h.see(false);
    h.show(true);
    // The unshown page's spent turn ends, and the next one draws.
    h.tasks.run();
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    const second = ask(pass);
    await settle();
    h.see(true);
    const atOnce = await second();
    h.advance(DRAW_BUDGET_MS);
    const third = ask(pass);
    await settle();
    // Act
    h.frames.run();
    // Assert
    expect([atOnce, await third()]).toEqual([true, false]);
  });

  it("begins a turn of its own, whatever the unshown page's turn had spent", async () => {
    // Arrange: an unshown turn has spent its budget, and the queue has more.
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    pass.filled(2);
    await pass.admitted();
    h.advance(DRAW_BUDGET_MS);
    const admitted = ask(pass);
    await settle();
    // Act
    h.show(true);
    const drawn = await admitted();
    h.advance(DRAW_BUDGET_MS);
    const next = ask(pass);
    await settle();
    // The unshown turn's task comes late, and ends nothing.
    h.tasks.run();
    // Assert
    expect([drawn, await next()]).toEqual([true, false]);
  });

  it("gives a frame back between the turns after the first", async () => {
    // Arrange: the first frame has painted, and the second turn is spent.
    const { h, pass, admitted } = await behindBy(3);
    h.show(true);
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    const second = ask(pass);
    await settle();
    h.frames.run();
    h.frames.run();
    await second();
    h.advance(DRAW_BUDGET_MS);
    const third = ask(pass);
    const before = await third();
    // Act
    h.frames.run();
    // Assert
    expect([before, await third()]).toEqual([false, true]);
  });

  it("drains no faster for a caller that waits until it is caught up", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(2);
    h.show(true);
    void h.pace.caughtUp();
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    // Act / Assert
    expect(await admits(pass)).toBe(false);
  });

  it("says once how much waited, in how many turns, and how long it took", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(2);
    h.show(true);
    await admitted();
    h.advance(DRAW_BUDGET_MS);
    const second = ask(pass);
    await settle();
    h.frames.run();
    h.frames.run();
    await second();
    h.advance(3);
    // Act: it runs dry, and then draws one more push.
    pass.ranDry();
    h.frames.run();
    await drawOne(pass);
    // Assert
    expect(h.caughtUp).toEqual([{ frames: 2, turns: 2, ms: DRAW_BUDGET_MS + 3 }]);
  });

  it("counts what waited in every queue, and waits for the last of them", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(2);
    const other = h.pace.pass();
    other.filled(3);
    h.show(true);
    await admitted();
    pass.ranDry();
    const before = h.caughtUp.length;
    // Act
    await other.admitted();
    other.ranDry();
    // Assert
    expect([before, h.caughtUp]).toEqual([0, [{ frames: 5, turns: 1, ms: 0 }]]);
  });

  it("says nothing when nothing waited", async () => {
    // Arrange
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    // Act
    h.show(true);
    await drawOne(pass);
    // Assert
    expect(h.caughtUp).toEqual([]);
  });

  it("leaves out a queue that ended with frames undrawn", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(1);
    const dropped = h.pace.pass();
    dropped.filled(3);
    h.show(true);
    await admitted();
    dropped.release();
    // Act
    pass.ranDry();
    // Assert
    expect(h.caughtUp).toEqual([{ frames: 1, turns: 1, ms: 0 }]);
  });

  it("says nothing when all that waited was dropped", async () => {
    // Arrange
    const { h, pass } = await behindBy(2);
    h.show(true);
    // Act
    pass.release();
    // Assert
    expect(h.caughtUp).toEqual([]);
  });

  it("says nothing of a catching up the page was hidden in", async () => {
    // Arrange
    const { h, pass, admitted } = await behindBy(1);
    h.show(true);
    await admitted();
    h.show(false);
    // Act
    pass.ranDry();
    // Assert
    expect(h.caughtUp).toEqual([]);
  });
});

describe("caughtUp", () => {
  it("resolves at once when nothing waits", async () => {
    await expect(paced().pace.caughtUp()).resolves.toBeUndefined();
  });

  it("ends the rest of a queue that waits, and resolves once it is drawn", async () => {
    // Arrange
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    await drawOne(pass);
    h.tasks.run();
    pass.filled(1);
    const admitted = ask(pass);
    let done = false;
    // Act
    void h.pace.caughtUp().then(() => {
      done = true;
    });
    const drawable = await admitted();
    const before = done;
    pass.ranDry();
    await settle();
    // Assert
    expect([drawable, before, done]).toEqual([true, false, true]);
  });

  it("resolves when the queue it waits for is released", async () => {
    // Arrange
    const { pace } = paced();
    const pass = pace.pass();
    pass.filled(1);
    const caughtUp = pace.caughtUp();
    // Act
    pass.release();
    // Assert
    await expect(caughtUp).resolves.toBeUndefined();
  });
});

describe("a piece", () => {
  /** Ask H's pace for a piece that notes each draw in DREW as NAME, up to MOST of them, each taking MS. */
  function piece(h: ReturnType<typeof paced>, drew: string[], most = 1, ms = 0, name = "piece"): () => void {
    return h.pace.nextPiece((spent) => {
      for (let i = 0; i < most; i += 1) {
        drew.push(name);
        h.advance(ms);
        if (spent()) return;
      }
    });
  }

  /** PASS draws one push taking MS once it is admitted, noted in DREW. */
  function push(h: ReturnType<typeof paced>, pass: DrawPass, drew: string[], ms = 0): void {
    pass.filled(1);
    void pass.admitted().then(() => {
      drew.push("push");
      h.advance(ms);
      pass.ranDry();
    });
  }

  it("draws nothing in the turn it was asked in", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    // Act
    piece(h, drew);
    await settle();
    // Assert
    expect(drew).toEqual([]);
  });

  it("draws at the next frame, once", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    piece(h, drew);
    // Act
    await h.frames.runApart();
    await h.frames.runApart();
    // Assert
    expect(drew).toEqual(["piece"]);
  });

  it("draws after the pushes of its frame, though it was asked first", async () => {
    // Arrange: the turn has drawn the queue dry, so its next push waits for the frame.
    const h = paced();
    const pass = h.pace.pass();
    const drew: string[] = [];
    await drawOne(pass);
    piece(h, drew);
    push(h, pass, drew);
    // Act
    await h.frames.runApart();
    // Assert
    expect(drew).toEqual(["push", "piece"]);
  });

  it("draws on with what the pushes left of the budget", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    const drew: string[] = [];
    await drawOne(pass);
    piece(h, drew, 10, 2);
    push(h, pass, drew, DRAW_BUDGET_MS - 4);
    // Act
    await h.frames.runApart();
    // Assert
    expect(drew).toEqual(["push", "piece", "piece"]);
  });

  it("draws one thing in a frame whose pushes spent the budget", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    const drew: string[] = [];
    await drawOne(pass);
    piece(h, drew, 10);
    push(h, pass, drew, DRAW_BUDGET_MS);
    // Act
    await h.frames.runApart();
    // Assert
    expect(drew).toEqual(["push", "piece"]);
  });

  it("spends the budget of the pushes that come after it in its turn", async () => {
    // Arrange
    const h = paced();
    piece(h, [], 1, DRAW_BUDGET_MS);
    await h.frames.runApart();
    const admitted = ask(h.pace.pass());
    // Act
    const inItsTurn = await admitted();
    h.frames.run();
    // Assert
    expect([inItsTurn, await admitted()]).toEqual([false, true]);
  });

  it("draws one a frame when each asks for the next", async () => {
    // Arrange
    const h = paced();
    const drew: number[] = [];
    let frame = 0;
    const next = (): void => {
      h.pace.nextPiece(() => {
        drew.push(frame);
        next();
      });
    };
    next();
    // Act
    for (frame = 1; frame <= 3; frame += 1) await h.frames.runApart();
    // Assert
    expect(drew).toEqual([1, 2, 3]);
  });

  it("draws nothing once it is taken back", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    const takeBack = piece(h, drew);
    // Act
    takeBack();
    await h.frames.runApart();
    // Assert
    expect(drew).toEqual([]);
  });

  it("draws in the task after its turn's end when no frame comes", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    piece(h, drew);
    // Act
    h.pass(FRAME_FALLBACK_MS);
    const atTheEnd = [...drew];
    await h.tasks.runApart();
    // Assert
    expect([atTheEnd, drew]).toEqual([[], ["piece"]]);
  });

  it("draws by tasks on a page nobody is shown", async () => {
    // Arrange
    const h = paced({ shown: false });
    const drew: string[] = [];
    piece(h, drew);
    // Act: the first task ends the turn, the second is the piece's own.
    await h.tasks.runApart();
    await h.tasks.runApart();
    // Assert
    expect(drew).toEqual(["piece"]);
  });

  it("draws at a frame when the page is shown before its turn's task", async () => {
    // Arrange
    const h = paced({ shown: false });
    const drew: string[] = [];
    piece(h, drew);
    // Act: the first frame paints what the show drew, and the turn begun in it
    // is over a frame later.
    h.show(true);
    await h.frames.runApart();
    const atTheFirst = [...drew];
    await h.frames.runApart();
    await h.frames.runApart();
    // Assert
    expect([atTheFirst, drew]).toEqual([[], ["piece"]]);
  });

  it("draws by a task when the page is hidden before its frame", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    piece(h, drew);
    // Act
    h.show(false);
    await h.tasks.runApart();
    // Assert
    expect(drew).toEqual(["piece"]);
  });

  it("leaves a show's first frame to what the show drew", async () => {
    // Arrange: the show's own turn drew a push, and the piece was asked in it.
    const h = paced({ shown: false });
    h.show(true);
    await h.pace.pass().admitted();
    const drew: string[] = [];
    piece(h, drew);
    // Act
    await h.frames.runApart();
    const atTheFirst = [...drew];
    await h.frames.runApart();
    // Assert
    expect([atTheFirst, drew]).toEqual([[], ["piece"]]);
  });

  it("keeps no page behind", () => {
    // Arrange
    const h = paced();
    // Act
    piece(h, []);
    // Assert
    expect(h.pace.behind()).toBe(false);
  });
});

describe("a disposed pace", () => {
  it("draws no piece it was asked for", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    h.pace.nextPiece(() => drew.push("piece"));
    // Act
    h.pace.dispose();
    await h.frames.runApart();
    // Assert
    expect(drew).toEqual([]);
  });

  it("takes no piece and begins no turn for one", async () => {
    // Arrange
    const h = paced();
    const drew: string[] = [];
    h.pace.dispose();
    // Act
    h.pace.nextPiece(() => drew.push("piece"))();
    await h.frames.runApart();
    // Assert
    expect([drew, h.timers.size, h.frames.asked()]).toEqual([[], 0, 0]);
  });

  it("draws nothing more in the page that ended", async () => {
    // Arrange
    const h = paced();
    const pass = h.pace.pass();
    await drawOne(pass);
    const admitted = ask(pass);
    await settle();
    // Act
    h.pace.dispose();
    h.frames.drain();
    // Assert
    expect(await admitted()).toBe(false);
  });

  it("ends no rest, so an unshown page's waiting push is not drawn either", async () => {
    // Arrange
    const h = paced({ shown: false });
    const pass = h.pace.pass();
    await drawOne(pass);
    h.tasks.run();
    const admitted = ask(pass);
    await settle();
    // Act
    h.pace.dispose();
    h.pass(UNSHOWN_REST_MS);
    // Assert
    expect([await admitted(), h.timers.size]).toEqual([false, 0]);
  });

  it("draws nothing that arrives after it", async () => {
    // Arrange
    const { pace } = paced();
    const pass = pace.pass();
    // Act
    pace.dispose();
    pass.filled(1);
    // Assert
    expect(await admits(pass)).toBe(false);
  });

  it("still lets go of a queue that is released", async () => {
    // Arrange
    const { pace } = paced();
    const pass = pace.pass();
    pace.dispose();
    const admitted = ask(pass);
    await settle();
    // Act
    pass.release();
    // Assert
    expect(await admitted()).toBe(true);
  });

  it("keeps no timer and no presence listener", async () => {
    // Arrange
    const h = paced();
    await h.pace.pass().admitted();
    // Act
    h.pace.dispose();
    // Assert
    expect([h.timers.size, h.listeners.size]).toEqual([0, 0]);
  });
});

describe("nextTask", () => {
  it("runs its function in a later task, not in this one's microtasks", async () => {
    // Arrange
    const ran: string[] = [];
    // Act
    const task = new Promise<void>((resolve) => {
      nextTask(() => {
        ran.push("task");
        resolve();
      });
    });
    // Each microtask queues the next, all ahead of any later task.
    const chain = (left: number): void => {
      queueMicrotask(() => (left === 0 ? ran.push("microtasks") : chain(left - 1)));
    };
    chain(10);
    await task;
    // Assert
    expect(ran).toEqual(["microtasks", "task"]);
  });
});

describe("pageDrawPace", () => {
  afterEach(() => {
    tearDownPage();
    vi.unstubAllGlobals();
  });

  it("is one per page", () => {
    expect(pageDrawPace()).toBe(pageDrawPace());
  });

  it("is made anew for the page after a teardown", () => {
    // Arrange
    const before = pageDrawPace();
    // Act
    tearDownPage();
    // Assert
    expect(pageDrawPace()).not.toBe(before);
  });

  it("records what a page that was behind when shown took to catch up", async () => {
    // Arrange: an unshown page's queue rests on one push.
    const capture = captureLogRecords();
    pagePresence().setShown(false);
    const pass = pageDrawPace().pass();
    await drawOne(pass);
    pass.filled(1);
    const admitted = ask(pass);
    await settle();
    // Act
    pagePresence().setShown(true);
    await admitted();
    pass.ranDry();
    // Assert
    const record = (await forwardedRecords(capture)).find((each) => each.operation === "page.show-caught-up");
    expect(record?.context).toMatchObject({ frames: 1, turns: 1 });
    pass.release();
  });

  it("ends its turns at the page's own animation frames", async () => {
    // Arrange
    const frames = frameQueue();
    vi.stubGlobal("requestAnimationFrame", (fn: () => void) => {
      frames.frame(fn);
      return 0;
    });
    const pass = pageDrawPace().pass();
    await drawOne(pass);
    const admitted = ask(pass);
    const before = await admitted();
    // Act
    frames.run();
    // Assert
    expect([before, await admitted()]).toEqual([false, true]);
    pass.release();
  });
});
