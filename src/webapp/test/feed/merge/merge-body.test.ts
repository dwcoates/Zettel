// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { FeedBreadcrumbSchema, type FeedRow } from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import {
  NO_STEP_DETAIL,
  UNPLACED_ROWS,
  UNRECORDED_TABS,
  mergeBubbleBody,
} from "../../../src/feed/merge/merge-body.js";
import { harness, mergeRow, rowContext } from "../harness.js";
import { createTicker } from "../../../src/clock.js";
import { tick } from "../../../src/feed/ticking.js";
import { ReadMergeCommitFilesResponseSchema } from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_commit_files_pb";
import { FIXTURE_SHORT_SHA, FakeSubfeed, childRow, id, tabRow } from "./fixtures.js";
import { headRow, ofStep, record, type RecordTabSpec } from "./record-fixtures.js";
import { MalformedView } from "../../../src/rpc/malformed.js";
import { InterruptResponseSchema } from "../../../../../proto/gen/ts/zettel/v1/endpoint_interrupt_pb";
import { settle } from "../../settled.js";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

/** A tests tab holding one run whose output carries PAYLOAD. */
function testsWithRun(
  output: Record<string, unknown>,
  run: { state: "live" | "settled"; outcome?: "succeeded" | "failed" } = { state: "live" },
) {
  return [
    tabRow("t-tests", { kind: "tests", state: "live" }),
    tabRow("t-run", { kind: "testsRun", ...run, parent: "t-tests", payload: { output } }),
  ];
}

/** A failed run, and the fixing-tests tab holding the attempt FIXING that followed it, and the rows given. */
function fixingRun(fixing: Parameters<typeof tabRow>[1], ...rows: ReturnType<typeof childRow>[]) {
  return [
    ...testsWithRun({ suites: [] }, { state: "settled", outcome: "failed" }),
    tabRow("t-fixing", { kind: "fixingTests", state: fixing.state === "settled" ? "settled" : "live" }),
    tabRow("t-fix", { ...fixing, parent: "t-fixing" }),
    ...rows,
  ];
}

/** A rebasing tab whose commit conflicted, and the resolving-conflicts tab holding its resolution in STATE. */
function conflictResolution(state: "live" | "waitingOnUser" | "settled") {
  return [
    tabRow("t-rebase", { kind: "rebasing", state: "live" }),
    tabRow("c1", { kind: "rebaseCommit", state: "live", parent: "t-rebase" }),
    tabRow("t-conflicts", { kind: "resolvingConflicts", state: state === "settled" ? "settled" : "live" }),
    tabRow("cr1", {
      kind: "conflictResolution",
      state,
      ...(state === "settled" ? { outcome: "succeeded" as const } : {}),
      parent: "t-conflicts",
      payload: { files: [{ path: "a.go" }] },
    }),
  ];
}

/** A record of one testing tab whose one step is "s1". */
const ONE_STEP: RecordTabSpec[] = [{ kind: "testing", steps: [{ id: "s1", kind: "testRun", label: "running" }] }];

/** ROWS with every tab row naming step "s1". */
function shown(rows: readonly FeedRow[]): FeedRow[] {
  return rows.map((row) => (row.row.case === "mergeTab" && row.row.value.stepId === "" ? ofStep(row, "s1") : row));
}

/** A sub-feed of ROWS, every tab row the detail of step "s1". */
function feed(...rows: FeedRow[]): FakeSubfeed {
  return new FakeSubfeed(shown(rows));
}

/** Mount the body over VIEW under a head row that can be pushed again. */
function mount(view: FakeSubfeed, head: FeedRow = headRow(record(ONE_STEP)), h = harness()) {
  const host = document.createElement("div");
  let row = head;
  const listeners = new Set<() => void>();
  const rc = {
    ...rowContext(h.ctx, head),
    bubbleRow: {
      row: () => row,
      subscribe: (fn: () => void) => {
        listeners.add(fn);
        return () => listeners.delete(fn);
      },
      own: { $typeName: "workspace.v1.WorkspaceRef" as const, id: "mine", dir: "/w/mine" },
    },
  };
  const handle = mergeBubbleBody(host, view, rc);
  const pushHead = (next: FeedRow): void => {
    row = next;
    for (const fn of listeners) fn();
  };
  return { host, h, pushHead, listeners, dispose: () => handle.dispose() };
}

/** The words of the buttons the strip SELECTOR drew. */
function words(host: HTMLElement, selector: string): string[] {
  return [...host.querySelectorAll(`${selector} > .merge-tab > .merge-tab-label`)].map((e) => e.textContent ?? "");
}

const TOP = ".merge-strip:not(.is-nested)";
const SUB = ".merge-strip.is-nested";

/** Click the button of strip SELECTOR reading WORD. */
function click(host: HTMLElement, selector: string, word: string): void {
  const button = [...host.querySelectorAll<HTMLElement>(`${selector} > .merge-tab`)].find(
    (e) => (e.querySelector(":scope > .merge-tab-label")?.textContent ?? e.textContent) === word,
  );
  if (button === undefined) throw new Error(`no ${word} button`);
  button.click();
}

/** The selected button's words in strip SELECTOR. */
function selected(host: HTMLElement, selector: string): string | null {
  return host.querySelector(`${selector} > .is-active > .merge-tab-label`)?.textContent ?? null;
}

/** The rows drawn in the shown step's panel. */
function panelRows(host: HTMLElement): (string | null)[] {
  return [...host.querySelectorAll(".merge-tab-panel [data-feed-row]")].map((e) => e.getAttribute("data-feed-row"));
}

/** A finished updating tab and a testing tab of a passed run and a live one. */
const TWO_TABS: RecordTabSpec[] = [
  { kind: "updating", span: "passed", steps: [{ id: "u1", kind: "rebasing", label: "rebasing", span: "passed" }] },
  {
    kind: "testing",
    steps: [
      { id: "s1", kind: "testRun", label: "running", span: "failed" },
      { id: "s2", kind: "fixing", label: "fixing" },
    ],
  },
];

/** One hook row per step of TWO_TABS, each holding one agent row. */
function twoTabRows(): FeedRow[] {
  return ["u1", "s1", "s2"].flatMap((step) => [
    ofStep(tabRow(`t-${step}`, { kind: "hookPrompt", state: "live" }), step),
    childRow(`r-${step}`, `t-${step}`),
  ]);
}

/** COUNT finished tabs named tab1..tabCOUNT. */
const manyTabs = (count: number): RecordTabSpec[] =>
  Array.from({ length: count }, (_, i) => ({
    kind: i % 2 === 0 ? ("updating" as const) : ("testing" as const),
    steps: [{ id: `n${i + 1}`, kind: "rebasing" as const }],
  }));

describe("the tabs are the record's", () => {
  it("draws one top tab per record tab, oldest first", () => {
    const { host } = mount(feed(), headRow(record(TWO_TABS)));
    expect(words(host, TOP)).toEqual(["updating", "testing"]);
  });

  it("draws the current tab's steps as subtabs", () => {
    const { host } = mount(feed(), headRow(record(TWO_TABS)));
    expect(words(host, SUB)).toEqual(["running", "fixing"]);
  });

  it("draws no subtab row for a tab of one step", () => {
    const { host } = mount(feed(), headRow(record(ONE_STEP)));
    expect(host.querySelector<HTMLElement>(SUB)?.hidden).toBe(true);
  });

  it("marks a finished tab by its span", () => {
    const { host } = mount(feed(), headRow(record(TWO_TABS)));
    expect(host.querySelector(`${TOP} [data-merge-tab="updating"]`)?.getAttribute("data-tab-outcome")).toBe("succeeded");
  });

  it("holds the live tab's glyph while the merge is paused", () => {
    const { host } = mount(feed(), headRow(record(ONE_STEP, { standing: "paused" })));
    expect(host.querySelector(`${TOP} > .merge-tab`)?.getAttribute("data-tab-state")).toBe("onHold");
  });

  it("names the workspace of a step that is one workspace's alone", () => {
    const tabs: RecordTabSpec[] = [
      {
        kind: "updating",
        steps: [
          { id: "u1", kind: "rebasing" },
          { id: "u2", kind: "resolvingConflicts", label: "resolving conflicts", workspace: "other" },
        ],
      },
    ];
    const { host } = mount(feed(), headRow(record(tabs)));
    expect(host.querySelector(`${SUB} .merge-workspace-name`)?.textContent).toBe("other");
  });

  it("folds the oldest tabs behind '+N earlier'", () => {
    const { host } = mount(feed(), headRow(record(manyTabs(9))));
    expect([host.querySelector(".merge-tabs-earlier")?.textContent, host.querySelectorAll(`${TOP} > .merge-tab`).length]).toEqual([
      "+3 earlier",
      7,
    ]);
  });

  it("draws every tab once '+N earlier' is clicked", () => {
    const { host } = mount(feed(), headRow(record(manyTabs(9))));
    host.querySelector<HTMLElement>(".merge-tabs-earlier")?.click();
    expect([host.querySelector(".merge-tabs-earlier"), host.querySelectorAll(`${TOP} > .merge-tab`).length]).toEqual([null, 9]);
  });
});

describe("the view follows the current step until the reader picks another", () => {
  it("shows the current step's rows", () => {
    const { host } = mount(new FakeSubfeed(twoTabRows()), headRow(record(TWO_TABS)));
    expect(panelRows(host)).toEqual(["r-s2"]);
  });

  it("shows the rows of the tab the reader picked", () => {
    const { host } = mount(new FakeSubfeed(twoTabRows()), headRow(record(TWO_TABS)));
    click(host, TOP, "updating");
    expect(panelRows(host)).toEqual(["r-u1"]);
  });

  it("stays on the picked step when the record moves on", () => {
    const view = new FakeSubfeed(twoTabRows());
    const { host, pushHead } = mount(view, headRow(record(TWO_TABS)));
    click(host, SUB, "running");
    pushHead(headRow(record([...TWO_TABS, { kind: "landing", steps: [{ id: "l1", kind: "committing" }] }])));
    expect([selected(host, TOP), selected(host, SUB)]).toEqual(["testing", "running"]);
  });

  it("follows again once the reader picks what is current after a push", () => {
    const next: RecordTabSpec[] = [...TWO_TABS, { kind: "landing", steps: [{ id: "l1", kind: "committing" }] }];
    const { host, pushHead } = mount(new FakeSubfeed(twoTabRows()), headRow(record(TWO_TABS)));
    pushHead(headRow(record(next)));
    click(host, TOP, "updating");
    click(host, TOP, "landing");
    expect(host.querySelector(".merge-follow")?.textContent).toBe("Following the current step");
  });

  it("follows again from the control under the panel", () => {
    const { host } = mount(new FakeSubfeed(twoTabRows()), headRow(record(TWO_TABS)));
    click(host, TOP, "updating");
    host.querySelector<HTMLElement>(".merge-follow-again")?.click();
    expect(panelRows(host)).toEqual(["r-s2"]);
  });

  it("says nothing about following once the merge ended", () => {
    const { host } = mount(feed(), headRow(record(ONE_STEP, { standing: "merged" })));
    expect(host.querySelector(".merge-follow")?.textContent).toBe("");
  });

  it("repaints a button whose word changed", () => {
    const { host, pushHead } = mount(feed(), headRow(record(TWO_TABS)));
    pushHead(headRow(record([TWO_TABS[0], { kind: "testing", steps: [TWO_TABS[1].steps[0], { id: "s2", kind: "fixing", label: "fixing again" }] }])));
    expect(words(host, SUB)).toEqual(["running", "fixing again"]);
  });
});

describe("a rebase's commits", () => {
  /** A rebasing step of two commits, the second conflicted, over a daemon answering each one file. */
  const rebase = () => {
    const h = harness({
      readMergeCommitFiles: (req) =>
        create(ReadMergeCommitFilesResponseSchema, { result: { case: "success", value: { paths: [`${req.sha}.go`] } } }),
    });
    const view = feed(
      tabRow("t-rebase", { kind: "rebasing", state: "live", payload: { progress: { replayed: 1, total: 2 } } }),
      tabRow("c1", { kind: "rebaseCommit", state: "settled", label: "first", parent: "t-rebase" }),
      tabRow("c2", { kind: "rebaseCommit", state: "live", label: "second", parent: "t-rebase" }),
    );
    const head = headRow(record([{ kind: "updating", steps: [{ id: "s1", kind: "rebasing", label: "rebasing" }] }]));
    return { ...mount(view, head, h), view, head };
  };
  const listed = (host: HTMLElement) => [...host.querySelectorAll(".merge-commit-row .merge-tab-subject")].map((e) => e.textContent);

  it("are listed under the rebase's own progress, reading no file", () => {
    const { host, h } = rebase();
    expect([listed(host), host.querySelector("[data-merge-progress]")?.textContent, h.calls.readMergeCommitFiles.length]).toEqual([
      ["first", "second"],
      "1/2",
      0,
    ]);
  });

  it("open one at a time into its files, in place of the list", async () => {
    const { host } = rebase();
    host.querySelector<HTMLElement>(".merge-commit-row")?.click();
    await settle();
    expect([listed(host), host.querySelector(".merge-path")?.textContent, host.querySelectorAll(".merge-commit-file").length]).toEqual([
      [],
      `< backrebasing / ${FIXTURE_SHORT_SHA} first`,
      1,
    ]);
  });

  it("are listed again from the path's back", () => {
    const { host } = rebase();
    host.querySelector<HTMLElement>(".merge-commit-row")?.click();
    host.querySelector<HTMLElement>(".merge-path-back")?.click();
    expect(listed(host)).toEqual(["first", "second"]);
  });

  it("stay open when the bubble is drawn again", () => {
    const { host, h, view, head, dispose } = rebase();
    host.querySelector<HTMLElement>(".merge-commit-row")?.click();
    dispose();
    expect(mount(view, head, h).host.querySelector(".merge-path")).not.toBeNull();
  });
});

describe("a deploying step", () => {
  it("draws its deploy's hot reload, a service opening under a path", () => {
    const words = { words: { text: "replacing" }, startedAtMs: 1n };
    const view = feed(
      tabRow("t-reload", {
        kind: "hotReload",
        state: "live",
        payload: {
          reload: {
            state: { case: "live", value: { startedAtMs: 1n } },
            services: [{ name: { text: "shim" }, about: { text: "Hosts sessions." }, state: { state: { case: "running", value: words } } }],
          },
        },
      }),
    );
    const { host } = mount(view, headRow(record([{ kind: "landing", steps: [{ id: "s1", kind: "deploying" }] }])));
    host.querySelector<HTMLElement>('[data-service="shim"]')?.click();
    expect(host.querySelector(".merge-path")?.textContent).toBe("< backdeploying / shim");
  });
});

describe("what the data lacks is said", () => {
  it("draws stored rows and says a bubble with no record has no tabs", () => {
    const { host } = mount(feed(tabRow("t1", { kind: "hookPrompt", state: "live" }), childRow("r1", "t1")), mergeRow("m1"));
    expect([host.querySelector(".merge-record-notes")?.textContent, panelRows(host)]).toEqual([UNRECORDED_TABS, ["r1"]]);
  });

  it("says from when a part-way record begins", () => {
    const { host } = mount(feed(), headRow(record(ONE_STEP, { recordedFromMs: 2_000n })));
    expect(host.querySelector(".merge-record-notes")?.textContent).toContain("earlier steps are missing");
  });

  it("says a step has no detail", () => {
    const { host } = mount(feed(), headRow(record(ONE_STEP)));
    expect(host.querySelector(".merge-tab-panel")?.textContent).toBe(NO_STEP_DETAIL);
  });

  it("draws a row naming no step of the record apart", () => {
    const view = new FakeSubfeed([ofStep(tabRow("t1", { kind: "hookPrompt", state: "live" }), "gone"), childRow("r1", "t1")]);
    const { host } = mount(view);
    expect([
      host.querySelector(".merge-unplaced > .merge-note")?.textContent,
      [...host.querySelectorAll(".merge-unplaced [data-feed-row]")].map((e) => e.getAttribute("data-feed-row")),
    ]).toEqual([UNPLACED_ROWS, ["r1"]]);
  });

  it("shows another merge's conflict step as its files and where the work is", () => {
    const tabs: RecordTabSpec[] = [
      { kind: "updating", steps: [{ id: "c1", kind: "resolvingConflicts", workspace: "other" }] },
    ];
    const view = new FakeSubfeed([
      ofStep(tabRow("t1", { kind: "conflictResolution", state: "live", payload: { files: [{ path: "a.go" }] } }), "c1"),
      childRow("r1", "t1"),
    ]);
    const { host } = mount(view, headRow(record(tabs)));
    expect([panelRows(host), host.querySelector(".merge-tab-panel .merge-workspace-name")?.textContent]).toEqual([[], "other"]);
  });
});

describe("resolved tabs draw the tab row's own content", () => {
  it("draws the queue snapshot on the queue tab", () => {
    const view = feed(
      tabRow("t1", {
        kind: "queue",
        state: "live",
        payload: {
          queue: {
            ahead: [],
            current: {
              workspace: { ref: { id: "mine", dir: "/w/mine" } },
              label: { text: "mine" },
              target: { text: "doom", dir: "/src/doom" },
              status: { case: "waiting", value: {} },
            },
            behind: [],
          },
        },
      }),
    );
    const { host } = mount(view);
    expect(host.querySelector(".merge-queue-label")?.textContent).toBe("mine");
  });

  it("draws the rebasing tab's progress as '3/7'", () => {
    const view = feed(
      tabRow("t1", { kind: "rebasing", state: "live", payload: { progress: { replayed: 3, total: 7 } } }),
    );
    const { host } = mount(view);
    expect(host.querySelector("[data-merge-progress]")?.textContent).toBe("3/7");
  });

  it("draws the rebasing tab's narration lines verbatim, oldest first", () => {
    const view = feed(
      tabRow("t1", {
        kind: "rebasing",
        state: "live",
        payload: { lines: [{ line: { case: "text", value: "replaying 1/2 · tidy" } }, { line: { case: "text", value: "replaying 2/2 · fix the loop" } }] },
      }),
    );
    const { host } = mount(view);
    expect([...host.querySelectorAll(".merge-line")].map((e) => e.textContent)).toEqual([
      "replaying 1/2 · tidy",
      "replaying 2/2 · fix the loop",
    ]);
  });

  it("refuses a rebasing tab with no progress", () => {
    const row = tabRow("t1", { kind: "rebasing", state: "live" });
    (row.row.value as { kind: { value: { progress?: unknown } } }).kind.value.progress = undefined;
    expect(() => mount(feed(row))).toThrow(MalformedView);
  });

  it("draws the committing tab's merge commit subject verbatim", () => {
    const view = feed(
      tabRow("t1", { kind: "committing", state: "live", payload: { subject: { text: "Merge branch 'fix'" } } }),
    );
    const { host } = mount(view);
    expect(host.querySelector(".merge-commit-subject")?.textContent).toBe("Merge branch 'fix'");
  });

  it("refuses a committing tab with no subject", () => {
    const row = tabRow("t1", { kind: "committing", state: "live" });
    (row.row.value as { kind: { value: { subject?: unknown } } }).kind.value.subject = undefined;
    expect(() => mount(feed(row))).toThrow(MalformedView);
  });

  it("says the updating main tab is fetching", () => {
    const view = feed(tabRow("t1", { kind: "updatingMain", state: "live" }));
    const { host } = mount(view);
    expect(host.querySelector(".merge-updating-main")?.textContent).toBe("fetching");
  });

  it("says which commit the updating main tab is fast-forwarding to", () => {
    const view = feed(
      tabRow("t1", {
        kind: "updatingMain",
        state: "live",
        payload: { step: { step: { case: "fastForwarding", value: { commit: "4f2a1c" } } } },
      }),
    );
    const { host } = mount(view);
    expect(host.querySelector(".merge-updating-main")?.textContent).toBe("fast-forwarding to 4f2a1c");
  });

  it("refuses an updating main tab whose step names no arm", () => {
    const view = feed(
      tabRow("t1", { kind: "updatingMain", state: "live", payload: { step: {} } }),
    );
    expect(() => mount(view)).toThrow(MalformedView);
  });

  it("draws a run's log link with the daemon's label", () => {
    const view = feed(
      ...testsWithRun({ suites: [], log: { token: { value: "tok-1" }, label: { text: "~/logs/ws-tests-1.log" } } }),
    );
    const { host } = mount(view);
    expect(host.querySelector(".merge-test-log [data-merge-test-log]")?.textContent).toBe("~/logs/ws-tests-1.log");
  });

  it("draws no log line on a run whose log is not written yet", () => {
    const view = feed(...testsWithRun({ suites: [] }));
    const { host } = mount(view);
    expect(host.querySelector(".merge-test-log")).toBeNull();
  });

  it("draws the suites on a run's output", () => {
    const view = feed(
      ...testsWithRun({
        suites: [{ name: "unit", state: { case: "running", value: { soFar: { case: "unreported", value: {} } } }, output: [] }],
      }),
    );
    const { host } = mount(view);
    expect(host.querySelector(".merge-suite-name")?.textContent).toBe("unit");
  });
});

describe("a step's rows draw through the ordinary row path", () => {
  it("draws the rows parented to the step's tab rows, in feed order", () => {
    const view = feed(tabRow("t1", { kind: "hookPrompt", state: "live" }), childRow("r1", "t1"), childRow("r2", "t1"));
    const { host } = mount(view);
    expect([view.drawn, panelRows(host)]).toEqual([
      ["r1", "r2"],
      ["r1", "r2"],
    ]);
  });

  it("states a settled failure's summary above its content", () => {
    const { host } = mount(feed(tabRow("t1", { kind: "hookPrompt", state: "settled", outcome: "failed", summary: "3 suites failed" })));
    expect(host.querySelector(".merge-tab-failed")?.textContent).toBe("3 suites failed");
  });

  it("states nothing there for a step that succeeded", () => {
    const { host } = mount(feed(tabRow("t1", { kind: "hookPrompt", state: "settled", outcome: "succeeded" })));
    expect(host.querySelector(".merge-tab-summary")?.hasAttribute("hidden")).toBe(true);
  });

  it("draws nothing of a row that only grouped others", () => {
    const { host } = mount(feed(tabRow("t1", { kind: "tests", state: "live" })));
    expect(host.querySelector(".merge-step-detail")).toBeNull();
  });

  it("draws a row parented to no tab row apart", () => {
    const { host } = mount(feed(childRow("r1", "gone", "orphan")));
    expect([...host.querySelectorAll(".merge-unplaced [data-feed-row]")].map((e) => e.getAttribute("data-feed-row"))).toEqual(["r1"]);
  });

  it("draws the rows while the panel's previous content still stands", () => {
    const seen: number[] = [];
    let host: HTMLElement | null = null;
    class Watching extends FakeSubfeed {
      override drawRow(row: FeedRow): HTMLElement {
        seen.push(host?.querySelector(".merge-step-details")?.childElementCount ?? -1);
        return super.drawRow(row);
      }
    }
    const rows = () => shown([tabRow("t1", { kind: "hookPrompt", state: "live" }), childRow("r1", "t1")]);
    const view = new Watching(rows());
    host = mount(view).host;
    seen.length = 0;
    view.push([...rows(), childRow("r2", "t1")]);
    expect(seen).toEqual([1, 1]);
  });
});

describe("the body redraws in place", () => {
  it("keeps a button and its live dot across a push of the head", () => {
    const { host, pushHead } = mount(feed(), headRow(record(TWO_TABS)));
    const kept = () => [host.querySelector(".merge-tab"), host.querySelector(".merge-tab-glyph")];
    const before = kept();
    pushHead(headRow(record(TWO_TABS)));
    expect(kept()).toEqual(before);
  });

  it("keeps a step's panel standing while its row did not change", () => {
    const view = feed(tabRow("t1", { kind: "rebasing", state: "live" }));
    const { host } = mount(view);
    const content = host.querySelector(".merge-step-detail");
    view.push([...view.rows()]);
    expect(host.querySelector(".merge-step-detail")).toBe(content);
  });

  it("redraws a step's content when its row changed", () => {
    const rebasing = (replayed: number) =>
      shown([tabRow("t1", { kind: "rebasing", state: "live", payload: { progress: { replayed, total: 7 } } })]);
    const view = new FakeSubfeed(rebasing(1));
    const { host } = mount(view);
    view.push(rebasing(3));
    expect(host.querySelector(".merge-tab-panel")?.textContent).toContain("3/7");
  });
});

describe("breadcrumbs draw only when non-empty (R6)", () => {
  it("draws no header line at all when the trail is empty", () => {
    const { host } = mount(feed());
    expect(host.querySelector("[data-breadcrumbs]")).toBeNull();
  });

  it("draws the crumbs when the feed carries them", () => {
    const view = feed();
    const { host } = mount(view);
    view.setBreadcrumbs([create(FeedBreadcrumbSchema, { label: "merge", target: id("m1") })]);
    expect(host.querySelector("[data-breadcrumbs]")?.textContent).toBe("merge");
  });
});

describe("the body cleans up after itself", () => {
  it("takes its own elements off the mount and stops listening to the head", () => {
    const { host, listeners, dispose } = mount(feed());
    dispose();
    expect([host.children.length, listeners.size]).toEqual([0, 0]);
  });

  it("stops the clocks its rows hold when disposed", () => {
    const { host, dispose } = mount(feed(childRow("r1", "gone")));
    const loose = host.querySelector('[data-feed-row="r1"]');
    if (loose === null) throw new Error("fixture drew no loose row");
    let ticks = 0;
    tick(loose, createTicker(1000), () => (ticks += 1));
    dispose();
    vi.advanceTimersByTime(5000);
    expect(ticks).toBe(1);
  });
});

describe("a fixing attempt names its attempt above its rows", () => {
  it("draws the attempt as 'attempt 2/3'", () => {
    const view = feed(
      ...fixingRun({ kind: "testsRunFixing", state: "live", payload: { attempt: { attempt: 2, maxAttempts: 3 } } }),
    );
    const { host } = mount(view);
    expect(host.querySelector("[data-merge-attempt]")?.textContent).toBe("attempt 2/3");
  });

  it("still draws the rows parented to it under the attempt", () => {
    const view = feed(...fixingRun({ kind: "testsRunFixing", state: "live" }, childRow("r1", "t-fix")));
    const { host } = mount(view);
    expect(host.querySelector(".merge-fix ~ [data-nest] [data-feed-row]")?.getAttribute("data-feed-row")).toBe(
      "r1",
    );
  });

  it("refuses a fixing attempt with no attempt", () => {
    const rows = fixingRun({ kind: "testsRunFixing", state: "live" });
    const fixing = rows[rows.length - 1];
    if (fixing === undefined) throw new Error("fixture drew no fixing row");
    (fixing.row.value as { kind: { value: { attempt?: unknown } } }).kind.value.attempt = undefined;
    expect(() => mount(feed(...rows))).toThrow(MalformedView);
  });
});

describe("an agent stream's stop control", () => {
  it.each([
    ["a live conflict resolution", () => conflictResolution("live"), true],
    ["a conflict resolution waiting on the user", () => conflictResolution("waitingOnUser"), true],
    ["a settled conflict resolution", () => conflictResolution("settled"), false],
    ["a live fixing attempt", () => fixingRun({ kind: "testsRunFixing", state: "live" }), true],
    ["a live rebasing tab with no conflict", () => [tabRow("t-rebase", { kind: "rebasing", state: "live" })], false],
  ] as const)("is offered on %s: %s", (_name, rows, offered) => {
    // Arrange
    const view = feed(...rows());
    // Act
    const { host } = mount(view);
    // Assert
    expect(host.querySelector(".merge-tab-panel .merge-tab-stop [data-interrupt]") !== null).toBe(offered);
  });

  it("stops a conflict by its resolution's row id, sent as a merge tab", async () => {
    // Arrange
    const { host, h } = mount(feed(...conflictResolution("live")));
    // Act
    host.querySelector<HTMLElement>('[data-merge-tab-body="conflictResolution"] .merge-tab-stop [data-interrupt]')?.click();
    await settle();
    // Assert
    expect(h.calls.interrupt[0]?.target).toEqual({
      case: "mergeTab",
      value: { $typeName: "frontend.v1.FeedId", value: "cr1" },
    });
  });

  it("stops the tab by its own row id, sent as a merge tab", async () => {
    // Arrange
    const { host, h } = mount(feed(...fixingRun({ kind: "testsRunFixing", state: "live" })));
    // Act
    host.querySelector<HTMLElement>(".merge-tab-stop [data-interrupt]")?.click();
    await settle();
    // Assert
    expect(h.calls.interrupt[0]?.target).toEqual({
      case: "mergeTab",
      value: { $typeName: "frontend.v1.FeedId", value: "t-fix" },
    });
  });

  it("draws the refusal at the control", async () => {
    // Arrange
    const h = harness({
      interrupt: () =>
        create(InterruptResponseSchema, {
          result: { case: "error", value: { kind: { case: "notMergeTab", value: {} } } },
        }),
    });
    const { host } = mount(feed(...fixingRun({ kind: "testsRunFixing", state: "live" })), undefined, h);
    // Act
    host.querySelector<HTMLElement>(".merge-tab-stop [data-interrupt]")?.click();
    await settle();
    // Assert
    expect(host.querySelector(".merge-tab-stop .refusal")?.getAttribute("data-arm")).toBe("notMergeTab");
  });

  it("is taken down when the tab settles", () => {
    // Arrange
    const view = feed(...fixingRun({ kind: "testsRunFixing", state: "live" }));
    const { host } = mount(view);
    // Act
    view.push(fixingRun({ kind: "testsRunFixing", state: "settled", outcome: "failed" }));
    // Assert
    expect(host.querySelector(".merge-tab-stop")).toBeNull();
  });
});
