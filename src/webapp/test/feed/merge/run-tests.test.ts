// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import {
  ReadMergeTestsRunTestsResponseSchema,
  type ReadMergeTestsRunTestsResponse,
} from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_tests_run_tests_pb";
import { FeedMergeTestLogTokenSchema } from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import { createRunTests, NO_FAILURE_OUTPUT, RUN_TESTS_UNRECORDED } from "../../../src/feed/merge/run-tests.js";
import { harness } from "../harness.js";
import { settle } from "../../settled.js";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
  document.body.innerHTML = "";
});

const failedTest = (id: string, shown: object) => ({ id, name: id, wallMs: 1_000n, outcome: { case: "failed" as const, value: { shown } } });

/** An answer at REVISION: suite "unit" with TESTS and FAILED_UNITS. */
function answer(tests: object[], revision = 1n, failedUnits: object[] = []): ReadMergeTestsRunTestsResponse {
  return create(ReadMergeTestsRunTestsResponseSchema, {
    result: {
      case: "success",
      value: {
        revision,
        suites: [
          {
            name: "unit",
            standing: { case: "failed", value: {} },
            counts: { passed: 1, failed: 1, total: 2 },
            wallMs: 2_000n,
            tests,
            failedUnits,
          },
        ],
      },
    },
  } as never);
}

const PASSED = { id: "ok", name: "ok", wallMs: 500n, outcome: { case: "passed", value: {} } };

/** A run panel's host holding suite "unit", read over SCRIPT. */
async function drawn(script: () => ReadMergeTestsRunTestsResponse) {
  const h = harness({ readMergeTestsRunTests: script });
  const host = document.createElement("div");
  host.innerHTML = '<div class="merge-suites"><div class="merge-suite" data-suite="unit"><div class="merge-suite-head">unit</div></div></div>';
  document.body.append(host);
  const tests = createRunTests(host, h.ctx);
  const token = create(FeedMergeTestLogTokenSchema, { value: "tok" });
  tests.offer(token);
  await settle();
  const click = (selector: string) => host.querySelector<HTMLElement>(selector)?.click();
  const text = (selector: string) => [...host.querySelectorAll(selector)].map((el) => el.textContent);
  return { h, host, tests, token, click, text };
}

describe("a run's tests", () => {
  it("reads them as the run is drawn, naming the run's log", async () => {
    const d = await drawn(() => answer([PASSED]));
    expect(d.h.calls.readMergeTestsRunTests.map((r) => [r.workspace?.id, r.log?.value])).toEqual([["ws-1", "tok"]]);
  });

  it("takes each suite's counts and time from the tests read", async () => {
    const d = await drawn(() => answer([PASSED]));
    expect([d.host.querySelector(".merge-suite-head > .merge-suite-counts") !== null, d.text(".merge-suite-time")]).toEqual([true, ["2s"]]);
  });

  it("opens a suite into its tests under a path", async () => {
    const d = await drawn(() => answer([PASSED]));
    d.click(".merge-suite-head");
    expect([d.text(".merge-test-name"), d.text(".merge-path > *"), d.host.classList.contains("is-drilled")]).toEqual([
      ["ok"],
      ["< back", "running", "unit"],
      true,
    ]);
  });

  it.each([
    ["its own output", { case: "own", value: { text: "boom" } }, ["boom"], []],
    [
      "its own output with what was left out",
      { case: "own", value: { text: "boom", omittedBytes: 7n } },
      ["boom"],
      ["7 bytes of this output were left out."],
    ],
    [
      "its unit's output, labeled as the unit's",
      { case: "unit", value: { unitId: "go:x", text: "unit log" } },
      ["unit log"],
      ["This test printed nothing of its own. Output of its unit go:x:"],
    ],
    ["that nothing was recorded", { case: "none", value: {} }, [], [NO_FAILURE_OUTPUT]],
  ])("opens a failed test into %s", async (_name, shown, outputs, notes) => {
    const d = await drawn(() => answer([failedTest("bad", shown)]));
    d.click(".merge-suite-head");
    d.click(".merge-test-row");
    expect([d.text(".merge-test-output"), d.text(".merge-drill > .merge-note")]).toEqual([outputs, notes]);
  });

  it("shows the output of a unit that named no failed test", async () => {
    const d = await drawn(() => answer([PASSED], 1n, [{ unitId: "go:y", text: "panic" }]));
    d.click(".merge-suite-head");
    expect(d.text(".merge-test-output")).toEqual(["panic"]);
  });

  it("steps back from a test to its suite's tests, and from them to the suite list", async () => {
    const d = await drawn(() => answer([PASSED]));
    d.click(".merge-suite-head");
    d.click(".merge-test-row");
    d.click(".merge-path-back");
    const atSuite = d.text(".merge-test-name");
    d.click(".merge-path-back");
    expect([atSuite, d.host.querySelector(".merge-drill"), d.host.classList.contains("is-drilled")]).toEqual([["ok"], null, false]);
  });

  it("restores the suite list where the reader left it", async () => {
    const d = await drawn(() => answer([PASSED]));
    d.host.scrollTop = 40;
    d.click(".merge-suite-head");
    d.host.scrollTop = 0;
    d.click(".merge-path-back");
    expect(d.host.scrollTop).toBe(40);
  });

  it("keeps the reader's depth when the run's panel is drawn again", async () => {
    const d = await drawn(() => answer([PASSED]));
    d.click(".merge-suite-head");
    const again = document.createElement("div");
    again.innerHTML = '<div class="merge-suites"></div>';
    createRunTests(again, d.h.ctx).offer(d.token);
    await settle();
    expect([...again.querySelectorAll(".merge-test-name")].map((el) => el.textContent)).toEqual(["ok"]);
  });

  it("reads again on a push, and keeps the newer answer", async () => {
    const answers = [answer([PASSED], 5n), answer([], 4n)];
    const d = await drawn(() => answers.shift() ?? answer([], 0n));
    d.click(".merge-suite-head");
    d.tests.offer(d.token);
    await settle();
    expect([d.h.calls.readMergeTestsRunTests.length, d.text(".merge-test-name")]).toEqual([2, ["ok"]]);
  });

  it("says a run that wrote no results has none to show, filing nothing", async () => {
    const d = await drawn(() =>
      create(ReadMergeTestsRunTestsResponseSchema, { result: { case: "error", value: { cause: { case: "noResults", value: {} } } } }),
    );
    d.click(".merge-suite-head");
    expect([d.text(".merge-drill > .merge-note"), d.h.sink.reported]).toEqual([[RUN_TESTS_UNRECORDED], []]);
  });

  it("files any other refusal on the chip", async () => {
    const d = await drawn(() =>
      create(ReadMergeTestsRunTestsResponseSchema, {
        result: { case: "error", value: { cause: { case: "unknownMergeTestLog", value: {} } } },
      }),
    );
    expect(d.h.sink.reported.length).toBe(1);
  });
});
