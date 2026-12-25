// How long the page's rendering took, noted in the work ledger. See
// src/render-probe.ts; test/webkit/stall-cause.webkit.test.ts holds it in the
// real engine.
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { installRenderProbe } from "../src/render-probe.js";
import { WorkLedger, type WorkSource } from "../src/work-ledger.js";
import { frameQueue, type FrameQueue } from "./frame-queue.js";
import { nextTask } from "./next-task.js";

let clock: number;
let ledger: WorkLedger;
let frames: FrameQueue;
let posted: number;
let deliverOne: () => void;
let arrived: number;
let closed: boolean;
let stop: () => void;

/** Run a piece of SOURCE for MS, leaving its microtasks still to run. */
function run(source: WorkSource, ms: number): void {
  ledger.run(ledger.causeOf(source, "a"), () => {
    clock += ms;
  });
}

/** Run a piece of SOURCE for MS, and the microtasks it left. */
async function piece(source: WorkSource, ms: number): Promise<void> {
  run(source, ms);
  await nextTask();
}

/** Deliver the message out, and each one posted on its arrival. */
function deliver(): void {
  while (arrived < posted) deliverOne();
}

/** What the ledger charged to SOURCE so far. */
function charged(source: WorkSource): number {
  return ledger.attribute(0, clock).causes.find((cause) => cause.source === source)?.ms ?? 0;
}

/** What the ledger charged to rendering so far. */
function rendered(): number {
  return charged("rendering");
}

beforeEach(() => {
  clock = 0;
  ledger = new WorkLedger(() => clock);
  frames = frameQueue();
  posted = 0;
  arrived = 0;
  closed = false;
  stop = installRenderProbe(ledger, {
    frame: frames.frame,
    messages: (delivered) => {
      deliverOne = () => {
        arrived += 1;
        delivered();
      };
      return {
        post: () => {
          posted += 1;
        },
        close: () => {
          closed = true;
        },
      };
    },
  });
});

afterEach(() => stop());

describe("installRenderProbe", () => {
  it("schedules nothing on a page that does nothing", () => {
    expect([frames.asked(), posted]).toEqual([0, 0]);
  });

  it("charges the time from a frame's callback to its message", async () => {
    // Arrange
    await piece("frame", 5);
    clock += 40;

    // Act
    deliver();
    clock += 100;

    // Assert
    expect(rendered()).toBe(40);
  });

  it("asks for no frame of its own after a frame's callback", async () => {
    // Act
    await piece("frame", 5);

    // Assert
    expect(frames.asked()).toBe(0);
  });

  it("has one message out at a time however many pieces ended", async () => {
    // Act
    await piece("frame", 5);
    await piece("frame", 5);

    // Assert
    expect(posted).toBe(1);
  });

  it("counts its messages from the last piece that ended", async () => {
    // Arrange
    await piece("stream", 5);
    await piece("frame", 5);
    clock += 3;

    // Act: the one out when the frame ended says nothing of what the frame drew.
    deliverOne();
    clock += 20;
    deliverOne();
    clock += 30;
    deliverOne();
    clock += 100;

    // Assert
    expect([posted, rendered()]).toEqual([3, 53]);
  });

  it("charges the engine's work between a piece outside a frame and its message", async () => {
    // Arrange
    await piece("stream", 5);
    clock += 170;

    // Act
    deliver();
    clock += 100;

    // Assert
    expect(rendered()).toBe(170);
  });

  it("goes on charging the layout after a message that arrived once the style was done", async () => {
    // Arrange
    await piece("stream", 5);
    clock += 18;
    deliverOne();
    clock += 121;

    // Act
    deliverOne();
    clock += 100;

    // Assert
    expect(rendered()).toBe(139);
  });

  it("goes on charging after a tick that came between the work and its rendering", async () => {
    // Arrange
    await piece("stream", 5);
    await piece("timer", 0);
    clock += 170;

    // Act
    deliver();

    // Assert
    expect([posted, rendered()]).toEqual([2, 170]);
  });

  it("goes on charging an update an observer ran inside, without starting it over", async () => {
    // Arrange
    await piece("frame", 5);
    clock += 10;
    await piece("observer", 4);
    clock += 6;

    // Act
    deliver();

    // Assert
    expect([posted, rendered()]).toEqual([2, 16]);
  });

  it("charges the engine's work after an observer that ran on its own", async () => {
    // Arrange
    await piece("observer", 4);
    clock += 12;

    // Act
    deliver();

    // Assert
    expect(rendered()).toBe(12);
  });

  it("asks for the one frame that draws what a burst of other work changed", async () => {
    // Act
    await piece("timer", 5);
    await piece("stream", 5);

    // Assert
    expect(frames.asked()).toBe(1);
  });

  it("times the rendering of the frame it asked for", async () => {
    // Arrange
    await piece("timer", 5);
    deliver();
    frames.run();
    clock += 30;

    // Act
    deliver();

    // Assert
    expect(rendered()).toBe(30);
  });

  it.each(["stream", "editor", "observer"] as const)("asks for a frame after a piece of %s the clock saw take no time", async (source) => {
    // Act
    await piece(source, 0);

    // Assert
    expect(frames.asked()).toBe(1);
  });

  it.each(["unary", "boot"] as const)("measures the rendering after a standing %s the clock saw take no time", async (source) => {
    // Arrange
    ledger.settle(ledger.stand(ledger.causeOf(source, "a")));
    await nextTask();
    clock += 30;

    // Act
    deliver();

    // Assert
    expect([frames.asked(), rendered()]).toEqual([1, 30]);
  });

  it("asks for nothing after a timer's tick no longer than a step of WebKit's clock", async () => {
    // Act
    await piece("timer", 1);

    // Assert
    expect([frames.asked(), posted]).toEqual([0, 0]);
  });

  it("charges a piece what it left to its microtasks, and rendering only what follows", async () => {
    // Arrange: the next frame of a network read is decoded before the engine renders.
    run("stream", 5);
    clock += 60;
    await nextTask();
    clock += 40;

    // Act
    deliver();

    // Assert
    expect([charged("stream"), rendered()]).toEqual([65, 40]);
  });

  it("charges a phase of the boot what it left to its microtasks", async () => {
    // Arrange
    ledger.settle(ledger.stand(ledger.causeOf("boot", "mount")));
    clock += 15;
    await nextTask();
    clock += 30;

    // Act
    deliver();

    // Assert
    expect([charged("boot"), rendered()]).toEqual([15, 30]);
  });

  it("leaves the boot charged after a call the boot made", async () => {
    // Arrange
    ledger.stand(ledger.causeOf("boot", "context"));
    run("editor", 0);
    clock += 20;
    await nextTask();

    // Act
    deliver();
    clock += 5;

    // Assert
    expect([charged("boot"), rendered()]).toEqual([25, 0]);
  });

  it("asks for no frame after its own measurement", async () => {
    // Arrange
    await piece("frame", 5);
    clock += 40;

    // Act
    deliver();

    // Assert
    expect(frames.asked()).toBe(0);
  });

  it("measures again at the next frame", async () => {
    // Arrange
    await piece("frame", 5);
    clock += 10;
    deliver();
    await piece("frame", 5);
    clock += 15;

    // Act
    deliver();

    // Assert
    expect([posted, rendered()]).toEqual([4, 25]);
  });

  it("charges nothing and posts nothing once stopped", async () => {
    // Arrange
    await piece("timer", 5);
    deliver();

    // Act
    stop();
    frames.run();
    await piece("frame", 5);
    clock += 50;

    // Assert
    expect([posted, rendered(), closed]).toEqual([2, 0, true]);
  });
});
