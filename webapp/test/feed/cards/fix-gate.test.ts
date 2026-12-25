// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { FeedFixGateSchema, type FeedFixGate } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { MalformedView } from "../../../src/rpc/malformed.js";
import { attemptText, drawFixGatePanel } from "../../../src/feed/cards/fix-gate.js";
import { harness, mergeRow, rowContext } from "../harness.js";

type State = MessageInitShape<typeof FeedFixGateSchema>["state"];

/** A gate attempt in STATE, with one running suite. */
function gate(state: State): FeedFixGate {
  return create(FeedFixGateSchema, {
    head: { label: { text: "testing 2" }, attempt: 2, maxAttempts: 3 },
    state,
    output: { suites: [{ name: "go", state: { case: "running", value: { soFar: { case: "unreported", value: {} } } }, output: [] }] },
  });
}

/** Draw MSG against a scripted context. */
const draw = (msg: FeedFixGate): HTMLElement => drawFixGatePanel(msg, rowContext(harness().ctx, mergeRow("g1")));

describe("drawFixGatePanel", () => {
  it("spells an attempt as 'attempt N of M'", () => {
    expect(attemptText(1, 3)).toBe("attempt 1 of 3");
  });

  it.each<[string, State, string]>([
    ["running", { case: "live", value: { startedAtMs: 1n } }, "attempt 2 of 3"],
    ["passed", { case: "settled", value: { startedAtMs: 1n, endedAtMs: 2n, outcome: { case: "succeeded", value: {} } } }, "attempt 2 of 3"],
    [
      "failed, with the daemon's account",
      { case: "settled", value: { startedAtMs: 1n, endedAtMs: 2n, outcome: { case: "failed", value: { summary: "2 suites failed" } } } },
      "attempt 2 of 3 · 2 suites failed",
    ],
  ])("says which attempt it is while %s", (_name, state, want) => {
    expect(draw(gate(state)).querySelector(".fix-gate-attempt")?.textContent).toBe(want);
  });

  it("draws the run's suites under the attempt's line", () => {
    const el = draw(gate({ case: "live", value: { startedAtMs: 1n } }));
    expect([...el.children].map((c) => c.classList[0])).toEqual(["fix-gate-attempt", "merge-suites"]);
  });

  it.each<[string, (msg: FeedFixGate) => void]>([
    ["head", (msg) => (msg.head = undefined)],
    ["output", (msg) => (msg.output = undefined)],
  ])("refuses an attempt whose %s is unset", (_name, spoil) => {
    const msg = gate({ case: "live", value: { startedAtMs: 1n } });
    spoil(msg);
    expect(() => draw(msg)).toThrow(MalformedView);
  });
});
