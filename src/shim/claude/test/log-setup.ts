import { beforeEach, vi } from "vitest";
import { configureWorkerLog } from "./worker-hygiene.js";

// ONE SINK PER WORKER, NOT PER FILE: the logger a file imports is usually the
// one an earlier file of its worker loaded, which writes to the sink it was
// given then (test/worker-hygiene.ts).
vi.mock("node:fs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("node:fs")>();
  const { workerLogSink } = await import("./worker-hygiene.js");
  return { ...actual, writeSync: workerLogSink() };
});

// Behavioral suites assert the remediation trace, including debug decisions.
// Production still defaults to info; test/log.test.ts exercises that default
// explicitly with a fresh logger module.
process.env.ZETTEL_LOG_LEVEL = "debug";
// Debug is a window, never a standing level (src/proto/vocab/log-level-window.json).
process.env.ZETTEL_LOG_LEVEL_UNTIL = String(Math.floor(Date.now() / 1000) + 300);

await configureWorkerLog(() => import("../src/log.js"));

// Normal shim records deliberately echo to stderr in production. Suppress
// those expected records centrally so ordinary behavioral tests do not flood
// coverage output. Logging-specific tests install their own spy when they
// need to assert terminal output. Silenced from here on as well as per test,
// because a file that drives scenarios while it is collected logs before its
// first test begins.
function silenceStderr(): void {
  vi.spyOn(process.stderr, "write").mockImplementation(() => true);
}
silenceStderr();
beforeEach(silenceStderr);
