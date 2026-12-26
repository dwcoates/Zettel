// @vitest-environment jsdom
// How much main-thread work each of a page's streams costs, one record per
// window. See src/stream-cost.ts.
import { afterEach, describe, expect, it, vi } from "vitest";

import { STREAM_COST_WINDOW_MS, createStreamCostMeter, regionNodes, type StreamCostEnv } from "../src/stream-cost.js";
import { captureLogRecords, forwardedRecord } from "./log-capture.js";

afterEach(() => {
  document.body.replaceChildren();
});

/** An environment on a hand-driven clock whose window timer the test fires. */
function env(): StreamCostEnv & { at: { ms: number }; fire(): void; armedMs: number | null; stopped: boolean } {
  const at = { ms: 1000 };
  let armed: (() => void) | null = null;
  const e = {
    at,
    armedMs: null as number | null,
    stopped: false,
    now: () => at.ms,
    every: (fn: () => void, ms: number) => {
      armed = fn;
      e.armedMs = ms;
      return () => {
        e.stopped = true;
      };
    },
    nodes: () => ({ page: 40, sidebar: 30, topbar: 4, feed: 5, footer: 1 }),
    lines: () => ({ measured: 2, stood: 7 }),
    presence: () => ({ shown: false }),
    fire: () => armed?.(),
  };
  return e;
}

describe("the stream cost meter", () => {
  it("states a window's totals per stream at info", async () => {
    // Arrange
    const capture = captureLogRecords();
    const e = env();
    const meter = createStreamCostMeter(e);
    meter.record("WatchWorkspaceRoster", 18);
    meter.record("WatchWorkspaceRoster", 22.04);
    meter.record("WatchFooter", 1.26);
    e.at.ms += STREAM_COST_WINDOW_MS;

    // Act
    e.fire();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.level.case).toBe("info");
    expect(record.context).toMatchObject({
      window_ms: STREAM_COST_WINDOW_MS,
      total_ms: 41.3,
      streams: {
        WatchWorkspaceRoster: { pushes: 2, ms: 40, max_ms: 22 },
        WatchFooter: { pushes: 1, ms: 1.3, max_ms: 1.3 },
      },
    });
  });

  it("states the DOM size of each component and whether the page is shown", async () => {
    // Arrange
    const capture = captureLogRecords();
    const e = env();
    const meter = createStreamCostMeter(e);
    meter.record("WatchFooter", 1);

    // Act
    meter.flush();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.context).toMatchObject({
      nodes: { page: 40, sidebar: 30, topbar: 4, feed: 5, footer: 1 },
      shown: false,
    });
  });

  it("states how many changed lines were measured and how many stood", async () => {
    // Arrange
    const capture = captureLogRecords();
    const meter = createStreamCostMeter(env());
    meter.record("WatchFeed", 1);

    // Act
    meter.flush();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.context?.lines).toEqual({ measured: 2, stood: 7 });
  });

  it("leaves the changed lines of a window it says nothing about to the next record", () => {
    // Arrange -- the first window always speaks; the second carried nothing.
    const lines = vi.fn(() => ({ measured: 0, stood: 0 }));
    const meter = createStreamCostMeter({ ...env(), lines });
    meter.flush();
    lines.mockClear();

    // Act
    meter.flush();

    // Assert
    expect(lines).not.toHaveBeenCalled();
  });

  it("states its first window even when nothing arrived", async () => {
    // Arrange
    const capture = captureLogRecords();
    const meter = createStreamCostMeter(env());

    // Act
    meter.flush();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.context).toMatchObject({ total_ms: 0, streams: {} });
  });

  it("says nothing for a later window in which nothing arrived", async () => {
    // Arrange
    const capture = captureLogRecords();
    const meter = createStreamCostMeter(env());
    meter.flush();
    capture.logger.flush();
    await Promise.resolve();
    capture.sent.length = 0;

    // Act
    meter.flush();

    // Assert
    capture.logger.flush();
    await Promise.resolve();
    expect(capture.sent.map((r) => r.operation)).not.toContain("page.stream-cost");
  });

  it("starts each window from nothing", async () => {
    // Arrange
    const capture = captureLogRecords();
    const meter = createStreamCostMeter(env());
    meter.record("WatchFooter", 5);
    meter.flush();
    capture.logger.flush();
    await Promise.resolve();
    capture.sent.length = 0;
    meter.record("WatchTopbar", 2);

    // Act
    meter.flush();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.context?.["streams"]).toEqual({ WatchTopbar: { pushes: 1, superseded: 0, ms: 2, max_ms: 2 } });
  });

  it("counts a superseded push among the pushes, and costs it nothing", async () => {
    // Arrange
    const capture = captureLogRecords();
    const meter = createStreamCostMeter(env());
    meter.superseded("WatchFeed");
    meter.superseded("WatchFeed");
    meter.record("WatchFeed", 4);

    // Act
    meter.flush();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.context?.["streams"]).toEqual({ WatchFeed: { pushes: 3, superseded: 2, ms: 4, max_ms: 4 } });
  });

  it("says what the window's slowest push was, asking no other what it was", async () => {
    // Arrange
    const capture = captureLogRecords();
    const meter = createStreamCostMeter(env());
    const quicker = vi.fn(() => ({ kind: "separation", bytes: 9 }));
    meter.record("WatchFeed", 2, () => ({ kind: "userPrompt", bytes: 40 }));
    meter.record("WatchFeed", 12, () => ({ kind: "activity.response", bytes: 19_000 }));
    meter.record("WatchFeed", 3, quicker);

    // Act
    meter.flush();

    // Assert
    const record = await forwardedRecord(capture, "page.stream-cost");
    expect(record.context?.["streams"]).toEqual({
      WatchFeed: { pushes: 3, superseded: 0, ms: 17, max_ms: 12, slowest: { kind: "activity.response", bytes: 19_000 } },
    });
    expect(quicker).not.toHaveBeenCalled();
  });

  it("arms one window timer of the window's length", () => {
    // Arrange
    const e = env();

    // Act
    createStreamCostMeter(e);

    // Assert
    expect(e.armedMs).toBe(STREAM_COST_WINDOW_MS);
  });

  it("stops its window timer when disposed", () => {
    // Arrange
    const e = env();
    const meter = createStreamCostMeter(e);

    // Act
    meter.dispose();

    // Assert
    expect(e.stopped).toBe(true);
  });
});

describe("regionNodes", () => {
  it("counts the elements in each component's region and in the page", () => {
    // Arrange
    document.body.innerHTML =
      '<nav id="ws-sidebar"><div><span></span></div></nav><header id="topbar"><b></b></header>' +
      '<div id="feed-scroll"><main id="feed"></main></div>';

    // Act
    const counts = regionNodes(document);

    // Assert
    expect(counts).toMatchObject({ sidebar: 2, topbar: 1, feed: 1, footer: 0 });
    expect(counts["page"]).toBe(document.getElementsByTagName("*").length);
  });
});
