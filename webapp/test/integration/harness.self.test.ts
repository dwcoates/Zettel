/**
 * THE HARNESS'S OWN CLAIMS, tested against the real harness.
 *
 * `settle()` is how every integration test waits, so a wrong settle is a
 * wrong suite. What is pinned here is the one property a healthy page under
 * load depends on: an outstanding request is waited for, not spun on.
 *
 * THE MUX CHANGED WHAT "IN FLIGHT" MEANS, so it is pinned here too. `settle`
 * counts a request in flight until its RESPONSE HEAD lands, which for a
 * standing stream is the accept. The page now holds ONE stream whose head
 * lands at boot and stays landed for the life of the document, so a view's
 * opening is no longer a request head at all — it is `SubscribePage`, a unary,
 * and a settle that returned before that unary answered would return before
 * the view it opens can have drawn anything.
 *
 * AND WHO PAYS THE COLD BOOT. Every file that boots the app pays its first
 * boot in `bootColdOnce`'s `beforeAll`, never in a test body; the check that
 * no file forgets to is a rule (rules/integration/harness.self.rules.test.ts).
 */
import { setFlagsFromString } from "node:v8";
import { runInNewContext } from "node:vm";
import { afterEach, describe, expect, it, vi } from "vitest";

import { HARNESS_EPOCH_MS, actOnce, bootColdOnce, filedFailureText, runAct, sharedMount, startHarness, type Harness, type HarnessOptions } from "./harness";
import { createLogger } from "../../src/log";
import { TITLE_REVEALED_ATTRIBUTE } from "../../src/feed/title-reveal.js";
import { CONVERSATION_DRAWN_ATTRIBUTE } from "../../src/feed/conversation-drawn.js";
import { realSetImmediate } from "../real-clock";
import { ROOT_FEED } from "./fake-daemon";
import { PERMISSION_POSED_AT_MS, WORKSPACE_ID, activityRow, clientFailure, feedId, toolCallRunningUnit, userPromptRow } from "./fixtures";

const log = createLogger("webapp.test.integration.harness");

let harness: Harness | undefined;

bootColdOnce();

afterEach(async () => {
  await harness?.stop();
  harness = undefined;
});

/**
 * A page whose every RPC answer is held back by `ms` of REAL time. The real
 * timer is taken now, before the harness fakes the clock. A view's open is a
 * `SubscribePage`, so holding that one is what a slow view opening looks like
 * from the page's side.
 */
function holdingAnswers(rpc: "SubscribePage" | "ClientLog", ms: number): HarnessOptions {
  const realSetTimeout = globalThis.setTimeout;
  return {
    aroundFetch: (underlying) => async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (url.endsWith(`/${rpc}`)) {
        await new Promise<void>((resolve) => realSetTimeout(resolve, ms));
      }
      return underlying(input, init);
    },
  };
}

/** Collect the garbage now, over several turns, so what only a weak reference held is gone. */
async function collectGarbage(): Promise<void> {
  setFlagsFromString("--expose-gc");
  const collect = runInNewContext("gc") as () => void;
  for (let i = 0; i < 6; i += 1) {
    await new Promise<void>((resolve) => realSetImmediate(() => resolve()));
    collect();
  }
}

describe("a page's cancelled stream", () => {
  it("lets go of the daemon's connection though a garbage collection came first", async () => {
    // Arrange: the page's one stream has stood through a collection.
    harness = await startHarness();
    const [page] = harness.fake.attachedPages();
    await collectGarbage();
    expect(page).toBeDefined();
    expect(harness.fake.attachedPages()).toEqual([page]);
    const detached = harness.fake.awaitPageDetached(page);

    // Act: going quiet cancels every stream the page holds.
    harness.ctx.quiesce();

    // Assert: the abort reached the connection, and the daemon saw it close.
    await detached;
    expect(harness.fake.attachedPages()).toEqual([]);
  });
});

describe("settle with a request outstanding", () => {
  it("waits for a slow answer instead of exhausting the round cap", async () => {
    // Arrange: a quiet round costs ~1ms and the cap is 60 rounds, so a unary
    // that takes 200ms of real time outlives any amount of spinning.
    harness = await startHarness(holdingAnswers("ClientLog", 200));
    harness.installClientLogSink();
    harness.fake.clearCalls();
    log.warn("the view arrived thin", { operation: "harness.self.slow-answer" });
    // Act: the throttle releases the record on its two second window, and the
    // settle that follows finds the request in flight.
    await harness.tick(2_000);
    // Assert: the settle returned once the answer landed, and the record went.
    expect(harness.fake.calls("clientLog")).toHaveLength(1);
  }, 1_500); // the 200ms hold on top of the boot; the integration global is for pages that wait on nothing real
});

describe("settle with a view's subscription outstanding", () => {
  it("does not return before the page's own stream has attached", async () => {
    // Arrange: every view's open is held back by real time, so a settle that
    // counted only the ONE stream's head — which lands at accept, long before
    // any view is subscribed — would come back with nothing subscribed at all.
    const slow = holdingAnswers("SubscribePage", 50);

    // Act: the boot's own settle is the one under test.
    harness = await startHarness(slow);

    // Assert: the page is attached and its views are subscribed by the time
    // the boot's settle returned. A settle that returned early would leave a
    // suite asserting on a page whose views had not opened yet — the exact
    // shape of a flake that only appears under load.
    expect(harness.fake.attachedPages()).toHaveLength(1);
    expect(harness.fake.pageSubscriptions().length).toBeGreaterThanOrEqual(6);
  }, 1_500); // several 50ms holds on top of the boot, for the same reason as above

  it("waits for a view's first frame, not merely for its subscription", async () => {
    // Arrange: a footer with text on it, so there is a first frame to miss.
    harness = await startHarness(holdingAnswers("SubscribePage", 50));

    // Act: no further settle — the boot's own is all this gets.
    // Assert: THE REPLAY IS ALREADY DRAWN. Each source registers and queues
    // its replay before `SubscribePage` answers, so the frame is on the wire
    // by the time the unary this settle waited for has landed; a subscription
    // whose registration happened after the answer would leave this empty.
    expect(harness.$(".footer-tokens")).not.toBeNull();
  }, 1_500); // same holds, same reason
});

/**
 * Rewrite one element on every turn of the REAL event loop until stopped, with
 * the text TEXT answers for that turn: a page that redraws itself with nothing
 * driving it. No settle converges on one whose text changes every turn.
 */
function redrawForever(text: (turn: number) => string = String): () => void {
  const element = document.createElement("div");
  element.setAttribute("data-self-redraw", "");
  document.body.append(element);
  let running = true;
  let count = 0;
  const step = (): void => {
    if (!running) return;
    element.textContent = text((count += 1));
    realSetImmediate(step);
  };
  realSetImmediate(step);
  return () => {
    running = false;
  };
}

describe("settle on a page that keeps redrawing itself", () => {
  it("returns once every redraw leaves the markup as it was", async () => {
    // Arrange: every round finds the page touched and its markup the same.
    harness = await startHarness();
    const stop = redrawForever(() => "the same words");

    // Act
    const settling = harness.settle();

    // Assert
    await expect(settling.finally(stop)).resolves.toBeUndefined();
  });

  it("refuses a page whose markup changes on every redraw", async () => {
    // Arrange
    harness = await startHarness();
    const stop = redrawForever();

    // Act
    const settling = harness.settle();

    // Assert
    await expect(settling.finally(stop)).rejects.toThrow(/never stopped changing/);
  });
});

describe("leaving the page", () => {
  it("quiets the page before its daemon stops", async () => {
    // Arrange
    const h = await startHarness();
    harness = h;

    // Act
    await h.stop();

    // Assert: no stream of this page is left to reconnect to a gone daemon.
    expect(h.ctx.isQuiesced()).toBe(true);
  });

  it("puts the real clock back after a boot the daemon refused", async () => {
    // Arrange / Act
    await expect(
      startHarness({ arrange: (fake) => fake.refuse("adoptWebWorkspace", "unknownWorkspace") }),
    ).rejects.toThrow();

    // Assert
    expect(vi.isFakeTimers()).toBe(false);
  });

  it("puts the real clock back when its own teardown fails", async () => {
    // Arrange: a page whose teardown settle can never converge.
    const h = await startHarness();
    harness = h;
    const stop = redrawForever();

    // Act
    try {
      await expect(h.stop()).rejects.toThrow(/never stopped changing/);
    } finally {
      stop();
    }

    // Assert
    expect([vi.isFakeTimers(), h.ctx.isQuiesced()]).toEqual([false, true]);
  });
});

/**
 * A ROW A LIVE PUSH DRAWS TYPES ITS TITLE OUT (title-reveal.ts), and
 * `finishTypeOuts` runs that type-out to its end on the faked frames.
 */
describe("finishing the page's title type-outs", () => {
  /** Boot, push a running tool call live, and settle. */
  async function pushedToolCall(): Promise<HTMLElement> {
    harness = await startHarness();
    await harness.fake.awaitStream("watchFeed");
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(toolCallRunningUnit(), { id: feedId("call-1") }));
    await harness.settle();
    const row = harness.row("call-1");
    if (row === null || row === undefined) throw new Error("the feed drew no row for call-1");
    return row;
  }

  it("shows the title whole once the type-outs are finished", async () => {
    // Arrange
    const row = await pushedToolCall();
    // Act
    await harness!.finishTypeOuts();
    // Assert
    expect([row.querySelector(`[${TITLE_REVEALED_ATTRIBUTE}]`), row.textContent?.includes("npm test")]).toEqual([
      null,
      true,
    ]);
  });
});

/**
 * A BOOTED PAGE HAS ITS CONVERSATION ON SCREEN: the boot runs the frames the
 * drawn mark waits for, so its record never lands inside a case, and every
 * test's page starts unmarked.
 */
describe("the boot's drawn mark", () => {
  it("is set by the time the boot returns", async () => {
    // Arrange, Act
    harness = await startHarness();
    // Assert
    expect(document.documentElement.hasAttribute(CONVERSATION_DRAWN_ATTRIBUTE)).toBe(true);
  });

  it("is cleared when the harness stops", async () => {
    // Arrange
    harness = await startHarness();
    // Act
    await harness.stop();
    // Assert
    expect(document.documentElement.hasAttribute(CONVERSATION_DRAWN_ATTRIBUTE)).toBe(false);
  });
});

describe("the fixtures' instants", () => {
  it("poses the permission fixture's ask at the harness clock's first instant", () => {
    expect(PERMISSION_POSED_AT_MS).toBe(BigInt(HARNESS_EPOCH_MS));
  });
});

/**
 * ONE MOUNTED APP SHARED BY A FILE'S CASES, each on its own slice
 * (`sharedMount`). THE CASES BELOW ARE A WALK, because what one case's end
 * leaves is the next case's subject: each states what the case before it did.
 * An early failure hides only the case right after it.
 */
describe("a shared mount", () => {
  const shared = sharedMount();
  let first: Harness | undefined;

  it("draws a case's rows under the turns the case gave them", async () => {
    // Arrange
    first = await shared();
    const row = userPromptRow("mine", { id: feedId("shared-row") });

    // Act
    first.fake.pushRow(WORKSPACE_ID, ROOT_FEED, row);
    await first.settle();

    // Assert: drawn, and still under the turn the case gave it.
    expect([first.row("shared-row") !== null, row.turn?.value]).toEqual([true, "turn-1"]);
  });

  it("starts the next case on an empty feed: the last case's rows were removed", async () => {
    // Arrange / Act: the case before drew shared-row.
    const app = await shared();

    // Assert
    expect([app, app.row("shared-row")]).toEqual([first, null]);
  });

  it("hands the case none of the panels an earlier case was handed", async () => {
    // Arrange / Act
    const app = await shared();

    // Assert
    expect(app.panels).toEqual([]);
  });

  it("files a failure the case reports", async () => {
    // Arrange
    const app = await shared();

    // Act
    app.ctx.failures.report(clientFailure("bootFailed"));

    // Assert
    expect(filedFailureText("bootFailed")).not.toBe("");
  });

  it("reads none of the failures an earlier case filed", async () => {
    // Arrange / Act: the case before filed bootFailed.
    const app = await shared();

    // Assert
    expect(app.failureArms()).toEqual([]);
    expect(() => filedFailureText("bootFailed")).toThrow("the page filed no bootFailed failure");
  });

  it("answers only the calls the case caused", async () => {
    // Arrange / Act: the mount's boot subscribed its views before this case.
    const app = await shared();

    // Assert
    expect(app.fake.calls("subscribePage")).toEqual([]);
  });

  it("moves the clock on within the case", async () => {
    // Arrange
    const app = await shared();

    // Act
    await app.tick(7_500);

    // Assert
    expect(Date.now()).toBeGreaterThanOrEqual(HARNESS_EPOCH_MS + 7_500);
  });

  it("starts the next case's clock back at the fixtures' epoch", async () => {
    // Arrange / Act: the case before moved the clock 7.5s on.
    await shared();

    // Assert: within the one beat the case may begin into.
    expect(Date.now() - HARNESS_EPOCH_MS).toBeGreaterThanOrEqual(0);
    expect(Date.now() - HARNESS_EPOCH_MS).toBeLessThan(1_000);
  });

  it("gives way to a fresh mount, which takes the document", async () => {
    // Arrange
    await shared();

    // Act
    harness = await startHarness();

    // Assert: the fresh page is the one drawn.
    expect(harness).not.toBe(first);
  });

  it("mounts again for the next case after a fresh mount displaced it", async () => {
    // Arrange / Act: the case before mounted fresh, and its afterEach stopped it.
    const app = await shared();
    app.fake.pushRow(WORKSPACE_ID, ROOT_FEED, userPromptRow("again", { id: feedId("again-row") }));
    await app.settle();

    // Assert: a new shared mount, drawing.
    expect([app === first, app.row("again-row") !== null]).toEqual([false, true]);
  });
});

/**
 * WHAT A SHARED MOUNT'S CASE END UNDOES, and what a displacing fresh mount
 * keeps. A WALK: each case reads what the case before it left.
 */
describe("a shared mount's case ends", () => {
  let undone = 0;
  const shared = sharedMount({
    endCase: async () => {
      undone += 1;
    },
  });

  it("runs the file's undo when a case that took the mount ends", async () => {
    // Arrange / Act
    await shared();

    // Assert: not yet: the case has not ended.
    expect(undone).toBe(0);
  });

  it("has run it once the case before ended", () => {
    // Assert: the case before took the mount and ended.
    expect(undone).toBe(1);
  });

  it("keeps the storage a fresh mount's case arranged when the fresh mount displaces it", async () => {
    // Arrange: the shared mount stands, and the case arranges what its fresh
    // boot will read.
    await shared();
    window.localStorage.setItem("harness-self-arranged", "kept");

    // Act
    harness = await startHarness();

    // Assert
    expect(window.localStorage.getItem("harness-self-arranged")).toBe("kept");
  });
});

/** ONE ACT READ BY SEVERAL CASES (`actOnce`). */
describe("an act read by several cases", () => {
  let acts = 0;
  const acted = actOnce(async () => {
    acts += 1;
    return startHarness();
  });
  let early: unknown;
  try {
    acted();
  } catch (err) {
    early = err;
  }

  it("hands a case the page the act left", () => {
    // Assert
    expect(acted().feedContainer()).not.toBeNull();
  });

  it("acts once however often it is read", () => {
    // Act
    const reads = [acted(), acted()];

    // Assert
    expect([reads[0] === reads[1], acts]).toEqual([true, 1]);
  });

  it("refuses to be read before it has run", () => {
    // Assert: read while the file was being collected.
    expect(String(early)).toContain("the act has not run");
  });
});

describe("an act that throws after booting its page", () => {
  it("stops the page and passes the act's error on", async () => {
    // Act
    const failed = runAct(async () => {
      await startHarness();
      throw new Error("the act broke");
    });

    // Assert: a stopped page gives the real clock back.
    await expect(failed).rejects.toThrow("the act broke");
    expect(vi.isFakeTimers()).toBe(false);
  });

  it("names both errors when stopping the page fails too", async () => {
    // Act
    const failed = runAct(async () => {
      const page = await startHarness();
      const stop = page.stop.bind(page);
      page.stop = async () => {
        await stop();
        throw new Error("the stop broke");
      };
      throw new Error("the act broke");
    });

    // Assert
    await expect(failed).rejects.toMatchObject({
      errors: [new Error("the act broke"), new Error("the stop broke")],
    });
  });
});
