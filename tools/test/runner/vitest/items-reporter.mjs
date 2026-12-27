// items-reporter.mjs — the test runner's (testrun) per-file cost reporter for
// one vitest chunk.
//
// A file's cost is EVERYTHING the file adds to its chunk: preparing it,
// loading its environment, its setup files, collecting it (importing its
// whole module graph, which under coverage and isolation dominates) and
// running its tests. vitest's JSON reporter times only the last of those, so
// the planner would read the rest as per-chunk overhead and split the suite
// wrongly. This reporter writes { "<absolute file>": seconds, ... } to the
// path in ZETTEL_TESTRUN_ITEMS when the run finishes.
//
// It also writes each test on the run's standard output, where the runner reads
// it as the run goes (tools/test/runner/internal/unitout, ParseVitest), one line each:
//
//   TESTRUN-VITEST-BEGIN {"file", "name"}   as a test starts
//   TESTRUN-VITEST-END {"file", "name", "state", "seconds", "start", "failure"}
//   TESTRUN-VITEST-DONE <tests ended>       once the run has ended
//
// "name" is its suites and its own name, joined by " > "; "state" is pass, fail,
// skip or todo; "start" is the unix seconds it started at, 0 for a test that
// never ran, and places the test in its chunk's CPU over time, for its share
// (testtimes.AttributeCPU); "failure" is what a failed test's own errors said.
// A test that began and never ran to an end gets no END line: the runner reads
// it as cut off.
//
// And it adds a line { "file", "kind": "idle" } to the record of reads
// (file-reads.mjs) at ZETTEL_TESTRUN_READS for each file none of whose tests
// ran: vitest reads nothing for such a file, and the runner holds every file to
// a line in that record (tools/test/runner/internal/reuse/batchreads.go).

import { appendFileSync, writeFileSync } from "node:fs";

/** A test case's state as the runner names it (unitout.ParseVitest). */
function stateOf(testCase) {
  const state = testCase.result().state;
  switch (state) {
    case "passed":
      return "pass";
    case "failed":
      return "fail";
    case "skipped":
      return testCase.options.mode === "todo" ? "todo" : "skip";
    case "pending":
      // A test still pending when the run ended never ran.
      return "skip";
  }
  throw new Error(`items-reporter: ${testCase.fullName} ended in the unknown state ${state}`);
}

/** How many of a failed test's stack frames its failure names. */
const FRAMES = 5;

/** What a failed test's own errors said: each message, diff and location. */
function failureOf(testCase) {
  const said = [];
  for (const error of testCase.result().errors ?? []) {
    said.push(`${error.name ?? "Error"}: ${error.message}`);
    if (error.diff) {
      said.push(error.diff);
    }
    for (const frame of (error.stacks ?? []).slice(0, FRAMES)) {
      said.push(`    at ${frame.method || "<anonymous>"} (${frame.file}:${frame.line}:${frame.column})`);
    }
  }
  return said.join("\n");
}

/** Writes one marker line, on a line of its own whatever was written before. */
function mark(marker, body) {
  process.stdout.write(`\nTESTRUN-VITEST-${marker} ${body}\n`);
}

export default class ItemsReporter {
  /** The ids of the tests that started, and of those whose end is written. */
  begun = new Set();
  ended = new Set();

  onTestCaseReady(testCase) {
    this.begun.add(testCase.id);
    mark("BEGIN", JSON.stringify({ file: testCase.module.moduleId, name: testCase.fullName }));
  }

  onTestCaseResult(testCase) {
    this.end(testCase);
  }

  end(testCase) {
    const state = stateOf(testCase);
    const t = testCase.diagnostic();
    this.ended.add(testCase.id);
    mark(
      "END",
      JSON.stringify({
        file: testCase.module.moduleId,
        name: testCase.fullName,
        state,
        seconds: (t?.duration ?? 0) / 1000,
        start: (t?.startTime ?? 0) / 1000,
        ...(state === "fail" ? { failure: failureOf(testCase) } : {}),
      }),
    );
  }

  onTestRunEnd(testModules) {
    const target = process.env.ZETTEL_TESTRUN_ITEMS;
    if (!target) {
      throw new Error("items-reporter: ZETTEL_TESTRUN_ITEMS names no output file");
    }
    const readsTarget = process.env.ZETTEL_TESTRUN_READS;
    if (!readsTarget) {
      throw new Error("items-reporter: ZETTEL_TESTRUN_READS names no output file");
    }
    const out = {};
    const idle = [];
    for (const m of testModules ?? []) {
      const d = m.diagnostic();
      out[m.moduleId] =
        (d.prepareDuration + d.environmentSetupDuration + d.setupDuration + d.collectDuration + d.duration) / 1000;
      const states = [];
      for (const testCase of m.children.allTests()) {
        states.push(stateOf(testCase));
        // A test whose end was never told: one that never ran ends here, and
        // one that started and is still pending was cut off.
        const cutOff = this.begun.has(testCase.id) && testCase.result().state === "pending";
        if (!this.ended.has(testCase.id) && !cutOff) {
          this.end(testCase);
        }
      }
      if (states.every((s) => s === "skip" || s === "todo")) {
        idle.push(`${JSON.stringify({ file: m.moduleId, kind: "idle" })}\n`);
      }
    }
    appendFileSync(readsTarget, idle.join(""));
    writeFileSync(target, JSON.stringify(out));
    mark("DONE", String(this.ended.size));
  }
}
