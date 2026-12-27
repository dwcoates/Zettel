// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ReadMergeTestsRunOutputResponseSchema } from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_tests_run_output_pb";
import type { ReadMergeTestsRunOutputResponse } from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_tests_run_output_pb";
import type { FailureKind } from "../../../../../proto/gen/ts/frontend/v1/failure_pb";
import { readMergeTab, type MergeTab } from "../../../src/feed/merge/tab-strip.js";
import { mergeTabPanel } from "../../../src/feed/merge/tab-panels.js";
import { READ_RUN_OUTPUT_REQUEST, RUN_OUTPUT_UNREAD } from "../../../src/feed/merge/stored-output.js";
import { captureLogRecords, forwardedRecord } from "../../log-capture.js";
import { harness, mergeRow, rowContext, type FeedScript } from "../harness.js";
import { FakeSubfeed, tabRow } from "./fixtures.js";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
  document.body.innerHTML = "";
});

const STORED = { outputStored: {} };
const FAILED_UNIT = { name: "unit", state: { case: "failed", value: {} } };
const PASSED_E2E = { name: "e2e", state: { case: "passed", value: {} } };
const LIVE_UNIT = { name: "unit", state: { case: "running", value: { soFar: { case: "unreported", value: {} } } } };

/** The run tab at row "t-run", STATE, drawing SUITES; a settled one ended at ENDED_AT_MS. */
function runTab(state: "live" | "settled", suites: readonly object[], endedAtMs?: bigint): MergeTab {
  const row = tabRow("t-run", { kind: "testsRun", state, outcome: "failed", endedAtMs, parent: "t-tests", payload: { output: { suites } } });
  if (row.row.case !== "mergeTab") throw new Error("fixture is not a tab");
  return readMergeTab(row, row.row.value);
}

/** An answer holding SUITES' output, by name. */
function answer(suites: Readonly<Record<string, readonly { text: string; paintClass: string }[]>>): ReadMergeTestsRunOutputResponse {
  return create(ReadMergeTestsRunOutputResponseSchema, {
    result: {
      case: "success",
      value: { output: { suites: Object.entries(suites).map(([suiteName, spans]) => ({ suiteName, spans: [...spans] })) } },
    },
  });
}

/**
 * A run's panel drawn from TAB in a sub-feed bubble, over SCRIPT. `settled`
 * resolves once every read made so far was answered and drawn.
 */
function drawRun(tab: MergeTab, script: FeedScript) {
  const h = harness(script);
  const reported: FailureKind[] = [];
  vi.spyOn(h.sink, "report").mockImplementation((kind) => {
    reported.push(kind);
  });
  const panel = mergeTabPanel(tab, new FakeSubfeed([tab.row]), rowContext(h.ctx, mergeRow("m1")));
  const bubble = document.createElement("div");
  bubble.className = "tool-card bubble-fold";
  bubble.append(...panel.nodes);
  document.body.append(bubble);
  const suite = (name: string): Element | null => bubble.querySelector(`[data-suite="${name}"]`);
  const outputs = (): (string | null)[] => [...bubble.querySelectorAll(".merge-suite-output")].map((el) => el.textContent);
  return { h, panel, bubble, reported, suite, outputs, settled: () => vi.advanceTimersByTimeAsync(0) };
}

describe("a settled run's stored output", () => {
  it("is asked for by the run's row in this page's workspace", async () => {
    // Arrange
    const script = { readMergeTestsRunOutput: () => answer({ unit: [{ text: "FAIL a", paintClass: "" }] }) };
    // Act
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]), script);
    await d.settled();
    // Assert
    expect(d.h.calls.readMergeTestsRunOutput.map((req) => [req.workspace?.id, req.row?.value])).toEqual([["ws-1", "t-run"]]);
  });

  it("fills each suite's own box with its spans", async () => {
    // Arrange
    const script = {
      readMergeTestsRunOutput: () =>
        answer({ e2e: [{ text: "ok", paintClass: "" }], unit: [{ text: "FAIL ", paintClass: "" }, { text: "a", paintClass: "" }] }),
    };
    // Act
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, ...STORED }, { ...PASSED_E2E, ...STORED }]), script);
    await d.settled();
    // Assert
    expect([
      d.suite("unit")?.querySelector("pre.merge-suite-output")?.children.length,
      d.suite("unit")?.querySelector("pre.merge-suite-output")?.textContent,
      d.suite("e2e")?.querySelector("pre.merge-suite-output")?.textContent,
    ]).toEqual([2, "FAIL a", "ok"]);
  });

  it("draws no box while the answer is on its way", async () => {
    // Arrange
    const script = { readMergeTestsRunOutput: () => new Promise<ReadMergeTestsRunOutputResponse>(() => {}) };
    // Act
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]), script);
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.outputs()]).toEqual([1, []]);
  });

  it("is not asked for when no suite says it has some", async () => {
    // Arrange + Act
    const d = drawRun(runTab("settled", [FAILED_UNIT]), {});
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.outputs()]).toEqual([0, []]);
  });

  it("leaves a suite that has none without a box", async () => {
    // Arrange
    const script = { readMergeTestsRunOutput: () => answer({ unit: [{ text: "FAIL a", paintClass: "" }] }) };
    // Act
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, ...STORED }, PASSED_E2E]), script);
    await d.settled();
    // Assert
    expect([d.outputs(), d.suite("e2e")?.querySelector(".merge-suite-output")]).toEqual([["FAIL a"], null]);
  });

  it("is asked for when the run settles under its open tab", async () => {
    // Arrange
    const d = drawRun(runTab("live", [LIVE_UNIT]), {
      readMergeTestsRunOutput: () => answer({ unit: [{ text: "FAIL a", paintClass: "" }] }),
    });
    const before = d.h.calls.readMergeTestsRunOutput.length;
    // Act
    d.panel.update(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]));
    await d.settled();
    // Assert
    expect([before, d.outputs()]).toEqual([0, ["FAIL a"]]);
  });

  it("stands, asked for once, when a push restates the run", async () => {
    // Arrange
    const settled = runTab("settled", [{ ...FAILED_UNIT, ...STORED }]);
    const d = drawRun(settled, { readMergeTestsRunOutput: () => answer({ unit: [{ text: "FAIL a", paintClass: "" }] }) });
    await d.settled();
    const box = d.suite("unit")?.querySelector(".merge-suite-output");
    // Act
    d.panel.update(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]));
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.suite("unit")?.querySelector(".merge-suite-output") === box]).toEqual([1, true]);
  });

  it("draws a row an earlier build stored with its output inline, asking for nothing", async () => {
    // Arrange + Act
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, output: [{ text: "FAIL old", paintClass: "" }] }]), {});
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.outputs()]).toEqual([0, ["FAIL old"]]);
  });
});

describe("a run that settles more than once", () => {
  const first = () => runTab("settled", [{ ...FAILED_UNIT, ...STORED }], 5_000n);
  const second = () => runTab("settled", [{ ...FAILED_UNIT, ...STORED }], 9_000n);
  const live = () => runTab("live", [LIVE_UNIT]);
  const said = (text: string) => answer({ unit: [{ text, paintClass: "" }] });
  const unreachable = (): never => {
    throw new ConnectError("connection refused", Code.Unavailable);
  };
  /** Answers the reads in order, each with the next of ANSWERS. */
  const inOrder = (...answers: readonly (() => ReadMergeTestsRunOutputResponse | Promise<ReadMergeTestsRunOutputResponse>)[]) => {
    let reads = 0;
    return { readMergeTestsRunOutput: () => (answers[reads++] ?? unreachable)() };
  };
  /** An answer that arrives when it is told to. */
  function onItsWay() {
    let arrive: (response: ReadMergeTestsRunOutputResponse) => void = () => {};
    const response = new Promise<ReadMergeTestsRunOutputResponse>((resolve) => {
      arrive = resolve;
    });
    return { answer: () => response, arrive: (response_: ReadMergeTestsRunOutputResponse) => arrive(response_) };
  }

  it("draws the output of its next settling after it went live again", async () => {
    // Arrange
    const d = drawRun(first(), inOrder(() => said("FAIL first"), () => said("FAIL second")));
    await d.settled();
    d.panel.update(live());
    const whileLive = d.outputs();
    // Act
    d.panel.update(second());
    await d.settled();
    // Assert
    expect([whileLive, d.outputs()]).toEqual([[], ["FAIL second"]]);
  });

  it("draws the new output when one push brings the next settling", async () => {
    // Arrange
    const d = drawRun(first(), inOrder(() => said("FAIL first"), () => said("FAIL second")));
    await d.settled();
    // Act
    d.panel.update(second());
    await d.settled();
    // Assert
    expect(d.outputs()).toEqual(["FAIL second"]);
  });

  it("draws no earlier output while the next settling's is on its way", async () => {
    // Arrange
    const read = onItsWay();
    const d = drawRun(first(), inOrder(() => said("FAIL first"), read.answer));
    await d.settled();
    const before = d.outputs();
    // Act
    d.panel.update(second());
    await d.settled();
    // Assert
    expect([before, d.outputs()]).toEqual([["FAIL first"], []]);
  });

  const INLINE = { ...FAILED_UNIT, output: [{ text: "FAIL inline", paintClass: "" }] };

  it("keeps the output its row carried, asking for nothing, when a push marks the same settling", async () => {
    // Arrange
    const d = drawRun(runTab("settled", [INLINE], 5_000n), inOrder());
    const box = d.suite("unit")?.querySelector(".merge-suite-output");
    // Act
    d.panel.update(first());
    d.panel.update(first());
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.outputs(), d.suite("unit")?.querySelector(".merge-suite-output") === box]).toEqual([
      0,
      ["FAIL inline"],
      true,
    ]);
  });

  it.each<[string, () => MergeTab]>([
    ["ended at another time", second],
    ["has output in other suites", () => runTab("settled", [FAILED_UNIT, { ...PASSED_E2E, ...STORED }], 5_000n)],
  ])("asks for a marked settling that %s than the one its row carried", async (_why, next) => {
    // Arrange
    const d = drawRun(runTab("settled", [INLINE], 5_000n), {});
    // Act
    d.panel.update(next());
    // Assert
    await d.settled();
    expect(d.h.calls.readMergeTestsRunOutput.length).toBe(1);
  });

  it("asks once the run it drew from its row went live between", async () => {
    // Arrange
    const d = drawRun(runTab("settled", [INLINE], 5_000n), inOrder(() => said("FAIL stored")));
    d.panel.update(live());
    // Act
    d.panel.update(first());
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.outputs()]).toEqual([1, ["FAIL stored"]]);
  });

  it("asks again when the suites that have output changed", async () => {
    // Arrange
    const d = drawRun(
      first(),
      inOrder(() => said("FAIL first"), () => answer({ unit: [{ text: "FAIL first", paintClass: "" }], e2e: [{ text: "ok", paintClass: "" }] })),
    );
    await d.settled();
    // Act
    d.panel.update(runTab("settled", [{ ...FAILED_UNIT, ...STORED }, { ...PASSED_E2E, ...STORED }], 5_000n));
    await d.settled();
    // Assert
    expect(d.outputs()).toEqual(["FAIL first", "ok"]);
  });

  it("drops an answer that arrives once the run is live again", async () => {
    // Arrange
    const read = onItsWay();
    const d = drawRun(first(), inOrder(read.answer));
    await d.settled();
    d.panel.update(live());
    // Act
    read.arrive(said("FAIL first"));
    await d.settled();
    // Assert
    expect([d.outputs(), d.bubble.querySelector(".merge-output-unread"), d.reported]).toEqual([[], null, []]);
  });

  it("keeps the next settling's output when the earlier answer arrives after it", async () => {
    // Arrange
    const read = onItsWay();
    const d = drawRun(first(), inOrder(read.answer, () => said("FAIL second")));
    await d.settled();
    d.panel.update(second());
    await d.settled();
    // Act
    read.arrive(said("FAIL first"));
    await d.settled();
    // Assert
    expect(d.outputs()).toEqual(["FAIL second"]);
  });

  it("logs the answer it dropped, with the run's row", async () => {
    // Arrange
    const capture = captureLogRecords("debug");
    const read = onItsWay();
    const d = drawRun(first(), inOrder(read.answer));
    await d.settled();
    d.panel.update(live());
    // Act
    read.arrive(said("FAIL first"));
    await d.settled();
    // Assert
    const record = await forwardedRecord(capture, "feed.merge-run-output-dropped");
    expect(record.context?.row).toBe("t-run");
  });

  it("takes the note of a failed read down when it goes live again", async () => {
    // Arrange
    const d = drawRun(first(), inOrder(unreachable));
    await d.settled();
    const before = d.bubble.querySelectorAll(".merge-output-unread").length;
    // Act
    d.panel.update(live());
    // Assert
    expect([before, d.bubble.querySelectorAll(".merge-output-unread").length]).toEqual([1, 0]);
  });

  it("draws no earlier output under a settling whose own could not be read", async () => {
    // Arrange
    const d = drawRun(first(), inOrder(() => said("FAIL first"), unreachable));
    await d.settled();
    // Act
    d.panel.update(second());
    await d.settled();
    // Assert
    expect([d.outputs(), d.bubble.querySelector(".merge-output-unread")?.textContent]).toEqual([[], RUN_OUTPUT_UNREAD]);
  });
});

describe("where a run's stored output leaves the reader", () => {
  /** Make the run's view a laid-out 300px box whose content is 1000px, 5000 once a box is filled. */
  function layOutRun(): HTMLElement {
    const view = document.querySelector<HTMLElement>(".merge-run");
    if (view === null) throw new Error("no run");
    view.getClientRects = () => [{}] as unknown as DOMRectList;
    view.style.overflowY = "auto";
    Object.defineProperty(view, "clientHeight", { value: 300 });
    Object.defineProperty(view, "scrollHeight", {
      get: () => (view.querySelector(".merge-suite-output") === null ? 1000 : 5000),
    });
    return view;
  }
  const script = { readMergeTestsRunOutput: () => answer({ unit: [{ text: "FAIL a", paintClass: "" }] }) };

  it("shows its newest page when it finishes the tab's opening", async () => {
    // Arrange
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]), script);
    const view = layOutRun();
    d.panel.opened?.();
    // Act
    await d.settled();
    // Assert
    expect(view.scrollTop).toBe(4700);
  });

  it("moves nothing when a push brought it", async () => {
    // Arrange
    const d = drawRun(runTab("live", [LIVE_UNIT]), script);
    const view = layOutRun();
    d.panel.opened?.();
    // Act
    d.panel.update(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]));
    await d.settled();
    // Assert
    expect([d.outputs(), view.scrollTop]).toEqual([["FAIL a"], 700]);
  });

  it("moves nothing in a panel nobody opened", async () => {
    // Arrange
    const d = drawRun(runTab("settled", [{ ...FAILED_UNIT, ...STORED }]), script);
    const view = layOutRun();
    // Act
    await d.settled();
    // Assert
    expect([d.outputs(), view.scrollTop]).toEqual([["FAIL a"], 0]);
  });
});

describe("a run's stored output that could not be read", () => {
  const settled = () => runTab("settled", [{ ...FAILED_UNIT, ...STORED }, PASSED_E2E]);

  it.each<[string, FeedScript["readMergeTestsRunOutput"], string]>([
    [
      "the daemon refused",
      (req) =>
        create(ReadMergeTestsRunOutputResponseSchema, {
          result: { case: "error", value: { cause: { case: "noStoredOutput", value: { row: req.row } } } },
        }),
      "controlPlaneFailed",
    ],
    [
      "the daemon was unreachable",
      () => {
        throw new ConnectError("connection refused", Code.Unavailable);
      },
      "controlPlaneFailed",
    ],
    ["the answer leaves out a suite that has some", () => answer({}), "frameUndecodable"],
    [
      "the answer names a suite that has none",
      () => answer({ unit: [{ text: "x", paintClass: "" }], e2e: [{ text: "y", paintClass: "" }] }),
      "frameUndecodable",
    ],
    ["the answer gives a suite no spans", () => answer({ unit: [] }), "frameUndecodable"],
  ])("says so under the suites and on the chip, with no box, when %s", async (_why, readMergeTestsRunOutput, filed) => {
    // Arrange + Act
    const d = drawRun(settled(), { readMergeTestsRunOutput });
    await d.settled();
    // Assert
    expect([
      d.bubble.querySelector(".merge-suites + .merge-output-unread")?.textContent,
      d.outputs(),
      d.reported.map((kind) => kind.kind.case),
    ]).toEqual([RUN_OUTPUT_UNREAD, [], [filed]]);
  });

  it("logs the daemon's refusal at error with its arm and the run's row", async () => {
    // Arrange
    const capture = captureLogRecords();
    // Act
    const d = drawRun(settled(), {
      readMergeTestsRunOutput: (req) =>
        create(ReadMergeTestsRunOutputResponseSchema, {
          result: { case: "error", value: { cause: { case: "noStoredOutput", value: { row: req.row } } } },
        }),
    });
    await d.settled();
    // Assert
    const record = await forwardedRecord(capture, "feed.merge-run-output-refused");
    expect([record.level.case, record.context?.arm, record.context?.row]).toEqual(["error", "noStoredOutput", "t-run"]);
  });

  it("files the chip under what the reader asked for", async () => {
    // Arrange + Act
    const d = drawRun(settled(), {
      readMergeTestsRunOutput: () => {
        throw new ConnectError("connection refused", Code.Unavailable);
      },
    });
    await d.settled();
    // Assert
    const kind = d.reported[0]?.kind;
    expect(kind?.case === "controlPlaneFailed" ? kind.value.what : kind?.case).toBe(READ_RUN_OUTPUT_REQUEST);
  });
});

describe("a click on the run's own tab", () => {
  const settled = () => runTab("settled", [{ ...FAILED_UNIT, ...STORED }]);
  const good = () => answer({ unit: [{ text: "FAIL a", paintClass: "" }] });
  const unreachable = (): never => {
    throw new ConnectError("connection refused", Code.Unavailable);
  };
  const click = (d: ReturnType<typeof drawRun>): void => d.panel.reselect?.(document.createElement("button"));
  const notes = (d: ReturnType<typeof drawRun>): number => d.bubble.querySelectorAll(".merge-output-unread").length;

  it("asks again after a failed read, draws the output and takes the note down", async () => {
    // Arrange
    let reads = 0;
    const d = drawRun(settled(), { readMergeTestsRunOutput: () => (++reads === 1 ? unreachable() : good()) });
    await d.settled();
    const before = notes(d);
    // Act
    click(d);
    await d.settled();
    // Assert
    expect([before, reads, d.outputs(), notes(d)]).toEqual([1, 2, ["FAIL a"], 0]);
  });

  it("says so once when the read fails again", async () => {
    // Arrange
    const d = drawRun(settled(), { readMergeTestsRunOutput: unreachable });
    await d.settled();
    // Act
    click(d);
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, notes(d), d.outputs()]).toEqual([2, 1, []]);
  });

  it("asks nothing once the output is drawn", async () => {
    // Arrange
    const d = drawRun(settled(), { readMergeTestsRunOutput: good });
    await d.settled();
    // Act
    click(d);
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, d.outputs()]).toEqual([1, ["FAIL a"]]);
  });

  it("asks nothing while a read is on its way", async () => {
    // Arrange
    const d = drawRun(settled(), { readMergeTestsRunOutput: () => new Promise<ReadMergeTestsRunOutputResponse>(() => {}) });
    await d.settled();
    // Act
    click(d);
    await d.settled();
    // Assert
    expect(d.h.calls.readMergeTestsRunOutput.length).toBe(1);
  });

  it("is the only thing that asks again: a push after a failed read does not", async () => {
    // Arrange
    const d = drawRun(settled(), { readMergeTestsRunOutput: unreachable });
    await d.settled();
    // Act
    d.panel.update(settled());
    await d.settled();
    // Assert
    expect([d.h.calls.readMergeTestsRunOutput.length, notes(d)]).toEqual([1, 1]);
  });
});
